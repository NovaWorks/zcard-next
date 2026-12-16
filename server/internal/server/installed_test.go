package server

// installGuard 三态行为测试：未安装（/ 302、静态放行、/install 200）、
// 已安装（/install 静态提示页、其余直通）。

import (
	"context"
	"errors"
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
		h := installGuard(func(context.Context) (bool, error) { return false, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/install" {
			t.Fatalf("code=%d location=%q", rec.Code, rec.Header().Get("Location"))
		}
	})

	t.Run("未安装：SPA 路由 302 /install", func(t *testing.T) {
		h := installGuard(func(context.Context) (bool, error) { return false, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/", nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("code=%d", rec.Code)
		}
	})

	t.Run("未安装：静态资源放行", func(t *testing.T) {
		h := installGuard(func(context.Context) (bool, error) { return false, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app-x.js", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("静态资源应直通: code=%d", rec.Code)
		}
	})

	t.Run("未安装：/install 200", func(t *testing.T) {
		h := installGuard(func(context.Context) (bool, error) { return false, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/install", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("code=%d", rec.Code)
		}
	})

	t.Run("前台 API 返回可重试的 JSON", func(t *testing.T) {
		h := installGuard(func(context.Context) (bool, error) { return false, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/storefront/categories", nil))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Location") != "" || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected storefront response: %d %v %s", rec.Code, rec.Header(), rec.Body)
		}
	})

	t.Run("已安装：/install 静态提示页", func(t *testing.T) {
		h := installGuard(func(context.Context) (bool, error) { return true, nil })(next)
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
		h := installGuard(func(context.Context) (bool, error) { return true, nil })(next)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusTeapot {
			t.Fatalf("code=%d", rec.Code)
		}
	})
}

func TestInstallAPIClosed(t *testing.T) {
	for _, p := range []string{"/api/v1/admin/install", "/api/v1/admin/install/test", "/api/v1/admin/install/status", "/api/v1/admin/install/"} {
		for _, method := range []string{"GET", "POST", "PUT"} {
			for _, want := range []int{404, 503} {
				h := installGuard(func(context.Context) (bool, error) {
					if want == 503 {
						return false, errors.New("database unavailable")
					}
					return true, nil
				})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("installer reached") }))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(method, p, nil))
				if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s %s: %d", method, p, w.Code)
				}
			}
		}
	}
}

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
