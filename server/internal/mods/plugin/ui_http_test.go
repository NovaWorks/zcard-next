package plugin

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	adminv1 "github.com/NovaWorks/zcard-next/server/api/admin/v1"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"
	"github.com/go-kratos/kratos/v3/middleware"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// 界面清单接口：只列当前启用、授权有效的插件；前台公开、后台要 plugin:use；分站与拆分部署为空。
// /plugin-ui/{id}/{digest}/...：只给当前摘要，严格 CSP、nosniff、长缓存、按扩展名的 Content-Type；
// /plugin-ui/loader.js 固定地址、短缓存。
func TestUIHTTP(t *testing.T) {
	m, ctx, key := sqliteManager(t)
	m.packages.(*FilePackages).setOfficial(map[string]ed25519.PublicKey{"test-artifact": key.Public().(ed25519.PublicKey)})
	x, y, z := uniqueDriverID("hx"), uniqueDriverID("hy"), uniqueDriverID("hz")
	fx := fullUIPackage(t, key, x, "0.1.0")
	fz := fullUIPackage(t, key, z, "0.1.0")
	for _, f := range []packageFixture{fx, adminPagePackage(t, key, y, "0.1.0"), fz} {
		installDriver(t, ctx, m, f)
	}
	if err := lifecycle(t, ctx, m, fz, "disable", 2); err != nil {
		t.Fatal(err)
	}
	h := newHTTPHarness(t, m, testAuthorizer{"plugin:use": true})
	ids := func(body []byte) []string {
		t.Helper()
		var out UIManifest
		if err := json.Unmarshal(body, &out); err != nil || out.Plugins == nil {
			t.Fatalf("清单: %s", body)
		}
		var got []string
		for _, p := range out.Plugins {
			got = append(got, p.PluginID)
		}
		return got
	}

	w := h.do(httpCall{method: http.MethodGet, path: "/api/v1/plugins/ui"})
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Join(ids(w.Body.Bytes()), ",") != x ||
		!strings.Contains(w.Body.String(), `"plugin_id":"`+x+`"`) || !strings.Contains(w.Body.String(), `"digest":"`+fx.artifact.Descriptor.ArchiveSHA256+`"`) ||
		!strings.Contains(w.Body.String(), `"mount":"storefront.floating"`) || !strings.Contains(w.Body.String(), `"bridge":["send"]`) {
		t.Fatalf("前台清单: %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	if w = h.do(httpCall{method: http.MethodGet, path: "/api/v1/plugins/ui", host: "sub.test"}); w.Code != 200 || w.Body.String() != `{"plugins":[]}` {
		t.Fatalf("分站前台清单: %d %s", w.Code, w.Body.String())
	}
	w = h.do(httpCall{method: http.MethodGet, path: "/api/v1/admin/plugins/ui", headers: map[string]string{"X-Test-Admin": "2"}})
	if got := ids(w.Body.Bytes()); w.Code != 200 || len(got) != 2 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"mount":"admin.page"`) {
		t.Fatalf("后台清单: %d %s", w.Code, w.Body.String())
	}
	wantStatus(t, h.do(httpCall{method: http.MethodGet, path: "/api/v1/admin/plugins/ui"}), 401, "")
	noUse := newHTTPHarness(t, m, testAuthorizer{"plugin:read": true})
	wantStatus(t, noUse.do(httpCall{method: http.MethodGet, path: "/api/v1/admin/plugins/ui", headers: map[string]string{"X-Test-Admin": "2"}}), 403, "")
	if w = h.do(httpCall{method: http.MethodGet, path: "/api/v1/admin/plugins/ui", host: "sub.test", headers: map[string]string{"X-Test-Admin": "2"}}); w.Code != 200 || w.Body.String() != `{"plugins":[]}` {
		t.Fatalf("分站后台清单: %d %s", w.Code, w.Body.String())
	}

	// 界面文件。
	dx := fx.artifact.Descriptor.ArchiveSHA256
	base := "/plugin-ui/" + x + "/" + dx + "/"
	wantCSP := "sandbox allow-scripts allow-forms; default-src 'none'; script-src http://shop.test" + base + "; style-src http://shop.test" + base +
		"; img-src http://shop.test" + base + " data:; font-src http://shop.test" + base + "; connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"
	for name, ct := range map[string]string{
		"chat/index.html":       "text/html; charset=utf-8",
		"chat/app.js":           "text/javascript; charset=utf-8",
		"chat/icon.svg":         "image/svg+xml",
		"inject/storefront.mjs": "text/javascript; charset=utf-8",
	} {
		w = h.do(httpCall{method: http.MethodGet, path: base + name, host: "shop.test"})
		if w.Code != 200 || w.Header().Get("Content-Type") != ct || w.Header().Get("Content-Security-Policy") != wantCSP ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("%s: %d %v", name, w.Code, w.Header())
		}
	}
	if w = h.do(httpCall{method: http.MethodGet, path: base + "chat/index.html", host: "shop.test"}); w.Body.String() != "<!doctype html>" {
		t.Fatalf("内容: %q", w.Body.String())
	}
	// HTTPS（直连 TLS 或反代声明 https）时前缀用 https。
	w = h.do(httpCall{method: http.MethodGet, path: base + "chat/index.html", host: "shop.test", headers: map[string]string{"X-Forwarded-Proto": "https"}})
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src https://shop.test"+base+";") {
		t.Fatalf("https 前缀: %v", w.Header())
	}
	if w = h.do(httpCall{method: http.MethodHead, path: base + "chat/app.js", host: "shop.test"}); w.Code != 200 {
		t.Fatalf("HEAD = %d", w.Code)
	}
	// 摘要不对、大小写不同、目录、不存在、停用的插件、未安装的插件：404，且不缓存。
	notFound := []string{
		"/plugin-ui/" + x + "/" + strings.Repeat("0", 64) + "/chat/index.html",
		base + "Chat/index.html",
		base + "chat/",
		base + "chat/missing.js",
		base + "manifest.json",
		"/plugin-ui/" + z + "/" + fz.artifact.Descriptor.ArchiveSHA256 + "/chat/index.html",
		"/plugin-ui/" + uniqueDriverID("no") + "/" + dx + "/chat/index.html",
		"/plugin-ui/" + x + "/" + dx,
		"/plugin-ui/" + x,
	}
	for _, p := range notFound {
		if w = h.do(httpCall{method: http.MethodGet, path: p, host: "shop.test"}); w.Code != 404 || strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("%s = %d %v", p, w.Code, w.Header())
		}
	}
	if w = h.do(httpCall{method: http.MethodPost, path: base + "chat/index.html", host: "shop.test"}); w.Code != 405 {
		t.Fatalf("POST = %d", w.Code)
	}
	// Host 里有不能放进 CSP 的字符：拒绝。
	if w = h.do(httpCall{method: http.MethodGet, path: base + "chat/index.html", host: "shop.test;script-src-elem"}); w.Code != 400 {
		t.Fatalf("非法 Host = %d %v", w.Code, w.Header())
	}

	// 加载脚本：固定地址、内容与插件无关、短缓存（不用 immutable，同一地址随版本变化）。
	w = h.do(httpCall{method: http.MethodGet, path: "/plugin-ui/loader.js"})
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Header().Get("Cache-Control") != "public, max-age=300" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Body.Len() == 0 {
		t.Fatalf("loader.js: %d %v", w.Code, w.Header())
	}

	// 拆分部署：清单为空，界面文件 404；加载脚本照常。
	m.coordinator.readOnly = true
	if w = h.do(httpCall{method: http.MethodGet, path: "/api/v1/plugins/ui"}); w.Code != 200 || w.Body.String() != `{"plugins":[]}` {
		t.Fatalf("拆分部署清单: %d %s", w.Code, w.Body.String())
	}
	if w = h.do(httpCall{method: http.MethodGet, path: base + "chat/index.html", host: "shop.test"}); w.Code != 404 {
		t.Fatalf("拆分部署界面文件 = %d", w.Code)
	}
	if w = h.do(httpCall{method: http.MethodGet, path: "/plugin-ui/loader.js"}); w.Code != 200 {
		t.Fatalf("拆分部署 loader.js = %d", w.Code)
	}
	m.coordinator.readOnly = false

	// 读包只在第一次：之后反复取清单与文件都走摘要缓存（P14）。
	before := m.pkgCache.readCount(x)
	for i := 0; i < 3; i++ {
		h.do(httpCall{method: http.MethodGet, path: "/api/v1/plugins/ui"})
		h.do(httpCall{method: http.MethodGet, path: base + "chat/app.js", host: "shop.test"})
	}
	if after := m.pkgCache.readCount(x); after != before {
		t.Fatalf("重复读包: %d → %d", before, after)
	}
}

// 与 server/http.go 相同的注册顺序：/api/v1/admin/plugins/ui 不被生成的 /plugins/{plugin_id} 截走，
// /plugin-ui/ 与插件接口不落到 SPA 兜底。
func TestPluginHTTPRegistrationOrder(t *testing.T) {
	m, _, _ := sqliteManager(t)
	svc := NewAdminPluginService(m, testAuthorizer{"plugin:use": true, "plugin:read": true})
	srv := khttp.NewServer(khttp.Middleware(func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, in any) (any, error) {
			return next(tenancy.WithContext(authn.WithClaims(ctx, &authn.Claims{Subject: 2, RoleID: 2, Realm: authn.RealmAdmin}), tenancy.Main()), in)
		}
	}))
	svc.RegisterSettings(srv)
	svc.RegisterRoutes(srv)
	svc.RegisterUI(srv)
	adminv1.RegisterAdminPluginServiceHTTPServer(srv, svc)
	srv.HandlePrefix("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for _, c := range []struct{ method, path, want string }{
		{http.MethodGet, "/api/v1/admin/plugins/ui", `{"plugins":[]}`},
		{http.MethodGet, "/api/v1/admin/plugins/inject-eligibility", `{"plugins":[]}`},
		{http.MethodGet, "/api/v1/plugins/ui", `{"plugins":[]}`},
		{http.MethodPost, "/api/v1/plugins/visitor", `"visitor_token"`},
		{http.MethodPost, "/api/v1/plugins/none/routes/x", `plugin.ROUTE_NOT_FOUND`},
		{http.MethodGet, "/api/v1/admin/plugins/none/routes/x", `plugin.ROUTE_NOT_FOUND`},
		{http.MethodGet, "/plugin-ui/loader.js", "(function"},
		{http.MethodGet, "/plugin-ui/none/" + strings.Repeat("0", 64) + "/index.html", "404"},
	} {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code == http.StatusTeapot || !strings.Contains(w.Body.String(), c.want) {
			t.Fatalf("%s %s = %d %s", c.method, c.path, w.Code, w.Body.String())
		}
	}
}
