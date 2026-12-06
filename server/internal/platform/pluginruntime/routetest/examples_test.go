package routetest_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/routetest"
)

const examples = "../../../../../examples/plugins/"

const visitorID = "0123456789abcdef0123456789abcdef"

func visitor() pluginruntime.Caller {
	return pluginruntime.Caller{Kind: pluginruntime.CallerVisitor, VisitorID: visitorID}
}

func body(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decode(t *testing.T, reply pluginruntime.RouteReply) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(reply.Body, &out); err != nil {
		t.Fatalf("回复体不是 JSON 对象: %s", reply.Body)
	}
	return out
}

// 界面骨架：准备成功；bridge 接口用 host.store 计数、保存备注，读到设置默认值；改设置后用新值。
func TestUISkeleton(t *testing.T) {
	h := routetest.New(t, examples+"sdk/ui-skeleton/manifest.json", examples+"sdk/ui-skeleton/main.js", routetest.Options{SubsiteID: 0})
	reply, err := h.Call("hello", pluginruntime.RouteRequest{Caller: visitor(), Body: body(t, map[string]any{})})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Status != 200 {
		t.Fatalf("状态码 = %d", reply.Status)
	}
	got := decode(t, reply)
	if got["greeting"] != "你好" || got["visits"] != float64(1) || got["note"] != nil {
		t.Fatalf("第一次回复 = %v", got)
	}
	reply, err = h.Call("hello", pluginruntime.RouteRequest{Caller: visitor(), Body: body(t, map[string]any{"note": "记得发货"})})
	if err != nil {
		t.Fatal(err)
	}
	if got = decode(t, reply); got["visits"] != float64(2) || got["note"] != "记得发货" {
		t.Fatalf("第二次回复 = %v", got)
	}
	rec, ok, err := h.Store().Get(t.Context(), "my-ui-plugin", 0, "notes", visitorID)
	if err != nil || !ok || string(rec.Payload) != `{"text":"记得发货"}` || rec.ExpiresAt == nil {
		t.Fatalf("存储里的备注 = %+v %v %v", rec, ok, err)
	}

	// host.reject 原样交给调用方。
	_, err = h.Call("hello", pluginruntime.RouteRequest{Caller: visitor(), Body: body(t, map[string]any{"note": 1})})
	var reject *pluginruntime.RejectError
	if !errors.As(err, &reject) || reject.Message != "备注最多 200 个字" {
		t.Fatalf("备注类型不对应被拒绝: %v", err)
	}
	// 未声明的接口由运行时拒绝。
	if _, err = h.Call("missing", pluginruntime.RouteRequest{Caller: visitor()}); err == nil {
		t.Fatal("未声明的接口应失败")
	}

	// onConfigure：拒绝时设置不生效；通过后下一次调用用新值。
	if err = h.Configure(map[string]any{"greeting": string(make([]rune, 51))}); !errors.As(err, &reject) || reject.Message != "欢迎语最多 50 个字" {
		t.Fatalf("超长欢迎语应被拒绝: %v", err)
	}
	if string(h.Config()) != `{"greeting":"你好"}` {
		t.Fatalf("被拒绝后设置变了: %s", h.Config())
	}
	if err = h.Configure(map[string]any{"greeting": "欢迎光临"}); err != nil {
		t.Fatal(err)
	}
	if string(h.Config()) != `{"greeting":"欢迎光临"}` {
		t.Fatalf("当前设置 = %s", h.Config())
	}
	reply, err = h.Call("hello", pluginruntime.RouteRequest{Caller: visitor()})
	if err != nil {
		t.Fatal(err)
	}
	if got = decode(t, reply); got["greeting"] != "欢迎光临" || got["visits"] != float64(3) {
		t.Fatalf("改设置后回复 = %v", got)
	}
	// 没有提交的字段恢复默认值（与宿主保存设置一致）。
	if err = h.Configure(nil); err != nil || string(h.Config()) != `{"greeting":"你好"}` {
		t.Fatalf("空设置 = %s, %v", h.Config(), err)
	}
}

