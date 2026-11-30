//go:build fullstack

package web

import (
	"bytes"
	"context"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

// Standalone services always use the bundled entry, regardless of the shop's theme.
func NewSocialPageHandler(next http.Handler, resolve func(context.Context, string) (bool, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		name := ""
		if r.URL.Path == "/service-page/login" || r.URL.Path == "/service-page/register" || r.URL.Path == "/service-page/forgot-password" {
			// Old service-page links share the active storefront's authentication UI.
			target := strings.TrimPrefix(r.URL.Path, "/service-page")
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, target, http.StatusFound)
			return
		} else if strings.HasPrefix(r.URL.Path, "/service-page/") {
			name = strings.TrimPrefix(path.Clean(r.URL.Path), "/")
			if !strings.HasPrefix(name, "service-page/assets/") && !strings.HasPrefix(name, "service-page/icons/") {
				http.NotFound(w, r)
				return
			}
		} else {
			slug := strings.Trim(r.URL.Path, "/")
			if slug == "" || strings.Contains(slug, "/") || strings.Contains(slug, ".") {
				next.ServeHTTP(w, r)
				return
			}
			enabled, err := resolve(r.Context(), slug)
			if err != nil {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "服务页面暂时无法读取", http.StatusServiceUnavailable)
				return
			}
			if !enabled {
				next.ServeHTTP(w, r)
				return
			}
			name = "service-page/service.html"
		}
		raw, err := fs.ReadFile(storefrontFS, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(name, "service-page/assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(raw))
	})
}
