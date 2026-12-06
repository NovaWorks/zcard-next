//go:build plugintest

package routetest_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/routetest"
)

// 测试构建里，接口脚本发往清单声明域名的请求被改写到本机模拟上游，路径与请求体原样保留。
func TestUpstreamRewrite(t *testing.T) {
	dir := t.TempDir()
	manifest := `{"schemaVersion":3,"id":"up-demo","version":"0.1.0","runtime":"goja-v1","entry":"main.js","hostApiVersion":"3",
"core":{"minInclusive":"1.2.89","maxExclusive":"3.0.0"},"requiredCapabilities":["http.route.v1"],"scopes":["net:outbound","net:host:api.example.com"],
"configSchemaVersion":1,"uiContributions":[],"entitlement":{"mode":"free"},"routes":[{"id":"relay","audience":"webhook"}]}`
	script := `var routes = { relay: function (req) {
  var r = host.http.request({ method: 'POST', url: 'https://api.example.com/bot/send?x=1', body: JSON.stringify(req.body) });
  return { body: { status: r.status, upstream: r.body } };
} };`
	for name, s := range map[string]string{"manifest.json": manifest, "main.js": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := routetest.New(t, filepath.Join(dir, "manifest.json"), filepath.Join(dir, "main.js"), routetest.Options{
		UpstreamHost: "api.example.com",
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_, _ = io.WriteString(w, r.URL.RequestURI()+" "+string(b))
		}),
	})
	if h.Upstream() == "" {
		t.Fatal("没有模拟上游地址")
	}
	reply, err := h.Call("relay", pluginruntime.RouteRequest{Caller: pluginruntime.Caller{Kind: pluginruntime.CallerWebhook}, Body: []byte(`{"text":"hi"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"status":200,"upstream":"/bot/send?x=1 {\"text\":\"hi\"}"}`; string(reply.Body) != want {
		t.Fatalf("回复 = %s", reply.Body)
	}
}
