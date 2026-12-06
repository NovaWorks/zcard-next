//go:build plugintest

package routetest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
)

// startUpstream 起本机模拟上游，并用出站改写把发往 host 的请求改发过去（只在测试构建里存在）。
func startUpstream(t testing.TB, host string, h http.Handler) string {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv(pluginruntime.OutboundRewriteEnv, host+"="+srv.URL)
	return srv.URL
}
