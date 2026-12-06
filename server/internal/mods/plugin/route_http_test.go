package plugin

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/conf"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// httpEchoRoutes 让接口原样报告宿主交给脚本的全部入参；rj 调 host.reject。
const httpEchoRoutes = `function echo(req){return {status:req.query.status?Number(req.query.status):200, headers:{"x-plugin-echo":"1"},
  body:{kind:req.caller.kind, visitor:req.caller.visitorId, member:req.caller.member, admin:req.caller.admin,
        method:req.method, headers:req.headers, query:req.query, body:req.body}}}
var routes={wh:echo, sf:echo, ad:echo, br:echo, bf:echo, big:echo, rj:function(){host.reject("请先填写昵称")}};`

// httpRouteManifest 在 hybridManifest 的基础上声明会员权限、一个 64 KiB 的 webhook、一个 20 KiB 的前台接口与一个会 reject 的接口。
func httpRouteManifest(t *testing.T, id string) pc.Manifest {
	t.Helper()
	m := hybridManifest(t, id)
	m.Scopes = append(m.Scopes, pc.ScopeMemberRead)
	m.Routes[0].MaxBodyBytes = 64 << 10
	m.Routes = append(m.Routes, pc.Route{ID: "big", Audience: pc.AudienceStorefront, MaxBodyBytes: 20 << 10}, pc.Route{ID: "rj", Audience: pc.AudienceStorefront})
	return m
}

// httpHarness 是经真实处理器与 Manager 的 HTTP 测试台：
//   - 过滤器：插件请求体上限（与正式装配相同）+ 按 Host 解析分站（sub.test 是分站 7，其余是主站）；
//   - 中间件：模拟 userAuthMiddleware 与 adminAuthMiddleware 注入的身份——
//     “Authorization: Bearer user-{id}” 是前台会员，“X-Test-Admin: {id}” 是后台管理员（1 是超管）。
type httpHarness struct {
	t   *testing.T
	m   *Manager
	svc *AdminPluginService
	srv *khttp.Server
}

func newHTTPHarness(t *testing.T, m *Manager, az testAuthorizer) *httpHarness {
	t.Helper()
	tenant := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tc := tenancy.Main()
			if strings.HasPrefix(r.Host, "sub.test") {
				tc = tenancy.Context{SubsiteID: 7, Host: r.Host}
			}
			next.ServeHTTP(w, r.WithContext(tenancy.WithContext(r.Context(), tc)))
		})
	}
	identity := func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, in any) (any, error) {
			if r, ok := khttp.RequestFromServerContext(ctx); ok {
				if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer user-"); ok {
					id, _ := strconv.ParseUint(v, 10, 64)
					ctx = authn.WithClaims(ctx, &authn.Claims{Subject: id, Username: "alice", Realm: authn.RealmUser})
				}
				if v := r.Header.Get("X-Test-Admin"); v != "" {
					id, _ := strconv.ParseUint(v, 10, 64)
					ctx = authn.WithClaims(ctx, &authn.Claims{Subject: id, RoleID: id, Realm: authn.RealmAdmin})
				}
			}
			return next(ctx, in)
		}
	}
	srv := khttp.NewServer(khttp.Filter(RequestBodyLimit, tenant), khttp.Middleware(identity))
	svc := NewAdminPluginService(m, az)
	svc.RegisterRoutes(srv)
	svc.RegisterUI(srv)
	return &httpHarness{t: t, m: m, svc: svc, srv: srv}
}

type httpCall struct {
	method, path, body, host, ip string
	headers                      map[string]string
}

func (h *httpHarness) do(c httpCall) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
	if c.host != "" {
		r.Host = c.host
	}
	if c.ip != "" {
		r.RemoteAddr = c.ip + ":5555"
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.srv.ServeHTTP(w, r)
	return w
}

