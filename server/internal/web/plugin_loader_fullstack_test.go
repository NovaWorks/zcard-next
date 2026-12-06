//go:build fullstack

package web

import (
	"archive/zip"
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/NovaWorks/zcard-next/server/internal/platform/theme"
)

type fakeBot struct{}

func (fakeBot) TryRenderBot(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(`<html><head><title>bot</title></head><body>BOT_RENDERED</body></html>`))
	return true
}

// P9：所有返回前台主题页面的分支都注入插件加载脚本（恰好一个标签，其余字节与原页面一致）；
// 主题预览、爬虫渲染与后台页面不注入；无运行时的 SSG 页保留原有 max-age=300 缓存语义。
func TestPluginLoaderInjectedIntoThemePages(t *testing.T) {
	const indexHTML = `<html><head><title>shop</title></head><body><div id="app"></div></body></html>`
	const loginHTML = `<html><head><title>login</title></head><body>LOGIN</body></html>`
	modTime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	files := fstest.MapFS{
		"index.html":    {Data: []byte(indexHTML)},
		"login.html":    {Data: []byte(loginHTML), ModTime: modTime},
		"assets/app.js": {Data: []byte("app")},
	}
	h := newHandler(files, "", fakeBot{})
	h.pluginLoader = true
	plain, runtime, preview := context.Background(), theme.WithRuntime(context.Background(), &theme.Runtime{Key: "classic"}), theme.WithRuntime(context.Background(), &theme.Runtime{Key: "classic", Preview: true})
	serve := func(ctx context.Context, method, p, ua string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, p, nil).WithContext(ctx)
		r.Header.Set("User-Agent", ua)
		h.ServeHTTP(w, r)
		return w
	}
	withLoader := func(page string) string {
		return strings.Replace(page, "</head>", theme.PluginLoaderTag+"</head>", 1)
	}

	t.Run("Classic 首页 serveIndex", func(t *testing.T) {
		for _, p := range []string{"/", "/index.html", "/product/12"} {
			w := serve(plain, "GET", p, "Mozilla")
			if w.Code != 200 || w.Body.String() != withLoader(indexHTML) || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s: %d %q %v", p, w.Code, w.Body.String(), w.Header())
			}
		}
		if body := serve(runtime, "GET", "/", "Mozilla").Body.String(); strings.Count(body, theme.PluginLoaderTag) != 1 || !strings.Contains(body, "zcard-theme-runtime") {
			t.Fatalf("有运行时: %s", body)
		}
		if body := serve(preview, "GET", "/", "Mozilla").Body.String(); strings.Contains(body, "loader.js") || !strings.Contains(body, "zcard-theme-runtime") {
			t.Fatalf("预览: %s", body)
		}
	})

	t.Run("SSG 页无运行时：保留短缓存与条件请求", func(t *testing.T) {
		w := serve(plain, "GET", "/login", "Mozilla")
		if w.Code != 200 || w.Body.String() != withLoader(loginHTML) {
			t.Fatalf("%d %q", w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "public, max-age=300" || w.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
			w.Header().Get("Last-Modified") != modTime.Format(http.TimeFormat) || w.Header().Get("Content-Length") != strconv.Itoa(len(withLoader(loginHTML))) {
			t.Fatalf("缓存语义变了: %v", w.Header())
		}
		r := httptest.NewRequest("GET", "/login", nil)
		r.Header.Set("If-Modified-Since", modTime.Format(http.TimeFormat))
		cw := httptest.NewRecorder()
		h.ServeHTTP(cw, r)
		if cw.Code != http.StatusNotModified {
			t.Fatalf("条件请求: %d", cw.Code)
		}
		if w = serve(plain, "HEAD", "/login", "Mozilla"); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "public, max-age=300" {
			t.Fatalf("HEAD: %d %v", w.Code, w.Header())
		}
	})

	t.Run("SSG 页有运行时", func(t *testing.T) {
		w := serve(runtime, "GET", "/login", "Mozilla")
		if w.Code != 200 || strings.Count(w.Body.String(), theme.PluginLoaderTag) != 1 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Header())
		}
		if body := serve(preview, "GET", "/login", "Mozilla").Body.String(); strings.Contains(body, "loader.js") || !strings.Contains(body, "LOGIN") {
			t.Fatalf("预览: %s", body)
		}
	})

	t.Run("爬虫渲染分支不注入", func(t *testing.T) {
		for _, p := range []string{"/", "/product/12"} {
			body := serve(plain, "GET", p, "Googlebot/2.1").Body.String()
			if !strings.Contains(body, "BOT_RENDERED") || strings.Contains(body, "loader.js") {
				t.Fatalf("%s: %s", p, body)
			}
		}
	})

	t.Run("资产与后台不注入", func(t *testing.T) {
		if body := serve(plain, "GET", "/assets/app.js", "Mozilla").Body.String(); body != "app" {
			t.Fatalf("资产被改: %q", body)
		}
		admin := newHandler(fstest.MapFS{"index.html": {Data: []byte(indexHTML)}}, "/admin", nil)
		for _, p := range []string{"/admin/", "/admin/plugin"} {
			w := httptest.NewRecorder()
			admin.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
			if w.Body.String() != indexHTML {
				t.Fatalf("后台页面被注入: %s", w.Body.String())
			}
		}
		w := httptest.NewRecorder()
		NewAdminHandler().ServeHTTP(w, httptest.NewRequest("GET", "/admin/home", nil))
		if strings.Contains(w.Body.String(), "loader.js") {
			t.Fatal("嵌入后台被注入")
		}
	})

	t.Run("正式前台处理器开启注入", func(t *testing.T) {
		w := httptest.NewRecorder()
		NewStorefrontHandler(nil).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		raw, err := fs.ReadFile(storefrontFS, "index.html")
		if err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || strings.Count(w.Body.String(), theme.PluginLoaderTag) != 1 || strings.Replace(w.Body.String(), theme.PluginLoaderTag, "", 1) != string(raw) {
			t.Fatalf("嵌入首页: %d %s", w.Code, w.Body.String())
		}
	})
}

