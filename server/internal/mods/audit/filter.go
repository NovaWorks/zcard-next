package audit

// 操作审计过滤器（）：变更类 admin 操作（POST/PUT/DELETE）自动落 audit_logs。
//
// 实现为 http.Filter（非 Kratos middleware）——中间件层的 Transporter 是内部
// *khttp.Transport 类型，拿不到原始 *http.Request（method/path/body）；
// Filter 层直接持有请求与响应状态（supplier HMAC 同款模式）。
//
// before/after 快照：由各模块注册的「路由前缀 → 取值函数」注册表提供；
// 未注册的路由仍记录操作元数据（无快照）。敏感字段脱敏（凭据永不入审计）。
// 纪律：审计写失败不阻断业务（异步落库；失败仅日志——1.x 纪律）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
)

// snapshotFn 快照取值函数（聚合键 → 变更前数据；由业务模块注册）。
type snapshotFn func(ctx context.Context, r *http.Request) (before map[string]any)

// snapshotRegistry 路由前缀 → 快照函数（各模块 service 声明自己的审计聚合键）。
var snapshotRegistry = map[string]snapshotFn{}

// RegisterSnapshot 注册快照函数（routePrefix 如 /api/v1/admin/settings）。
func RegisterSnapshot(routePrefix string, fn snapshotFn) {
	snapshotRegistry[routePrefix] = fn
}

// OpAuditFilter 操作审计过滤器工厂。
// signer：admin JWT 校验器（操作者身份取自令牌——鉴权中间件注入的 claims 只
// 存在于下游 handler ctx，不会写回 Filter 层的 *http.Request，故此处自行校验；
// HMAC 校验代价可忽略）。
// permOf：operation → 权限点（authz 目录查询注入，避免循环依赖）。
// 响应状态：仅 2xx 记录（错误响应未产生变更）。
func OpAuditFilter(repo *AuditRepo, signer *authn.Signer, permOf func(op string) (code string, ok bool), opOf func(r *http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 只审计变更类管理面操作（GET 不落）
			if (r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodDelete) ||
				!strings.HasPrefix(r.URL.Path, "/api/v1/admin/") {
				next.ServeHTTP(w, r)
				return
			}
			// Batch previews are read-only; execution writes a single transactional audit.
			if r.URL.Path == "/api/v1/admin/products/batch-content" || r.URL.Path == "/api/v1/admin/products/batch-content/preview" {
				next.ServeHTTP(w, r)
				return
			}
			// 请求载荷读取（body 恢复供后续解码）；插件设置与后台插件接口不读也不记请求体（P7）
			var bodyAfter map[string]any
			if !pluginBodyless(r.URL.Path) {
				bodyAfter = ReadBodyJSON(r)
			}

			rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
			next.ServeHTTP(rec, r)

			// 非 2xx：未产生变更不落审计
			if rec.code < 200 || rec.code >= 300 {
				return
			}
			in := OpLogInput{
				OperatorType: "admin",
				Action:       r.Method,
				Route:        r.URL.Path,
				IP:           clientIP(r),
				UserAgent:    truncate(r.UserAgent(), 255),
			}
			// 操作者：admin JWT 直接校验（见函数注释）；失败留 0 = 未知
			if signer != nil {
				if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
					if claims, err := signer.Verify(authn.RealmAdmin, strings.TrimSpace(tok)); err == nil {
						in.OperatorID = claims.Subject
					}
				}
			}
			if op := opOf(r); op != "" {
				if code, ok := permOf(op); ok {
					in.PermissionPoint = code
				}
			}
			// before：注册表命中时查库取旧值语义（各模块声明聚合键）
			if fn, ok := matchSnapshot(r.URL.Path); ok {
				in.Before = fn(r.Context(), r)
			}
			in.After = bodyAfter

			// 异步落库（repo 内部吞错——审计失败不影响业务）
			go repo.WriteOpLog(context.WithoutCancel(r.Context()), in)
		})
	}
}

// pluginBodyless 报告路径是否为插件设置（/api/v1/admin/plugins/{id}/settings）或后台插件接口
// （/api/v1/admin/plugins/{id}/routes/{routeId}）：插件自定义的敏感键名不在固定脱敏名单里，
// 接口请求体内容由插件决定，这两类只审计路径、操作者与结果。
func pluginBodyless(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/v1/admin/plugins/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if slices.Contains(parts, "") {
		return false
	}
	return (len(parts) == 2 && parts[1] == "settings") || (len(parts) == 3 && parts[1] == "routes")
}

// statusRecorder 捕获响应状态码。
type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// matchSnapshot 路由前缀匹配快照函数（最长前缀优先）。
func matchSnapshot(path string) (snapshotFn, bool) {
	best := ""
	var fn snapshotFn
	for prefix, f := range snapshotRegistry {
		if strings.HasPrefix(path, prefix) && len(prefix) > len(best) {
			best, fn = prefix, f
		}
	}
	return fn, best != ""
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.SplitN(xff, ",", 2)[0])
	}
	return truncate(r.RemoteAddr, 64)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ReadBodyJSON 读请求体为 map（body 恢复供后续解码；敏感字段脱敏）。