// onConfigure 的第二个参数：站点地址去掉末尾斜杠，webhook 接口给出完整地址（与宿主拼法一致）。
func TestConfigureSiteAndWebhooks(t *testing.T) {
	dir := t.TempDir()
	manifest := `{"schemaVersion":3,"id":"hook-demo","version":"0.1.0","runtime":"goja-v1","entry":"main.js","hostApiVersion":"3",
"core":{"minInclusive":"1.2.89","maxExclusive":"3.0.0"},"requiredCapabilities":["http.route.v1"],"scopes":[],"configSchemaVersion":1,
"uiContributions":[],"entitlement":{"mode":"free"},"routes":[{"id":"hook","audience":"webhook"},{"id":"peek","audience":"admin"}],
"settings":[{"key":"token","type":"secret","label":"Token","required":true}]}`
	script := `var routes = {
  hook: function (req) { return { body: { kind: req.caller.kind, subsite: req.subsiteId } }; },
  peek: function () { var r = host.store.get('site', 'last'); return { body: r ? r.payload : null }; }
};
function onConfigure(config, site) {
  if (site.siteUrl.indexOf('https://') !== 0) host.reject('请先在系统设置中填写 https 站点地址');
  host.store.put({ collection: 'site', key: 'last', payload: { site: site, token: config.token } });
}`
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mp, sp := write("manifest.json", manifest), write("main.js", script)

	h := routetest.New(t, mp, sp, routetest.Options{})
	var reject *pluginruntime.RejectError
	if err := h.Configure(map[string]any{"token": "t"}); !errors.As(err, &reject) {
		t.Fatalf("没有站点地址时应被拒绝: %v", err)
	}
	h = routetest.New(t, mp, sp, routetest.Options{SiteURL: " https://shop.test/ ", SubsiteID: 0})
	if err := h.Configure(map[string]any{"token": "secret-token-value"}); err != nil {
		t.Fatal(err)
	}
	reply, err := h.Call("peek", pluginruntime.RouteRequest{Caller: pluginruntime.Caller{Kind: pluginruntime.CallerAdmin, Admin: &pluginruntime.Admin{ID: 1, Role: "super_admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"site":{"siteUrl":"https://shop.test","webhooks":{"hook":"https://shop.test/api/v1/plugins/hook-demo/routes/hook"}},"token":"***"}`
	if string(reply.Body) != want {
		t.Fatalf("onConfigure 看到的站点信息 = %s", reply.Body)
	}
	if got := h.Webhooks()["hook"]; got != "https://shop.test/api/v1/plugins/hook-demo/routes/hook" {
		t.Fatalf("Webhooks = %v", h.Webhooks())
	}
}

// 注入示例：清单合法、带两个注入目标与对应权限；两个接口都能跑通。
func TestInjectDemo(t *testing.T) {
	h := routetest.New(t, examples+"inject-demo/manifest.json", examples+"inject-demo/main.js", routetest.Options{})
	m := h.Manifest()
	if len(m.UIInject) != 2 || m.UIInject[0].Target != pc.SlotStorefrontProductAfterBuy || m.UIInject[1].Target != pc.SlotAdminOrderDetailActions {
		t.Fatalf("注入目标 = %+v", m.UIInject)
	}
	for i := 1; i <= 2; i++ {
		reply, err := h.Call("product", pluginruntime.RouteRequest{Caller: visitor(), Body: body(t, map[string]any{"productId": 12})})
		if err != nil {
			t.Fatal(err)
		}
		if got := decode(t, reply); got["views"] != float64(i) || got["kind"] != "visitor" {
			t.Fatalf("第 %d 次 product = %v", i, got)
		}
	}
	reply, err := h.Call("order", pluginruntime.RouteRequest{
		Caller: pluginruntime.Caller{Kind: pluginruntime.CallerAdmin, Admin: &pluginruntime.Admin{ID: 7, Role: "operator"}},
		Body:   body(t, map[string]any{"orderNo": "ZC123"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(reply.Body) != `{"orderNo":"ZC123","admin":7}` {
		t.Fatalf("order = %s", reply.Body)
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过注入模块的语法检查")
	}
	for _, f := range []string{"storefront.mjs", "admin.mjs"} {
		if out, err := exec.Command(node, "--check", examples+"inject-demo/ui/"+f).CombinedOutput(); err != nil {
			t.Fatalf("%s 语法错误: %s", f, out)
		}
	}
}