// visitor 签发一个访客标识，返回令牌与访客 ID。
func (h *httpHarness) visitor(ip string) (string, string) {
	h.t.Helper()
	w := h.do(httpCall{method: http.MethodPost, path: "/api/v1/plugins/visitor", ip: ip})
	var out struct {
		Token string `json:"visitor_token"`
		ID    string `json:"visitor_id"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Token == "" || out.ID == "" {
		h.t.Fatalf("签发访客标识 = %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		h.t.Fatalf("访客标识可被缓存: %v", w.Header())
	}
	return out.Token, out.ID
}

type echoReply struct {
	Kind    string `json:"kind"`
	Visitor string `json:"visitor"`
	Member  *struct {
		ID       uint64
		Nickname string
	} `json:"member"`
	Admin *struct {
		ID   uint64
		Role string
	} `json:"admin"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Query   map[string]string `json:"query"`
	Body    json.RawMessage   `json:"body"`
}

func decodeEcho(t *testing.T, w *httptest.ResponseRecorder) echoReply {
	t.Helper()
	var out echoReply
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("接口应成功: %d %s", w.Code, w.Body.String())
	}
	return out
}

// wantStatus 核对状态码与错误 reason（kratos 错误 JSON）。
func wantStatus(t *testing.T, w *httptest.ResponseRecorder, code int, reason string) {
	t.Helper()
	var e struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != code || (reason != "" && e.Reason != reason) {
		t.Fatalf("want %d %s, got %d %s", code, reason, w.Code, w.Body.String())
	}
}

