package audit

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent/auditlog"
)

// P7：插件设置与后台插件接口只审计路径、操作者、结果，不记请求体（插件自定义的敏感键名不在固定脱敏名单里）；
// 处理器仍收到完整请求体。其他插件路径照旧记录请求体。
func TestPluginSettingsAndRoutesAuditOmitBody(t *testing.T) {
	repo, d := newAuditRepo(t)
	const token = "plugin-bot-token-123456"
	var seen []string
	filter := OpAuditFilter(repo, nil, func(string) (string, bool) { return "", false }, func(*http.Request) string { return "" })
	h := filter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = append(seen, string(b))
		w.WriteHeader(http.StatusOK)
	}))
	bodies := map[string]string{
		"/api/v1/admin/plugins/telegram-support/settings":         `{"values":{"botToken":"` + token + `","chatId":"-100"}}`,
		"/api/v1/admin/plugins/telegram-support/routes/records":   `{"token":"` + token + `"}`,
		"/api/v1/admin/plugins/telegram-support/routes/send-text": `{"text":"` + token + `"}`,
		"/api/v1/admin/plugins/telegram-support/data/purge":       `{"note":"kept"}`,
		"/api/v1/admin/plugins/telegram-support/routes/a/b":       `{"note":"kept"}`,
		"/api/v1/admin/plugins/telegram-support/settings/extra":   `{"note":"kept"}`,
	}
	method := map[string]string{"/api/v1/admin/plugins/telegram-support/settings": http.MethodPut}
	for path, body := range bodies {
		m := method[path]
		if m == "" {
			m = http.MethodPost
		}
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(m, path, strings.NewReader(body)))
	}
	if len(seen) != len(bodies) {
		t.Fatalf("handler 调用 %d 次", len(seen))
	}
	for _, b := range seen {
		if b == "" {
			t.Fatal("处理器没收到请求体")
		}
	}
	// 审计异步落库：等全部写入。
	deadline := time.Now().Add(5 * time.Second)
	for d.Client.AuditLog.Query().CountX(t.Context()) < len(bodies) {
		if time.Now().After(deadline) {
			t.Fatal("审计未落库")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, row := range d.Client.AuditLog.Query().Where(auditlog.RouteHasPrefix("/api/v1/admin/plugins/")).AllX(t.Context()) {
		raw, _ := json.Marshal(row)
		if strings.Contains(string(raw), token) {
			t.Fatalf("审计表出现插件敏感值: %s", raw)
		}
		bodyless := !strings.Contains(row.Route, "/data/") && !strings.HasSuffix(row.Route, "/a/b") && !strings.HasSuffix(row.Route, "/extra")
		if bodyless && row.After != nil {
			t.Fatalf("%s 记了请求体: %v", row.Route, row.After)
		}
		if !bodyless && row.After["note"] != "kept" {
			t.Fatalf("%s 其他插件路径应照旧记录请求体: %v", row.Route, row.After)
		}
		if row.Action == "" || row.Route == "" {
			t.Fatalf("缺路径或操作: %+v", row)
		}
	}
}
