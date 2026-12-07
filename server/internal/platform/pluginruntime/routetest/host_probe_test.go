package routetest_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/routetest"
)

// 宿主能力探针（testdata/host-probe）：只为覆盖宿主交给接口脚本的能力，不复制任何业务插件的逻辑。
const (
	probeManifest = "testdata/host-probe/manifest.json"
	probeScript   = "testdata/host-probe/main.js"
	probeKey      = "probe-key-0123456789"
)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func probeSignature(t *testing.T, h *routetest.Harness) (value, webhook string) {
	t.Helper()
	rec, ok, err := h.Store().Get(t.Context(), "host-probe", 0, "meta", "signature")
	if err != nil || !ok {
		t.Fatalf("没有回调签名记录: %v %v", ok, err)
	}
	var p struct{ Value, Webhook string }
	if err = json.Unmarshal(rec.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p.Value, p.Webhook
}

func hook(h *routetest.Harness, signature, text string) (pluginruntime.RouteReply, error) {
	headers := map[string]string{}
	if signature != "" {
		headers["x-test-signature"] = signature
	}
	raw, _ := json.Marshal(map[string]string{"text": text})
	return h.Call("hook", pluginruntime.RouteRequest{Caller: pluginruntime.Caller{Kind: pluginruntime.CallerWebhook}, Headers: headers, Body: raw})
}

// onConfigure：站点地址必须是 https 且有 webhook 地址；host.reject 的原因原样返回、设置不生效、
// 原因里的敏感设置值被遮蔽；通过后存下随机签名与 webhook 地址，每次保存都换新签名。
func TestHostProbeConfigure(t *testing.T) {
	var reject *pluginruntime.RejectError
	for _, site := range []string{"", "http://shop.test"} {
		h := routetest.New(t, probeManifest, probeScript, routetest.Options{SiteURL: site})
		if err := h.Configure(map[string]any{"apiKey": probeKey}); !errors.As(err, &reject) || reject.Message != "请先在系统设置中填写 https 站点地址" {
			t.Fatalf("站点地址 %q 应被拒绝: %v", site, err)
		}
		if n, _ := h.Store().Count(t.Context(), "host-probe", 0, "meta"); n != 0 {
			t.Fatalf("被拒绝时不应写存储: %d", n)
		}
	}

	h := routetest.New(t, probeManifest, probeScript, routetest.Options{SiteURL: "https://shop.test/"})
	if err := h.Configure(map[string]any{"apiKey": "bad key!"}); !errors.As(err, &reject) || reject.Message != "接口密钥格式不正确" {
		t.Fatalf("密钥格式: %v", err)
	}
	err := h.Configure(map[string]any{"apiKey": probeKey, "keepSeconds": 0})
	if !errors.As(err, &reject) || strings.Contains(reject.Message, probeKey) || !strings.Contains(reject.Message, "***") {
		t.Fatalf("拒绝原因里的敏感设置值应被遮蔽: %v", err)
	}
	if strings.Contains(string(h.Config()), probeKey) {
		t.Fatalf("被拒绝的设置生效了: %s", h.Config())
	}

	if err = h.Configure(map[string]any{"apiKey": probeKey}); err != nil {
		t.Fatal(err)
	}
	first, webhook := probeSignature(t, h)
	if !hex64.MatchString(first) || webhook != "https://shop.test/api/v1/plugins/host-probe/routes/hook" || h.Webhooks()["hook"] != webhook {
		t.Fatalf("签名 %q、webhook 地址 %q", first, webhook)
	}
	if err = h.Configure(map[string]any{"apiKey": probeKey}); err != nil {
		t.Fatal(err)
	}
	if second, _ := probeSignature(t, h); second == first || !hex64.MatchString(second) {
		t.Fatal("再次保存应换新签名")
	}
}

// webhook 收到自定义请求头，由脚本用 host.crypto.equal 常数时间核对；存储的 put/incr/list/count 与 ttl 过期；
// 四种调用方原样交给脚本；接口里的 host.reject 返回原因。
func TestHostProbeWebhookAndStore(t *testing.T) {
	h := routetest.New(t, probeManifest, probeScript, routetest.Options{SiteURL: "https://shop.test"})
	if err := h.Configure(map[string]any{"apiKey": probeKey, "keepSeconds": 30}); err != nil {
		t.Fatal(err)
	}
	signature, _ := probeSignature(t, h)

	// 没有头、错值、短值（前缀）、长值：一律 403，且不写消息。
	for _, bad := range []string{"", strings.Repeat("0", 64), signature[:63], signature + "0"} {
		reply, err := hook(h, bad, "不应入库")
		if err != nil || reply.Status != 403 || decode(t, reply)["reason"] != "probe.FORBIDDEN" {
			t.Fatalf("签名 %q: %d %s %v", bad, reply.Status, reply.Body, err)
		}
	}
	if n, _ := h.Store().Count(t.Context(), "host-probe", 0, "msg"); n != 0 {
		t.Fatalf("验签失败时写了消息: %d", n)
	}
	var reject *pluginruntime.RejectError
	if _, err := hook(h, signature, ""); !errors.As(err, &reject) || reject.Message != "消息不能为空" {
		t.Fatalf("空消息应被 host.reject: %v", err)
	}
	for i, text := range []string{"第一条", "第二条"} {
		reply, err := hook(h, signature, text)
		if err != nil || reply.Status != 200 || decode(t, reply)["seq"] != float64(i+1) {
			t.Fatalf("第 %d 条: %d %s %v", i+1, reply.Status, reply.Body, err)
		}
	}

	// bridge poll：GET 查询参数、按 seq 列出、带过期时间。
	member := pluginruntime.Caller{Kind: pluginruntime.CallerMember, VisitorID: visitorID, Member: &pluginruntime.Member{ID: 9}}
	reply, err := h.Call("poll", pluginruntime.RouteRequest{Method: "GET", Caller: visitor(), Query: map[string]string{"after": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	got := decode(t, reply)
	msgs, _ := got["messages"].([]any)
	if got["kind"] != "visitor" || len(msgs) != 1 || msgs[0].(map[string]any)["text"] != "第二条" || msgs[0].(map[string]any)["expiresAt"] == nil {
		t.Fatalf("poll = %s", reply.Body)
	}
	if reply, err = h.Call("poll", pluginruntime.RouteRequest{Method: "GET", Caller: member}); err != nil || decode(t, reply)["kind"] != "member" {
		t.Fatalf("会员 poll = %s %v", reply.Body, err)
	}
	reply, err = h.Call("whoami", pluginruntime.RouteRequest{Caller: member})
	if err != nil || string(reply.Body) != `{"kind":"member","visitorId":"`+visitorID+`","member":{"id":9,"nickname":""},"subsiteId":0}` {
		t.Fatalf("whoami = %s %v", reply.Body, err)
	}
	adminCaller := pluginruntime.Caller{Kind: pluginruntime.CallerAdmin, Admin: &pluginruntime.Admin{ID: 3, Role: "operator"}}
	if reply, err = h.Call("inbox", pluginruntime.RouteRequest{Caller: adminCaller}); err != nil || string(reply.Body) != `{"kind":"admin","admin":{"id":3,"role":"operator"},"count":2}` {
		t.Fatalf("inbox = %s %v", reply.Body, err)
	}

	// ttl：过了保留秒数后读不到、不计数。
	h.Store().SetNow(func() time.Time { return time.Now().Add(31 * time.Second) })
	t.Cleanup(func() { h.Store().SetNow(nil) })
	if reply, err = h.Call("poll", pluginruntime.RouteRequest{Method: "GET", Caller: visitor()}); err != nil || string(reply.Body) != `{"kind":"visitor","messages":[]}` {
		t.Fatalf("过期后 poll = %s %v", reply.Body, err)
	}
	if reply, err = h.Call("inbox", pluginruntime.RouteRequest{Caller: adminCaller}); err != nil || decode(t, reply)["count"] != float64(0) {
		t.Fatalf("过期后 inbox = %s %v", reply.Body, err)
	}

	// 再次保存设置后旧签名失效。
	if err = h.Configure(map[string]any{"apiKey": probeKey}); err != nil {
		t.Fatal(err)
	}
	if reply, err = hook(h, signature, "旧签名"); err != nil || reply.Status != 403 {
		t.Fatalf("旧签名: %d %v", reply.Status, err)
	}
}
