package theme

import (
	"bytes"
	"context"

	"golang.org/x/net/html"
)

// PluginLoaderTag 是插件界面加载脚本的标签（P9）。地址固定、内容与已装插件无关，
// 插件清单由脚本运行时经 /api/v1/plugins/ui 拉取，所以页面本身的缓存语义不受影响。
const PluginLoaderTag = `<script src="/plugin-ui/loader.js" defer></script>`

// InjectPluginLoader 在前台主题页面里插入插件加载脚本：放在 </head> 前；没有 </head> 时放在 </body> 前；
// 都没有时追加在末尾。主题预览时不插（预览不应出现插件界面），已有该标签时不重复插。
// 爬虫渲染分支与后台页面不调用本函数。
func InjectPluginLoader(b []byte, ctx context.Context) []byte {
	if r := RuntimeFromContext(ctx); r != nil && r.Preview {
		return b
	}
	if bytes.Contains(b, []byte(PluginLoaderTag)) {
		return b
	}
	pos := closingTagOffset(b)
	out := make([]byte, 0, len(b)+len(PluginLoaderTag))
	out = append(out, b[:pos]...)
	out = append(out, PluginLoaderTag...)
	return append(out, b[pos:]...)
}

// closingTagOffset 按 HTML 词法（脚本里的 "</head>" 字面量不算）找第一个 </head> 的起点；
// 没有则找第一个 </body>；都没有返回 len(b)。
func closingTagOffset(b []byte) int {
	z := html.NewTokenizer(bytes.NewReader(b))
	offset, body := 0, -1
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		raw := len(z.Raw())
		if tt == html.EndTagToken {
			name, _ := z.TagName()
			switch string(name) {
			case "head":
				return offset
			case "body":
				if body < 0 {
					body = offset
				}
			}
		}
		offset += raw
	}
	if body >= 0 {
		return body
	}
	return len(b)
}