// 已装的第三方主题（没有设置结构，运行时为空）经 theme.ServePage 返回页面：带加载脚本；预览与爬虫渲染不带。
func TestPluginLoaderOnThirdPartyTheme(t *testing.T) {
	t.Chdir(t.TempDir())
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n, c := range map[string]string{"plain/theme.json": `{"name":"Plain","version":"1"}`, "plain/index.html": `<html><head><script src="./main.js"></script></head><body>PLAIN_THEME</body></html>`, "plain/main.js": "console.log(1)"} {
		f, _ := z.Create(n)
		f.Write([]byte(c))
	}
	z.Close()
	if _, err := theme.Install(b.Bytes()); err != nil {
		t.Fatal(err)
	}
	h := NewStorefrontHandler(fakeBot{}, func(context.Context) *theme.Theme { t, _ := theme.Resolve("plain"); return t })
	get := func(ctx context.Context, p, ua string) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", p, nil).WithContext(ctx)
		r.Header.Set("User-Agent", ua)
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, p := range []string{"/", "/product/1", "/login"} {
		if body := get(context.Background(), p, "Mozilla"); !strings.Contains(body, "PLAIN_THEME") || strings.Count(body, theme.PluginLoaderTag) != 1 {
			t.Fatalf("%s: %s", p, body)
		}
	}
	if body := get(theme.WithRuntime(context.Background(), &theme.Runtime{Key: "plain", Preview: true}), "/", "Mozilla"); !strings.Contains(body, "PLAIN_THEME") || strings.Contains(body, "loader.js") {
		t.Fatalf("预览: %s", body)
	}
	if body := get(context.Background(), "/", "Googlebot/2.1"); !strings.Contains(body, "BOT_RENDERED") || strings.Contains(body, "loader.js") {
		t.Fatalf("爬虫: %s", body)
	}
}
