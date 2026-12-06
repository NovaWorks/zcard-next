//go:build !plugintest

package routetest

import (
	"net/http"
	"testing"
)

// startUpstream 在正式构建里没有出站改写，接口脚本到不了本机，给了模拟上游的测试一律跳过。
func startUpstream(t testing.TB, _ string, _ http.Handler) string {
	t.Skip("模拟上游需要 go test -tags plugintest（出站改写只在测试构建里存在）")
	return ""
}