func ReadBodyJSON(r *http.Request) map[string]any {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil
	}
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	if len(body) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return nil
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/admin/inventory/") {
		// Import lines contain saleable credentials. Keep only inventory
		// identifiers and counters; the restored body still reaches the handler.
		metadata := map[string]any{}
		for key, value := range m {
			switch strings.ToLower(strings.ReplaceAll(key, "_", "")) {
			case "productid", "skuid", "importid", "id", "expectedrevision", "expectedversion":
				if inventoryAuditID(value) {
					metadata[key] = value
				}
			case "cardids":
				if ids, ok := value.([]any); ok {
					valid := true
					for _, id := range ids {
						valid = valid && inventoryAuditID(id)
					}
					if valid {
						metadata[key] = value
					}
				}
			case "dedup", "enable":
				if _, ok := value.(bool); ok {
					metadata[key] = value
				}
			case "lines":
				if lines, ok := value.([]any); ok {
					metadata["line_count"] = len(lines)
				}
			}
		}
		m = metadata
	}
	// 抽奖配置的 content 包含私密奖品；仅保留规则元数据，原请求体已恢复。
	if strings.HasPrefix(r.URL.Path, "/api/v1/admin/lottery/") {
		if prizes, ok := m["prizes"].([]any); ok {
			for _, raw := range prizes {
				if prize, ok := raw.(map[string]any); ok {
					delete(prize, "content")
				}
			}
		}
	}
	// Shared delivery content contains credentials; only configuration metadata is auditable.
	if strings.HasSuffix(r.URL.Path, "/delivery-sources") && strings.HasPrefix(r.URL.Path, "/api/v1/admin/products/") {
		if _, ok := m["content"]; ok {
			m["content"] = "****"
		}
	}
	if strings.HasPrefix(r.URL.Path, "/api/v1/admin/fulfillment/") && strings.HasSuffix(r.URL.Path, "/shipping") {
		if _, ok := m["address"]; ok {
			m["address"] = "****"
		}
	}
	// Settings wrap secrets inside value_json, so field-name redaction alone is insufficient.
	if r.URL.Path == "/api/v1/admin/settings/notify/smtp_password" || r.URL.Path == "/api/v1/admin/settings/notify/telegram_bot_token" || r.URL.Path == "/api/v1/admin/settings/notify/telegram" {
		for _, key := range []string{"value_json", "valueJson"} {
			if _, ok := m[key]; ok {
				m[key] = "****"
			}
		}
	}
	return redact(m)
}

// Protobuf JSON accepts decimal strings for uint64 IDs. Unknown aliases may
// also reach the filter, so never copy arbitrary strings or nested objects.
func inventoryAuditID(value any) bool {
	switch v := value.(type) {
	case float64:
		return v >= 0
	case string:
		if v == "" || len(v) > 20 {
			return false
		}
		for _, digit := range v {
			if digit < '0' || digit > '9' {
				return false
			}
		}
		return true
	}
	return false
}

// redact 敏感字段脱敏（凭据/密码/密钥永不入审计快照）。
func redact(m map[string]any) map[string]any {
	sensitive := map[string]bool{
		"code": true, "totp_code": true, "captcha_code": true, "challenge": true, "recovery_ticket": true, "recovery_code": true, "recovery_codes": true, "otpauth_url": true, "refresh_token": true, "access_token": true, "new_password": true,
		"current_password": true, "confirm_password": true, "currentpassword": true, "newpassword": true, "confirmpassword": true,
		"admin_password": true, "adminpassword": true, "query_password": true, "querypassword": true, "order_access_token": true, "orderaccesstoken": true,
		"bot_token": true, "telegram_bot_token": true, "smtp_password": true, "password": true, "secret": true, "credentials": true, "api_secret": true,
		"app_key": true, "config_json": true, "configjson": true, "new_secret": true, "private_key": true,
	}
	out := make(map[string]any, len(m))
	secretSetting := m["group"] == "notify" && (m["key"] == "smtp_password" || m["key"] == "telegram_bot_token" || m["key"] == "telegram")
	for k, v := range m {
		if secretSetting && (k == "value_json" || k == "valueJson") {
			out[k] = "****"
			continue
		}
		if sensitive[strings.ToLower(k)] {
			out[k] = "****"
			continue
		}
		switch value := v.(type) {
		case map[string]any:
			out[k] = redact(value)
		case []any:
			items := make([]any, len(value))
			for i, item := range value {
				if child, ok := item.(map[string]any); ok {
					items[i] = redact(child)
				} else {
					items[i] = item
				}
			}
			out[k] = items
		default:
			out[k] = v
		}
	}
	return out
}
