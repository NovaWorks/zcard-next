package server

// installGuard 三态行为测试：未安装（/ 302、静态放行、/install 200）、
// 已安装（/install 静态提示页、其余直通）。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInstallGuardRedirects(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot) // 418：若直通则以 418 标记
	})

	t.Run("未安装：/ 302 /install", func(t *testing.T) {
		h := installGuard(func() bool { return false })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/install" {
			t.Fatalf("code=%d location=%q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("未安装：SPA 路由 302 /install", func(t *testing.T) {
		h := installGuard(func() bool { return false })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/", nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("code=%d", rec.Code)
		}
	})

	t.Run("未安装：静态资源放行", func(t *testing.T) {
		h := installGuard(func() bool { return false })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app-x.js", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("静态资源应直通: code=%d", rec.Code)
		}
	})

	t.Run("未安装：/install 200", func(t *testing.T) {
		h := installGuard(func() bool { return false })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/install", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("code=%d", rec.Code)
		}
	})

	t.Run("前台 API 返回可重试的 JSON", func(t *testing.T) {
		h := installGuard(func() bool { return false })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/storefront/categories", nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Location") != "" || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected storefront response: %d %v %s", rec.Code, rec.Header(), rec.Body)
		}
	})

	t.Run("已安装：/install 静态提示页", func(t *testing.T) {
		h := installGuard(func() bool { return true })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/install", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("code=%d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "系统已安装") {
			t.Fatalf("提示页缺少「系统已安装」: %s", rec.Body.String())
		}
	})

	t.Run("已安装：其余路径直通", func(t *testing.T) {
		h := installGuard(func() bool { return true })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("code=%d", rec.Code)
		}
	})
}

// 终审 F2：安装判定一旦为真就记在进程里，之后的请求不再查库（安装不可撤销）；未安装时每次都查。
func TestStickyInstalledQueriesUntilInstalled(t *testing.T) {
	calls, installed := 0, false
	check := stickyInstalled(func() bool { calls++; return installed })
	if check() || check() || calls != 2 {
		t.Fatalf("未安装时应每次都查: calls=%d", calls)
	}
	installed = true
	if !check() || calls != 3 {
		t.Fatal("安装后第一次应查到")
	}
	for i := 0; i < 100; i++ {
		if !check() {
			t.Fatal("安装后变回未安装")
		}
	}
	if calls != 3 {
		t.Fatalf("安装后仍在查库: calls=%d", calls)
	}
}

// 终审 F2：插件前台接口、访客签发、界面清单与后台插件接口不经语言中间件（它每个请求查两次设置表），
// 其余接口照旧。
func TestPluginHotOperationsSkipI18n(t *testing.T) {
	for op, want := range map[string]bool{
		"/api/v1/plugins/{pluginId}/routes/{routeId}":              true,
		"/api/v1/plugins/visitor":                                  true,
		"/api/v1/plugins/ui":                                       true,
		"/zcard.api.admin.v1.AdminPluginService/InvokePluginRoute": true,
		"/zcard.api.storefront.v1.StorefrontService/ListProducts":  false,
		"/api/v1/storefront/orders":                                false,
		"/zcard.api.admin.v1.AdminPluginService/ListPlugins":       false,
		"/api/v1/pluginsx/whatever":                                false,
	} {
		if got := pluginHotOperation(op); got != want {
			t.Errorf("%s: got %v want %v", op, got, want)
		}
	}
}
