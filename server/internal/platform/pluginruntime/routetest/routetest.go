// Package routetest 用内存记录存储跑插件接口与 onConfigure，给界面插件作者和端到端前的单元测试用。
// 不依赖数据库和插件模块，写法照 drivertest。
//
// 用法：New 读取并校验第三代清单、用接口资源约束准备脚本；Call 调用一个接口（宿主按次绑定的存储、分站、
// 当前设置由夹具填写）；Configure 像管理员保存设置一样调用 onConfigure，成功后才换成新设置。
//
// 与真实宿主的差别：不核对调用方是否符合接口的 audience（那是宿主 HTTP 入口的事），调用方怎么给就怎么交给脚本；
// 记录存储不做条数与容量配额；设置不做类型校验，也不做“留空保留旧的敏感值”。
//
// 模拟上游：路由脚本没有渠道地址，出站只能发往 https:443 且在 net:host 里声明过的域名，正式构建里到不了本机。
// 所以 Options.Upstream 只在测试构建（go test -tags plugintest）里可用：夹具起一个本机服务器，并设置
// pluginruntime.OutboundRewriteEnv 把发往 Options.UpstreamHost 的请求改写过去；普通 go test 里给了 Upstream 的测试会被跳过。
// 设置环境变量用的是 t.Setenv，这类测试不能 t.Parallel。
package routetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// Options 是夹具的可选项，零值即可用。
type Options struct {
	SubsiteID uint64                     // host.store 绑定的分站，也是 req.subsiteId
	SiteURL   string                     // onConfigure 第二个参数的 siteUrl（去掉首尾空白与末尾 /），webhook 地址据此拼出
	Config    map[string]any             // 初始设置（与清单默认值合并），相当于管理员已经保存过的设置；不经过 onConfigure
	Limits    *pluginruntime.RouteLimits // nil 用 pluginruntime.DefaultRouteLimits()
	// UpstreamHost 与 Upstream 一起给：把脚本发往 https://UpstreamHost 的请求改写到本机的 Upstream。
	// UpstreamHost 必须在清单的 net:host 里声明；只在 -tags plugintest 下可用，否则跳过测试。
	UpstreamHost string
	Upstream     http.Handler
}

// Harness 持有准备好的运行时、清单、内存存储与当前设置。
type Harness struct {
	runtime  *pluginruntime.Runtime
	manifest pc.Manifest
	store    *MemStore
	opts     Options
	siteURL  string
	upstream string

	mu     sync.Mutex
	config json.RawMessage
}

// New 读取并校验清单（必须声明 http.route.v1），按 Options 准备脚本。任何一步失败都直接结束测试。
func New(t testing.TB, manifestPath, scriptPath string, opts Options) *Harness {
	t.Helper()
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = pc.Validate(pc.ManifestKind, raw); err != nil {
		t.Fatalf("清单校验失败: %v", err)
	}
	var m pc.Manifest
	if err = json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if !m.HasCapability(pc.CapabilityHTTPRoute) {
		t.Fatal("清单没有声明插件接口能力 http.route.v1")
	}
	source, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	h := &Harness{manifest: m, store: NewMemStore(), opts: opts, siteURL: strings.TrimRight(strings.TrimSpace(opts.SiteURL), "/")}
	if (opts.Upstream == nil) != (opts.UpstreamHost == "") {
		t.Fatal("UpstreamHost 与 Upstream 必须一起给")
	}
	if opts.Upstream != nil {
		if !slices.ContainsFunc(m.AllowedHosts(), func(s string) bool { return strings.EqualFold(s, opts.UpstreamHost) }) {
			t.Fatalf("清单没有声明 net:host:%s", opts.UpstreamHost)
		}
		h.upstream = startUpstream(t, opts.UpstreamHost, opts.Upstream) // 必须在创建引擎之前：出站客户端在创建时读取改写目标
	}
	if h.config, err = h.merge(opts.Config); err != nil {
		t.Fatal(err)
	}
	limits := pluginruntime.DefaultRouteLimits()
	if opts.Limits != nil {
		limits = *opts.Limits
	}
	engine := pluginruntime.NewEngineWith(pluginruntime.DefaultDriverLimits(), limits)
	sum := sha256.Sum256(source)
	h.runtime, err = engine.PrepareManifest(context.Background(), hex.EncodeToString(sum[:]), string(source), m)
	if err != nil {
		t.Fatalf("脚本准备失败: %v", err)
	}
	t.Cleanup(func() { _ = h.runtime.Close() })
	return h
}

// Manifest 返回已校验的清单。
func (h *Harness) Manifest() pc.Manifest { return h.manifest }

// Store 返回 host.store 背后的内存存储，测试可以直接预置或检查记录（插件 ID 取清单的 id）。
func (h *Harness) Store() *MemStore { return h.store }

// Upstream 返回模拟上游的本机地址；没有给 Options.Upstream 时为空。
func (h *Harness) Upstream() string { return h.upstream }

// Config 返回当前设置（JSON 对象，含清单默认值）。
func (h *Harness) Config() json.RawMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.config)
}

// Webhooks 返回各 webhook 接口的完整地址（{siteUrl}/api/v1/plugins/{id}/routes/{routeId}）；没有站点地址时为空。
func (h *Harness) Webhooks() map[string]string {
	out := map[string]string{}
	if h.siteURL == "" {
		return out
	}
	for _, r := range h.manifest.Routes {
		if r.Audience == pc.AudienceWebhook {
			out[r.ID] = h.siteURL + "/api/v1/plugins/" + h.manifest.ID + "/routes/" + r.ID
		}
	}
	return out
}

// Call 调用 routes[routeID](req)。req.Services 的存储、分站与设置由夹具填写（调用方给的会被覆盖，Secrets 保留）；
// Method 为空时按 POST，Body 为空时按 null。返回值与宿主拿到的一样：*pc.Error（宿主固定原因）或 *pluginruntime.RejectError。
func (h *Harness) Call(routeID string, req pluginruntime.RouteRequest) (pluginruntime.RouteReply, error) {
	if req.Method == "" {
		req.Method = http.MethodPost
	}
	req.Services.Store, req.Services.SubsiteID, req.Services.Config = h.store, h.opts.SubsiteID, h.Config()
	return h.runtime.InvokeRoute(context.Background(), routeID, req)
}

// Configure 像管理员保存设置一样调用 onConfigure(新设置, {siteUrl, webhooks})：cfg 与清单默认值合并（没给的字段取默认值），
// 成功后成为之后 Call 用的设置；失败（*pluginruntime.RejectError 或 *pc.Error）时设置不变。
func (h *Harness) Configure(cfg map[string]any) error {
	next, err := h.merge(cfg)
	if err != nil {
		return err
	}
	svc := pluginruntime.HostServices{Store: h.store, SubsiteID: h.opts.SubsiteID, Config: next, SiteURL: h.siteURL, Webhooks: h.Webhooks()}
	if err = h.runtime.Configure(context.Background(), svc); err != nil {
		return err
	}
	h.mu.Lock()
	h.config = next
	h.mu.Unlock()
	return nil
}

// merge 把清单里设置项的默认值与 cfg 合并成 JSON 对象（cfg 优先）。
func (h *Harness) merge(cfg map[string]any) (json.RawMessage, error) {
	out := map[string]any{}
	for _, f := range h.manifest.Settings {
		if len(f.Default) > 0 {
			out[f.Key] = f.Default
		}
	}
	maps.Copy(out, cfg)
	return json.Marshal(out)
}
