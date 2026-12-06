//go:build fullstack

// Package web SPA 服务（fullstack 形态，规划 §10.1）。
//
// 消费 web 锚点包的 DistFS：storefront 兜底根 + admin 独立前缀；
// 未匹配路径回落 index.html（前端路由接管）。缓存纪律（铁律 8）：
// index.html 永不缓存（no-store），hash 资产长缓存 immutable。
package web

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/theme"
	rootweb "github.com/NovaWorks/zcard-next/server/web"
)

var (
	storefrontFS fs.FS
	adminFS      fs.FS
)

func init() {
	var err error
	if storefrontFS, err = fs.Sub(rootweb.DistFS, "storefront"); err != nil {
		panic("web: storefront 子树缺失")
	}
	if adminFS, err = fs.Sub(rootweb.DistFS, "admin"); err != nil {
		panic("web: admin 子树缺失")
	}
}

// Available 是否 fullstack 形态（server 接线分流：true 才挂 SPA 路由）。
func Available() bool { return true }

// Handler SPA 静态服务。
type Handler struct {
	root        fs.FS
	prefix      string // 挂载前缀（如 /admin；strip 后再查 FS）
	indexBytes  []byte
	activeTheme func(context.Context) *theme.Theme
	bot         BotRenderer // 爬虫动态渲染（storefront 专属；admin 为 nil）
	// pluginLoader 前台页面注入插件加载脚本（P9，只有前台开启；后台页面不注入）。
	pluginLoader bool
}

// NewStorefrontHandler 前台 SPA（兜底根，无前缀；botRenderer 可为 nil）。
func NewStorefrontHandler(botRenderer BotRenderer, activeTheme ...func(context.Context) *theme.Theme) *Handler {
	h := newHandler(storefrontFS, "", botRenderer)
	h.pluginLoader = true
	if len(activeTheme) > 0 {
		h.activeTheme = activeTheme[0]
	}
	return h
}

// NewAdminHandler 管理后台 SPA（挂 /admin 前缀；请求路径剥前缀后查 FS）。
func NewAdminHandler() *Handler { return newHandler(adminFS, "/admin", nil) }

// ServeAt uses a request-local copy so changing the entry never races asset requests.
func (h *Handler) ServeAt(w http.ResponseWriter, r *http.Request, base string) {
	local := *h
	local.prefix = base
	local.indexBytes = []byte(strings.ReplaceAll(string(h.indexBytes), `name="zcard-admin-base" content="/admin/"`, `name="zcard-admin-base" content="`+base+`/"`))
	local.indexBytes = []byte(strings.ReplaceAll(string(local.indexBytes), `<base href="/admin/">`, `<base href="`+base+`/">`))
	local.ServeHTTP(w, r)
}

func newHandler(root fs.FS, prefix string, bot BotRenderer) *Handler {
	h := &Handler{root: root, prefix: prefix, bot: bot}
	if b, err := fs.ReadFile(root, "index.html"); err == nil {
		h.indexBytes = b
	}
	return h
}

