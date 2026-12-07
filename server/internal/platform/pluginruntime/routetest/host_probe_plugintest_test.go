//go:build plugintest

package routetest_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime"
	"github.com/NovaWorks/zcard-next/server/internal/platform/pluginruntime/routetest"
)

type probeUpstreamCall struct{ Path, Key, Body string }

// 出站改写（plugintest）：onConfigure 与接口里的 host.http 都被改写到本机模拟上游；上游拒绝时的原因、
// 接口回复体与响应头里的敏感设置值都被遮蔽。
func TestHostProbeOutbound(t *testing.T) {
	const good = "good-key-0123456789"
	var mu sync.Mutex
	var calls []probeUpstreamCall
	h := routetest.New(t, probeManifest, probeScript, routetest.Options{
		SiteURL:      "https://shop.test",
		UpstreamHost: "api.example.com",
		Upstream: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			calls = append(calls, probeUpstreamCall{r.URL.Path, r.Header.Get("X-Api-Key"), string(b)})
			mu.Unlock()
			if r.URL.Path == "/verify" && r.Header.Get("X-Api-Key") != good {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "echo:"+string(b))
		}),
	})

	var reject *pluginruntime.RejectError
	err := h.Configure(map[string]any{"apiKey": "wrong-key-0123456789", "verify": true})
	if !errors.As(err, &reject) || strings.Contains(reject.Message, "wrong-key-0123456789") || reject.Message != "上游拒绝了密钥 ***：401" {
		t.Fatalf("上游拒绝时的原因（应遮蔽密钥）: %v", err)
	}
	if n, _ := h.Store().Count(t.Context(), "host-probe", 0, "meta"); n != 0 {
		t.Fatal("被拒绝时不应写签名")
	}
	if err = h.Configure(map[string]any{"apiKey": good, "verify": true}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	last := calls[len(calls)-1]
	mu.Unlock()
	if last.Path != "/verify" || last.Key != good || last.Body != `{"webhook":"https://shop.test/api/v1/plugins/host-probe/routes/hook"}` {
		t.Fatalf("onConfigure 的出站请求 = %+v", last)
	}

	reply, err := h.Call("relay", pluginruntime.RouteRequest{Caller: visitor(), Body: json.RawMessage(`{"n":1}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(reply.Body) != `{"status":200,"upstream":"echo:{\"n\":1}","echoedKey":"***"}` || reply.Headers["x-plugin-key"] != "***" {
		t.Fatalf("relay 回复（密钥应被遮蔽）= %s %v", reply.Body, reply.Headers)
	}
	mu.Lock()
	last = calls[len(calls)-1]
	mu.Unlock()
	if last.Path != "/relay" || last.Key != good {
		t.Fatalf("接口的出站请求 = %+v", last)
	}
}
