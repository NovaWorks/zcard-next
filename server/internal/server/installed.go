package server

// EnsureInstalled 中间件（）：未安装时除 /install、/health、静态资源外一律 302 /install。
// i18n 中间件：Accept-Language 解析 → i18n.WithLocale（默认语言 settings.i18n，当前 zh_CN）。

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"

	settingsport "github.com/NovaWorks/zcard-next/server/internal/mods/settings/port"
	"github.com/NovaWorks/zcard-next/server/internal/platform/i18n"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
)

// pluginHotOperation 报告是否是插件的前台高频接口（/api/v1/plugins/ 下：访客签发、插件接口、界面清单）
// 或后台插件接口：这些接口不用语言设置，不经 i18nMiddleware，被拒绝的请求不查库。
func pluginHotOperation(operation string) bool {
	return strings.HasPrefix(operation, "/api/v1/plugins/") ||
		operation == "/zcard.api.admin.v1.AdminPluginService/InvokePluginRoute"
}

// Only the initial setup window can reach installer handlers. The service
// independently checks installation state when it acquires its lock.
func installGuard(isInstalled func(context.Context) (bool, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			const prefix = "/api/v1/admin/install"
			api := p == prefix || strings.HasPrefix(p, prefix+"/")
			if api || p == "/install" {
				w.Header().Set("Cache-Control", "no-store")
			}
			if p == "/health" {
				next.ServeHTTP(w, r)
				return
			}
			installed, err := isInstalled(r.Context())
			if err != nil {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "Service unavailable", http.StatusServiceUnavailable)
				return
			}
			if installed && api {
				http.NotFound(w, r)
				return
			}
			if !installed {
				// 安装页 / 健康检查 / 安装 API：放行
				if p == "/install" || api {
					next.ServeHTTP(w, r)
					return
				}
				if strings.HasPrefix(p, "/api/v1/storefront/") {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":503,"reason":"settings.STORE_UNAVAILABLE","message":"商城暂时无法连接，请稍后重试"}`))
					return
				}
				// 业务 API：302 安装向导
				if strings.HasPrefix(p, "/api/") {
					w.Header().Set("Location", "/install")
					w.WriteHeader(http.StatusFound)
					return
				}
				// 非 API：静态资源放行（安装页要加载 JS/CSS/字体）；
				// 其余（/ 首页、SPA 路由、/admin/ 后台等）一律 302 /install——
				// 客户访问首页即见安装入口，无需知道 /install 路径
				if isStaticAsset(p) {
					next.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Location", "/install")
				w.WriteHeader(http.StatusFound)
				return
			}
			// 已安装：/install 返回静态提示页（不依赖前端 JS——SPA 未加载
			// 也能看到提示）；其余路径直通
			if r.URL.Path == "/install" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(installedPage))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// installedPage 已安装提示页（服务端直出静态页；样式与新项目 UI 一致）。
const installedPage = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>系统已安装</title>
<style>
  body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
    background:linear-gradient(160deg,#eff6ff 0%,#f8fafc 60%,#eef2ff 100%);
    font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif;padding:24px}
  .card{width:100%;max-width:420px;background:#fff;border-radius:18px;box-shadow:0 24px 64px rgba(15,23,42,.12);
    padding:36px 32px;text-align:center;box-sizing:border-box}
  .icon{font-size:44px;margin-bottom:10px}
  h1{font-size:20px;font-weight:800;color:#0f172a;margin:0 0 8px}
  p{font-size:14px;color:#64748b;line-height:1.7;margin:0 0 22px}
  .links{display:flex;gap:10px;justify-content:center}
  a{display:inline-block;text-decoration:none;font-size:14px;font-weight:600;
    border-radius:10px;padding:10px 20px;transition:background .12s}
  a.primary{background:#2563eb;color:#fff}
  a.primary:hover{background:#1d4ed8}
  a.secondary{border:1px solid #e2e8f0;color:#334155}
  a.secondary:hover{background:#f8fafc}
</style>
</head>
<body>
  <div class="card">
    <div class="icon">🔒</div>
    <h1>系统已安装</h1>
    <p>安装已完成，本页为安装向导入口，无需重复安装。</p>
    <div class="links">
      <a class="primary" href="/">进入前台</a>
      <a class="secondary" href="/admin/">后台管理</a>
    </div>

  </div>
</body>
</html>`

// isStaticAsset 静态资源判定：/assets/ 目录（vite 产物）或常见资源扩展名放行；
// .html 视为 SPA 页面（vite-ssg 扁平页），未安装时也跳安装向导。
func isStaticAsset(p string) bool {
	if strings.HasPrefix(p, "/assets/") {
		return true
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".js", ".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico",
		".webp", ".woff", ".woff2", ".ttf", ".eot", ".map", ".txt", ".xml", ".json":
		return true
	}
	return false
}

// i18nMiddleware reads the current site language policy on every API request.
func i18nMiddleware(cfg settingsport.Provider) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			defaultLocale, enabledLocales := "zh_CN", []string{"zh_CN"}
			if cfg != nil {
				if raw, err := cfg.GetDefault(ctx, "i18n", "default_locale", nil); err == nil && len(raw) != 0 {
					_ = json.Unmarshal(raw, &defaultLocale)
				}
				if raw, err := cfg.GetDefault(ctx, "i18n", "enabled_locales", nil); err == nil && len(raw) != 0 {
					_ = json.Unmarshal(raw, &enabledLocales)
				}
			}
			policy := i18n.NewPolicy(defaultLocale, enabledLocales)
			locale := policy.Default
			if tr, ok := transport.FromServerContext(ctx); ok {
				locale = policy.AcceptLanguage(tr.RequestHeader().Get("Accept-Language"))
			}
			return handler(i18n.WithLocale(i18n.WithPolicy(ctx, policy), locale), req)
		}
	}
}
