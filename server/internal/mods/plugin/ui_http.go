package plugin

import (
	"context"
	stderrors "errors"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
	"github.com/NovaWorks/zcard-next/server/web/pluginui"
	"github.com/go-kratos/kratos/v3/errors"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// RegisterUI 注册界面清单与界面文件托管；必须先于生成的 /api/v1/admin/plugins/{plugin_id} 与 SPA 兜底注册。
//
//	GET /api/v1/plugins/ui         前台界面清单（公开；分站、拆分部署为空）
//	GET /api/v1/admin/plugins/ui   后台界面清单（plugin:use）
//	GET /api/v1/admin/plugins/inject-eligibility  声明了注入的已安装插件的注入资格与原因（plugin:read）
//	GET /plugin-ui/loader.js       前台加载脚本（地址固定，短缓存）
//	GET /plugin-ui/{pluginId}/{digest}/{path}  插件安装包 ui/ 下的文件（只给当前摘要，长缓存）
func (s *AdminPluginService) RegisterUI(srv *khttp.Server) {
	r := srv.Route("/")
	r.GET("/api/v1/plugins/ui", s.uiManifestHTTP(UIStorefront))
	r.GET("/api/v1/admin/plugins/ui", s.uiManifestHTTP(UIAdmin))
	r.GET("/api/v1/admin/plugins/inject-eligibility", s.injectEligibilityHTTP)
	srv.HandlePrefix("/plugin-ui/", http.HandlerFunc(s.serveUI))
}

// uiManifestHTTP 返回“当前启用的插件界面清单”：进程内短缓存（见 Manager.UIManifest），启停、换代、撤销后
// 下次加载页面即生效；响应本身不让浏览器缓存。
func (s *AdminPluginService) uiManifestHTTP(surface UISurface) khttp.HandlerFunc {
	return func(c khttp.Context) error {
		if surface == UIAdmin {
			khttp.SetOperation(c, "/zcard.api.admin.v1.AdminPluginService/ListPluginUI")
		}
		out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
			if surface == UIAdmin {
				if _, err := s.authorize(ctx, permPluginUse, false, false); err != nil {
					return nil, err
				}
			}
			list, err := s.manager.UIManifest(ctx, surface)
			if err != nil {
				slog.Warn("plugin.ui_manifest_failed", "surface", surface, "err", err)
				return nil, errors.ServiceUnavailable("plugin.UI_UNAVAILABLE", "插件界面清单暂不可用")
			}
			return list, nil
		})(c, nil)
		if err != nil {
			return err
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		return c.Result(http.StatusOK, out)
	}
}

// injectEligibilityHTTP 返回声明了注入权限的已安装插件能否注入、不能时的原因（终审 F4），后台已安装列表展示。
func (s *AdminPluginService) injectEligibilityHTTP(c khttp.Context) error {
	khttp.SetOperation(c, "/zcard.api.admin.v1.AdminPluginService/ListInjectEligibility")
	out, err := c.Middleware(func(ctx context.Context, _ any) (any, error) {
		if _, err := s.authorize(ctx, "plugin:read", false, false); err != nil {
			return nil, err
		}
		list, err := s.manager.InjectEligibilities(ctx)
		if err != nil {
			slog.Warn("plugin.inject_eligibility_failed", "err", err)
			return nil, errors.ServiceUnavailable("plugin.UI_UNAVAILABLE", "插件注入资格暂不可用")
		}
		return map[string]any{"plugins": list}, nil
	})(c, nil)
	if err != nil {
		return err
	}
	c.Response().Header().Set("Cache-Control", "no-store")
	return c.Result(http.StatusOK, out)
}

// uiContentTypes 与 pc.UIFileAllowed 的扩展名白名单一一对应。
var uiContentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
	".json":  "application/json; charset=utf-8",
}

// uiHostPattern 是可以写进 CSP 的 Host（域名或 IPv4、[IPv6]，可带端口）；含 ;、空格等字符的 Host 会改写策略，一律拒绝。
var uiHostPattern = regexp.MustCompile(`^([A-Za-z0-9.-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]{1,5})?$`)

// serveUI 托管 /plugin-ui/ 下的加载脚本与插件界面文件。
//
// 插件文件的响应头：
//   - Content-Security-Policy：sandbox allow-scripts allow-forms（直接打开也是不透明来源），只允许加载本插件本摘要目录下的
//     脚本、样式、图片（另允许 data: 图片）、字体，禁止联网（connect-src 'none'）、禁止内联脚本与样式、只能被本站页面嵌入。
//     来源写绝对前缀 scheme://host/plugin-ui/{id}/{digest}/：沙箱页面是不透明来源，'self' 的匹配各浏览器不一致。
//   - X-Content-Type-Options: nosniff，Content-Type 按扩展名白名单；
//   - Cache-Control: public, max-age=31536000, immutable（地址带摘要，升级后换地址）。
//
// 只给插件当前生效的摘要；摘要不对、插件不在正常状态、文件不存在都是 404（不缓存）。拆分部署下插件文件一律 404。
func (s *AdminPluginService) serveUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/plugin-ui/")
	if rest == "loader.js" {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300") // 同一地址随版本变化，不能 immutable
		w.Header().Set("Content-Length", strconv.Itoa(len(pluginui.LoaderJS)))
		_, _ = w.Write(pluginui.LoaderJS)
		return
	}
	notFound := func() {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
	}
	pluginID, after, ok1 := strings.Cut(rest, "/")
	digest, name, ok2 := strings.Cut(after, "/")
	contentType := uiContentTypes[path.Ext(name)]
	if !ok1 || !ok2 || contentType == "" || s.manager.coordinator.readOnly {
		notFound()
		return
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	if !uiHostPattern.MatchString(r.Host) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "bad host", http.StatusBadRequest)
		return
	}
	b, err := s.manager.UIFile(r.Context(), pluginID, digest, name)
	if err != nil {
		var ce *pc.Error
		if !stderrors.Is(err, ErrUINotFound) && !stderrors.As(err, &ce) {
			slog.Warn("plugin.ui_file_failed", "plugin_id", pluginID, "err", err)
		}
		notFound()
		return
	}
	// pluginID 与 digest 已由 UIFile 按格式校验，可以放进策略。
	prefix := scheme + "://" + r.Host + "/plugin-ui/" + pluginID + "/" + digest + "/"
	h := w.Header()
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; default-src 'none'; script-src "+prefix+"; style-src "+prefix+
		"; img-src "+prefix+" data:; font-src "+prefix+"; connect-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = w.Write(b)
}
