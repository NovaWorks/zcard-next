package theme

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 插件加载脚本：只插一个标签，位置在 </head> 前；没有 </head> 时在 </body> 前；都没有时追加在末尾；预览时不插。
func TestInjectPluginLoader(t *testing.T) {
	if PluginLoaderTag != `<script src="/plugin-ui/loader.js" defer></script>` {
		t.Fatalf("标签变了: %s", PluginLoaderTag)
	}
	ctx := context.Background()
	for in, want := range map[string]string{
		`<html><head><title>x</title></head><body>b</body></html>`: `<html><head><title>x</title>` + PluginLoaderTag + `</head><body>b</body></html>`,
		// 大小写与脚本里的 "</head>" 字面量：按 HTML 词法找真正的结束标签
		`<HTML><HEAD><script>var s="</head>";</script></HEAD><BODY></BODY></HTML>`: `<HTML><HEAD><script>var s="</head>";</script>` + PluginLoaderTag + `</HEAD><BODY></BODY></HTML>`,
		`<html><body>b</body></html>`: `<html><body>b` + PluginLoaderTag + `</body></html>`,
		`<p>fragment`:                 `<p>fragment` + PluginLoaderTag,
	} {
		if got := string(InjectPluginLoader([]byte(in), ctx)); got != want {
			t.Fatalf("输入 %q\n得到 %q\n应为 %q", in, got, want)
		}
	}
	page := []byte(`<html><head></head><body></body></html>`)
	once := InjectPluginLoader(page, ctx)
	if string(InjectPluginLoader(once, ctx)) != string(once) || strings.Count(string(once), "loader.js") != 1 {
		t.Fatal("重复注入")
	}
	if got := InjectPluginLoader(page, WithRuntime(ctx, &Runtime{Preview: true})); string(got) != string(page) {
		t.Fatalf("预览页注入了加载脚本: %s", got)
	}
	if got := InjectPluginLoader(page, WithRuntime(ctx, &Runtime{Key: "classic"})); !strings.Contains(string(got), PluginLoaderTag) {
		t.Fatal("普通运行时未注入")
	}
}

// 第三方主题页面（含没有设置结构、运行时为空的主题）都带加载脚本；预览不带。
func TestServePageInjectsPluginLoader(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<html><head><script src="./main.js"></script></head><body>T</body></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	th := &Theme{Meta: Meta{Key: "plain"}, Revision: "r1", Dir: dir}
	serve := func(ctx context.Context) string {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
		if !ServePage(w, r, th) {
			t.Fatal("ServePage 失败")
		}
		return w.Body.String()
	}
	body := serve(context.Background())
	if strings.Count(body, PluginLoaderTag) != 1 || !strings.Contains(body, `<base href="`) {
		t.Fatalf("无设置结构的第三方主题缺少加载脚本: %s", body)
	}
	if body = serve(WithRuntime(context.Background(), &Runtime{Key: "plain"})); strings.Count(body, PluginLoaderTag) != 1 {
		t.Fatalf("有运行时的第三方主题缺少加载脚本: %s", body)
	}
	if body = serve(WithRuntime(context.Background(), &Runtime{Key: "plain", Preview: true})); strings.Contains(body, "loader.js") {
		t.Fatalf("主题预览注入了加载脚本: %s", body)
	}
}