// ServeHTTP keeps installed theme assets intact. SEO-enabled themes receive
// request-time metadata for all UAs; Classic and legacy themes retain bot rendering.
// Embedded SSG pages remain available as path + ".html".
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	// Keep embedded assets available to already-open Classic pages. Reserved
	// service routes must never be intercepted by an installed storefront theme.
	if h.prefix == "" && h.activeTheme != nil && themePagePath(r.URL.Path) {
		if t := h.activeTheme(r.Context()); t != nil {
			if path.Ext(r.URL.Path) != "" && strings.Count(strings.Trim(r.URL.Path, "/"), "/") == 0 && r.URL.Path != "/index.html" {
				http.NotFound(w, r)
				return
			}
			// Existing themes continue to use Classic's crawler renderer unless opted in.
			if !theme.SupportsServerSEO(t) && h.bot != nil {
				w.Header().Add("Vary", "User-Agent")
				if (theme.RuntimeFromContext(r.Context()) == nil || !theme.RuntimeFromContext(r.Context()).Preview) && isBotRequest(r) && h.bot.TryRenderBot(w, r) {
					return
				}
			}
			renderer, _ := h.bot.(theme.PageRenderer)
			if theme.ServePage(w, r, t, renderer) {
				return
			}
		}
	}
	// SEO-enabled themes above use identical metadata and status codes for every UA.
	// Classic retains its dedicated bot rendering path.
	if h.bot != nil && h.prefix == "" && themePagePath(r.URL.Path) {
		w.Header().Add("Vary", "User-Agent")
		if (theme.RuntimeFromContext(r.Context()) == nil || !theme.RuntimeFromContext(r.Context()).Preview) && isBotRequest(r) && h.bot.TryRenderBot(w, r) {
			return
		}
	}
	p := r.URL.Path
	if h.prefix != "" {
		p = strings.TrimPrefix(p, h.prefix) // /admin/assets/x → assets/x
	}
	up := strings.TrimPrefix(path.Clean("/"+p), "/")
	// 根（""）走 SPA 回落；清洗后仍含穿越段（理论不可达）拒绝
	if up == "" || up == "index.html" {
		h.serveIndex(w, r)
		return
	}
	if strings.Contains(up, "../") || up == ".." {
		http.NotFound(w, r)
		return
	}
	if f, err := h.root.Open(up); err == nil {
		st, statErr := f.Stat()
		if statErr == nil && !st.IsDir() {
			defer f.Close()
			// hash 资产内容寻址：长缓存 immutable
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			http.ServeContent(w, r, st.Name(), time.Time{}, f.(io.ReadSeeker))
			return
		}
		_ = f.Close()
	}
	// Missing build assets are not application routes. Never return HTML for JS/CSS.
	if strings.HasPrefix(up, "assets/") || isAssetPath(up) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	// SSG 静态页（vite-ssg 扁平产物）：路径 + .html（/product/1 → product/1.html）
	if f, err := h.root.Open(up + ".html"); err == nil {
		st, statErr := f.Stat()
		if statErr == nil && !st.IsDir() {
			defer f.Close()
			h.serveStaticHTML(w, r, f, st)
			return
		}
		_ = f.Close()
	}
	h.serveIndex(w, r)
}

// serveStaticHTML SSG 静态页：短缓存（内容随发布更新）。
func (h *Handler) serveStaticHTML(w http.ResponseWriter, r *http.Request, f fs.File, st fs.FileInfo) {
	b, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "page unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if theme.RuntimeFromContext(r.Context()) != nil {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodHead {
			_, _ = w.Write(h.page(theme.InjectRuntime(b, r.Context()), r.Context()))
		}
		return
	}
	// 无运行时：加载脚本标签固定不变，页面仍可短缓存，条件请求照旧按文件修改时间判断。
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r, st.Name(), st.ModTime(), bytes.NewReader(h.page(b, r.Context())))
}

// page 给前台页面加插件加载脚本（后台处理器不加；预览时 InjectPluginLoader 自行跳过）。
func (h *Handler) page(b []byte, ctx context.Context) []byte {
	if !h.pluginLoader {
		return b
	}
	return theme.InjectPluginLoader(b, ctx)
}

// serveIndex SPA 回落：index.html 永不缓存（新版本发布即生效）。
func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	if h.indexBytes == nil {
		http.Error(w, "index.html missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(h.page(theme.InjectRuntime(h.indexBytes, r.Context()), r.Context()))
}

func themePagePath(p string) bool {
	for _, prefix := range []string{"/api", "/uploads", "/health", "/payments", "/install", "/templates", "/assets", "/plugin-ui"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return false
		}
	}
	return true
}

// Keep dotted application routes (for example /posts/release.v2) working.
func isAssetPath(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".js", ".mjs", ".css", ".map", ".json", ".wasm", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".avif", ".ico", ".woff", ".woff2", ".ttf", ".otf", ".mp4", ".webm", ".mp3":
		return true
	}
	return false
}