func sqliteManager(t *testing.T) (*Manager, context.Context, ed25519.PrivateKey) {
	t.Helper()
	d, cleanup, err := data.NewData(&conf.Data{Database: &conf.Data_Database{Driver: "sqlite", Source: filepath.Join(t.TempDir(), "http.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	ctx := tenancy.WithContext(context.Background(), tenancy.Main())
	if err = d.Client.Schema.Create(ctx); err != nil {
		t.Fatal(err)
	}
	p, key := testDriverPackages(t)
	m := newDriverManager(d, p)
	m.bindingBox = testBox(t, 3)
	return m, ctx, key
}

func routePath(id, route string) string { return "/api/v1/plugins/" + id + "/routes/" + route }
func adminRoutePathOf(id, route string) string {
	return "/api/v1/admin/plugins/" + id + "/routes/" + route
}

// 插件接口的 HTTP 入口：四种调用方的鉴权、分站拒绝、前台身份调后台页面接口被拒、未声明 404、
// 访客标识篡改 401、webhook 不要求登录、交给脚本的请求头、出参、reject 与停用后的状态码。
func TestRouteHTTPCallers(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	id := uniqueDriverID("rh")
	f := signedV3Package(t, key, httpRouteManifest(t, id), okDriverScript+httpEchoRoutes,
		zipEntry{"ui/panel.html", []byte("<!doctype html>")}, zipEntry{"ui/chat.html", []byte("<!doctype html>")})
	installDriver(t, ctx, m, f)
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	token, vid := h.visitor("10.0.0.1")
	visitor := map[string]string{"X-Zcard-Visitor": token}

	// webhook：不要求任何登录态；请求头小写、只取第一个值，Telegram 的密钥头原样交给脚本；
	// 带上的会员、访客身份一律丢弃。
	w := h.do(httpCall{method: http.MethodPost, path: routePath(id, "wh") + "?a=1&a=2", body: `{"update_id":1}`,
		headers: map[string]string{"X-Telegram-Bot-Api-Secret-Token": "s3cret", "Authorization": "Bearer user-9", "Proxy-Authorization": "Basic eA==",
			"X-Zcard-Visitor": token, "X-Order-Access-Token": "oat", "X-Theme-Preview": "pv", "Cookie": "a=b", "Content-Type": "application/json"}})
	e := decodeEcho(t, w)
	if e.Kind != "webhook" || e.Visitor != "" || e.Member != nil || e.Method != "POST" || e.Headers["x-telegram-bot-api-secret-token"] != "s3cret" ||
		e.Query["a"] != "1" || string(e.Body) != `{"update_id":1}` || e.Headers["content-type"] != "application/json" || !noCredentialHeaders(e.Headers) {
		t.Fatalf("webhook 入参: %+v", e)
	}
	if w.Header().Get("X-Plugin-Echo") != "1" || w.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Vary") != "Authorization, X-Zcard-Visitor" {
		t.Fatalf("出参响应头: %v", w.Header())
	}
	if w = h.do(httpCall{method: http.MethodPost, path: routePath(id, "wh") + "?status=202", body: `{}`}); w.Code != 202 {
		t.Fatalf("出参状态码 = %d", w.Code)
	}

	// storefront：必须带有效的访客标识；会员身份来自用户登录态，声明了 storefront:member:read 才给。
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`}), 401, "plugin.VISITOR_REQUIRED")
	tampered := []byte(token)
	tampered[len(tampered)/2] ^= 1
	for _, bad := range []string{string(tampered), token + "A", "not-a-token", strings.Repeat("A", 300)} {
		wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": bad}}), 401, "plugin.VISITOR_INVALID")
	}
	// 用别的实例密钥签发的标识（伪造）同样无效。
	other := newHTTPHarness(t, m, testAuthorizer{})
	m.bindingBox = testBox(t, 4)
	forged, _ := other.visitor("10.0.0.2")
	m.bindingBox = testBox(t, 3)
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": forged}}), 401, "plugin.VISITOR_INVALID")

	e = decodeEcho(t, h.do(httpCall{method: http.MethodGet, path: routePath(id, "sf"), headers: visitor}))
	if e.Kind != "visitor" || e.Visitor != vid || e.Member != nil || e.Method != "GET" || string(e.Body) != "null" {
		t.Fatalf("访客: %+v", e)
	}
	e = decodeEcho(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{"text":"hi"}`,
		headers: map[string]string{"X-Zcard-Visitor": token, "Authorization": "Bearer user-42", "Cookie": "a=b", "X-Order-Access-Token": "oat", "Proxy-Authorization": "x"}}))
	if e.Kind != "member" || e.Visitor != vid || e.Member == nil || e.Member.ID != 42 || e.Member.Nickname != "" ||
		!noCredentialHeaders(e.Headers) {
		t.Fatalf("会员（登录凭据与访客令牌不交给脚本；用户表没有昵称字段，昵称为空）: %+v", e)
	}
	// 登录名（可能是邮箱或手机号）不交给脚本（R27 第 3 项）。
	if w = h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`,
		headers: map[string]string{"X-Zcard-Visitor": token, "Authorization": "Bearer user-42"}}); strings.Contains(w.Body.String(), "alice") {
		t.Fatalf("登录名交给了脚本: %s", w.Body.String())
	}
	// 前台悬浮窗的 bridge 接口走前台入口；后台入口调它被拒。
	if e = decodeEcho(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "bf"), body: `{}`, headers: visitor})); e.Kind != "visitor" {
		t.Fatalf("前台 bridge: %+v", e)
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, "bf"), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}}), 403, "plugin.ROUTE_FORBIDDEN")

	// 前台身份（有效访客 + 会员）调后台接口、后台页面的 bridge 接口：一律 403。
	for _, r := range []string{"ad", "br"} {
		wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, r), body: `{}`,
			headers: map[string]string{"X-Zcard-Visitor": token, "Authorization": "Bearer user-42"}}), 403, "plugin.ROUTE_FORBIDDEN")
	}
	// 后台入口：要求 plugin:use；管理员身份与角色交给脚本，登录凭据不交。
	for _, r := range []string{"ad", "br"} {
		w = h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, r), body: `{}`, headers: map[string]string{"X-Test-Admin": "2", "Authorization": "Bearer admin-jwt"}})
		if e = decodeEcho(t, w); e.Kind != "admin" || e.Admin == nil || e.Admin.ID != 2 || e.Admin.Role != "operator" || e.Headers["authorization"] != "" {
			t.Fatalf("后台 %s: %+v", r, e)
		}
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, "ad"), body: `{}`}), 401, "")
	noUse := newHTTPHarness(t, m, testAuthorizer{"plugin:read": true})
	wantStatus(t, noUse.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, "br"), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}}), 403, "")
	// 后台入口不收 webhook、storefront 接口。
	for _, r := range []string{"wh", "sf"} {
		wantStatus(t, h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, r), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}}), 403, "plugin.ROUTE_FORBIDDEN")
	}

	// 分站域名：前台、回调、后台一律拒绝（本切片插件只在主站生效）。
	for _, c := range []httpCall{
		{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`, headers: visitor},
		{method: http.MethodPost, path: routePath(id, "bf"), body: `{}`, headers: visitor},
		{method: http.MethodPost, path: routePath(id, "wh"), body: `{}`},
		{method: http.MethodPost, path: adminRoutePathOf(id, "ad"), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}},
	} {
		c.host = "sub.test"
		wantStatus(t, h.do(c), 403, "plugin.ROUTE_FORBIDDEN")
	}

	// 未声明的接口、未安装的插件：404。
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "nope"), body: `{}`, headers: visitor}), 404, "plugin.ROUTE_NOT_FOUND")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(uniqueDriverID("no"), "sf"), body: `{}`, headers: visitor}), 404, "plugin.ROUTE_NOT_FOUND")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, "nope"), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}}), 404, "plugin.ROUTE_NOT_FOUND")

	// host.reject：422，原因可直接展示。
	w = h.do(httpCall{method: http.MethodPost, path: routePath(id, "rj"), body: `{}`, headers: visitor})
	wantStatus(t, w, 422, "plugin.ROUTE_REJECTED")
	if !strings.Contains(w.Body.String(), "请先填写昵称") {
		t.Fatalf("reject 原因: %s", w.Body.String())
	}

	// 停用：前台接口 503，webhook 照常放行。
	if err := lifecycle(t, ctx, m, f, "disable", 2); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`, headers: visitor}), 503, "plugin.ROUTE_UNAVAILABLE")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: adminRoutePathOf(id, "br"), body: `{}`, headers: map[string]string{"X-Test-Admin": "2"}}), 503, "plugin.ROUTE_UNAVAILABLE")
	if e = decodeEcho(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "wh"), body: `{}`})); e.Kind != "webhook" {
		t.Fatalf("停用后 webhook: %+v", e)
	}

	// 拆分部署：接口与访客标识都不可用。
	m.coordinator.readOnly = true
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "wh"), body: `{}`}), 503, "plugin.ROUTE_UNAVAILABLE")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: "/api/v1/plugins/visitor"}), 503, "plugin.ROUTE_UNAVAILABLE")
	m.coordinator.readOnly = false
}

// 请求体：按接口声明的上限（默认 16 KiB），前台、回调、后台入口都一样；只收 JSON，GET 不带请求体。
func TestRouteHTTPBodyLimit(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	id := uniqueDriverID("rb")
	f := signedV3Package(t, key, httpRouteManifest(t, id), okDriverScript+httpEchoRoutes,
		zipEntry{"ui/panel.html", []byte("<!doctype html>")}, zipEntry{"ui/chat.html", []byte("<!doctype html>")})
	installDriver(t, ctx, m, f)
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	token, _ := h.visitor("10.0.0.1")
	visitor := map[string]string{"X-Zcard-Visitor": token}
	admin := map[string]string{"X-Test-Admin": "2"}
	jsonOf := func(n int) string { return `"` + strings.Repeat("x", n-2) + `"` } // 恰好 n 字节的 JSON 字符串

	cases := []struct {
		path    string
		headers map[string]string
		limit   int
	}{
		{routePath(id, "sf"), visitor, pc.DefaultRouteBodyBytes},
		{routePath(id, "big"), visitor, 20 << 10},
		{routePath(id, "wh"), nil, 64 << 10},
		{adminRoutePathOf(id, "ad"), admin, pc.DefaultRouteBodyBytes},
	}
	for _, c := range cases {
		if w := h.do(httpCall{method: http.MethodPost, path: c.path, body: jsonOf(c.limit), headers: c.headers}); w.Code != 200 {
			t.Fatalf("%s 恰好 %d 字节 = %d %s", c.path, c.limit, w.Code, w.Body.String())
		}
		wantStatus(t, h.do(httpCall{method: http.MethodPost, path: c.path, body: jsonOf(c.limit + 1), headers: c.headers}), 413, "plugin.ROUTE_BODY_TOO_LARGE")
	}
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `not json`, headers: visitor}), 400, "plugin.ROUTE_BODY_INVALID")
	wantStatus(t, h.do(httpCall{method: http.MethodGet, path: routePath(id, "sf"), body: `{}`, headers: visitor}), 400, "plugin.ROUTE_BODY_INVALID")
	if e := decodeEcho(t, h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), headers: visitor})); string(e.Body) != "null" {
		t.Fatalf("空请求体: %+v", e)
	}
	if w := h.do(httpCall{method: http.MethodPut, path: routePath(id, "sf"), body: `{}`, headers: visitor}); w.Code != 404 && w.Code != 405 {
		t.Fatalf("PUT = %d", w.Code)
	}
}

// 限流：按“插件 + 接口 + 访客（webhook 按 IP，后台按管理员）”各自一个令牌桶；超出 429；
// 签发访客标识按 IP 限流。
func TestRouteHTTPRateLimit(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	id := uniqueDriverID("rl")
	f := signedV3Package(t, key, httpRouteManifest(t, id), okDriverScript+httpEchoRoutes,
		zipEntry{"ui/panel.html", []byte("<!doctype html>")}, zipEntry{"ui/chat.html", []byte("<!doctype html>")})
	installDriver(t, ctx, m, f)
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { return now }
	h.svc.routeLimit = newRateLimiter(1, 3, 100)
	h.svc.routeLimit.now = clock
	h.svc.visitorLimit = newRateLimiter(1, 2, 100)
	h.svc.visitorLimit.now = clock

	a, _ := h.visitor("10.0.0.1")
	b, _ := h.visitor("10.0.0.1")
	wantStatus(t, h.do(httpCall{method: http.MethodPost, path: "/api/v1/plugins/visitor", ip: "10.0.0.1"}), 429, "plugin.RATE_LIMITED")
	h.visitor("10.0.0.9") // 别的 IP 不受影响

	call := func(route, token, ip string) *httptest.ResponseRecorder {
		var hd map[string]string
		if token != "" {
			hd = map[string]string{"X-Zcard-Visitor": token}
		}
		return h.do(httpCall{method: http.MethodPost, path: routePath(id, route), body: `{}`, headers: hd, ip: ip})
	}
	for i := 0; i < 3; i++ {
		if w := call("sf", a, "10.0.0.1"); w.Code != 200 {
			t.Fatalf("第 %d 次 = %d", i+1, w.Code)
		}
	}
	w := call("sf", a, "10.0.0.1")
	wantStatus(t, w, 429, "plugin.RATE_LIMITED")
	if w.Header().Get("Retry-After") == "" {
		t.Fatalf("429 缺 Retry-After: %v", w.Header())
	}
	// 同一 IP 的另一个访客、同一访客的另一个接口各有自己的桶。
	if w = call("sf", b, "10.0.0.1"); w.Code != 200 {
		t.Fatalf("另一个访客 = %d", w.Code)
	}
	if w = call("bf", a, "10.0.0.1"); w.Code != 200 {
		t.Fatalf("另一个接口 = %d", w.Code)
	}
	// webhook 按 IP。
	for i := 0; i < 3; i++ {
		if w = call("wh", "", "10.0.0.5"); w.Code != 200 {
			t.Fatalf("webhook 第 %d 次 = %d", i+1, w.Code)
		}
	}
	wantStatus(t, call("wh", "", "10.0.0.5"), 429, "plugin.RATE_LIMITED")
	if w = call("wh", "", "10.0.0.6"); w.Code != 200 {
		t.Fatalf("另一个 IP 的 webhook = %d", w.Code)
	}
	// 时间过去后令牌恢复。
	now = now.Add(2 * time.Second)
	if w = call("sf", a, "10.0.0.1"); w.Code != 200 {
		t.Fatalf("恢复后 = %d", w.Code)
	}
}

// noCredentialHeaders 报告交给脚本的请求头里没有任何携带登录态或凭据的头（webhook 也一样）。
func noCredentialHeaders(h map[string]string) bool {
	for _, k := range []string{"authorization", "proxy-authorization", "cookie", "x-zcard-visitor", "x-order-access-token", "x-theme-preview"} {
		if _, ok := h[k]; ok {
			return false
		}
	}
	return true
}

// 按 IP 的总量闸门（R27 第 1 项）：前台插件接口（storefront 与前台 bridge）在按访客限流之外，
// 再按“插件 + 来源 IP”限流，同一 IP 换访客标识也绕不过；webhook 不受影响；别的 IP、别的插件各自一桶。
func TestRouteHTTPIPLimit(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	ui := []zipEntry{{"ui/panel.html", []byte("<!doctype html>")}, {"ui/chat.html", []byte("<!doctype html>")}}
	id, other := uniqueDriverID("ri"), uniqueDriverID("ro")
	installDriver(t, ctx, m, signedV3Package(t, key, httpRouteManifest(t, id), okDriverScript+httpEchoRoutes, ui...))
	installDriver(t, ctx, m, signedV3Package(t, key, httpRouteManifest(t, other), okDriverScript+httpEchoRoutes, ui...))
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	now := time.Unix(1_800_000_000, 0)
	h.svc.visitorLimit = newRateLimiter(1000, 1000, 100)
	h.svc.ipLimit = newRateLimiter(1, 4, 100)
	h.svc.ipLimit.now = func() time.Time { return now }

	call := func(plugin, route, token, ip string) *httptest.ResponseRecorder {
		var hd map[string]string
		if token != "" {
			hd = map[string]string{"X-Zcard-Visitor": token}
		}
		return h.do(httpCall{method: http.MethodPost, path: routePath(plugin, route), body: `{}`, headers: hd, ip: ip})
	}
	// 同一 IP 每次换一个新访客标识：前 4 次（突发）放行，第 5 次 429；前台 bridge 与 storefront 共用这一桶。
	for i := 0; i < 4; i++ {
		tok, _ := h.visitor("10.1.0.1")
		route := "sf"
		if i%2 == 1 {
			route = "bf"
		}
		if w := call(id, route, tok, "10.1.0.1"); w.Code != 200 {
			t.Fatalf("第 %d 个访客 = %d %s", i+1, w.Code, w.Body.String())
		}
	}
	fresh, _ := h.visitor("10.1.0.1")
	w := call(id, "sf", fresh, "10.1.0.1")
	wantStatus(t, w, 429, "plugin.RATE_LIMITED")
	if w.Header().Get("Retry-After") == "" {
		t.Fatalf("429 缺 Retry-After: %v", w.Header())
	}
	wantStatus(t, call(id, "bf", fresh, "10.1.0.1"), 429, "plugin.RATE_LIMITED")
	// IPv6 同一 /64 共用一桶。
	h.svc.ipLimit = newRateLimiter(1, 1, 100)
	h.svc.ipLimit.now = func() time.Time { return now }
	if w = call(id, "sf", fresh, "2001:db8:1:2::1"); w.Code != 200 {
		t.Fatalf("IPv6 第一次 = %d", w.Code)
	}
	wantStatus(t, call(id, "sf", fresh, "2001:db8:1:2::ffff"), 429, "plugin.RATE_LIMITED")
	h.svc.ipLimit = newRateLimiter(1, 4, 100)
	h.svc.ipLimit.now = func() time.Time { return now }
	for i := 0; i < 4; i++ {
		tok, _ := h.visitor("10.1.0.1")
		if w = call(id, "sf", tok, "10.1.0.1"); w.Code != 200 {
			t.Fatalf("重置后第 %d 个访客 = %d", i+1, w.Code)
		}
	}
	wantStatus(t, call(id, "sf", fresh, "10.1.0.1"), 429, "plugin.RATE_LIMITED")
	// 别的 IP、同 IP 的别的插件不受影响；webhook 不叠加这一层。
	if w = call(id, "sf", fresh, "10.1.0.2"); w.Code != 200 {
		t.Fatalf("别的 IP = %d", w.Code)
	}
	if w = call(other, "sf", fresh, "10.1.0.1"); w.Code != 200 {
		t.Fatalf("同 IP 别的插件 = %d", w.Code)
	}
	for i := 0; i < 6; i++ {
		if w = call(id, "wh", "", "10.1.0.1"); w.Code != 200 {
			t.Fatalf("webhook 第 %d 次 = %d", i+1, w.Code)
		}
	}
	// 时间过去后恢复。
	now = now.Add(2 * time.Second)
	if w = call(id, "sf", fresh, "10.1.0.1"); w.Code != 200 {
		t.Fatalf("恢复后 = %d", w.Code)
	}
}

// 默认取值下，同一 NAT（同一出口 IP）后 50 个正常访客各开着聊天窗按 3 秒轮询、偶尔发消息，持续 1 分钟，全部放行；
// 不同 IP 互不影响。
func TestRouteHTTPIPLimitDefaultsAllowNAT(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	id := uniqueDriverID("rn")
	installDriver(t, ctx, m, signedV3Package(t, key, httpRouteManifest(t, id), okDriverScript+httpEchoRoutes,
		zipEntry{"ui/panel.html", []byte("<!doctype html>")}, zipEntry{"ui/chat.html", []byte("<!doctype html>")}))
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	now := time.Unix(1_800_000_000, 0)
	clock := func() time.Time { return now }
	h.svc.routeLimit.now, h.svc.ipLimit.now, h.svc.visitorLimit.now = clock, clock, clock
	const visitors = 50
	tokens := make([]string, visitors)
	for i := range tokens {
		tokens[i], _ = h.visitor("10.2.0.1")
		now = now.Add(2 * time.Second) // 签发按 IP 每 2 秒 1 个（每个浏览器只签一次）
	}
	// 每 100 毫秒一个时间片；第 i 个访客在 i*60ms 相位上每 3 秒轮询一次，每 15 秒另发一条消息。
	for tick := 0; tick < 600; tick++ {
		ms := tick * 100
		for i, tok := range tokens {
			phase := (i * 60) % 3000
			if ms%3000 == phase-phase%100 {
				if w := h.do(httpCall{method: http.MethodPost, path: routePath(id, "bf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": tok}, ip: "10.2.0.1"}); w.Code != 200 {
					t.Fatalf("第 %d 毫秒访客 %d 轮询 = %d", ms, i, w.Code)
				}
				if ms%15000 == phase-phase%100 {
					if w := h.do(httpCall{method: http.MethodPost, path: routePath(id, "sf"), body: `{}`, headers: map[string]string{"X-Zcard-Visitor": tok}, ip: "10.2.0.1"}); w.Code != 200 {
						t.Fatalf("第 %d 毫秒访客 %d 发消息 = %d", ms, i, w.Code)
					}
				}
			}
		}
		now = now.Add(100 * time.Millisecond)
	}
}
