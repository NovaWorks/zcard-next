package settings

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// /plugin-ui 是宿主保留前缀：主题中间件（含预览令牌处理）直接放行给后面的处理器。
func TestThemeMiddlewareReservesPluginUI(t *testing.T) {
	t.Chdir(t.TempDir())
	svc := NewAdminSettingsService(NewSettingsUsecase(&themeMemoryRepo{values: map[string]json.RawMessage{}}))
	h := svc.ThemeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for _, p := range []string{"/plugin-ui/x/y/chat?theme_preview=expired", "/plugin-ui?theme_preview=expired"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if w.Code != http.StatusTeapot {
			t.Fatalf("%s = %d", p, w.Code)
		}
	}
	// 对照：非保留路径会处理预览令牌（过期令牌返回 410）。
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/plugin-uix?theme_preview=expired", nil))
	if w.Code != http.StatusGone {
		t.Fatalf("对照 = %d", w.Code)
	}
}
