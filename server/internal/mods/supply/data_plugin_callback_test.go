package supply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/supplyconnection"
	"github.com/NovaWorks/zcard-next/server/internal/mods/supply/adapter"
	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	pc "github.com/NovaWorks/zcard-next/server/internal/platform/plugincontract"
)

// callbackHostStub 记录 verifyCallback 收到的调用。
type callbackHostStub struct {
	mu    sync.Mutex
	calls []pc.Call
}

func (h *callbackHostStub) Invoke(_ context.Context, _ string, call pc.Call) (pc.Reply, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
	return pc.Reply{Output: json.RawMessage(`{"orderNo":"PO-1","status":"pending"}`)}, nil
}

func (h *callbackHostStub) DriverSpec(context.Context, string) (pc.DriverSpec, error) {
	return pc.DriverSpec{Credentials: []pc.CredentialField{{Key: "api_key", Required: true}}, Optional: []string{pc.OptionalCallback}}, nil
}

func (h *callbackHostStub) invocations() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

// 插件路径：请求头键转小写交给驱动；请求体超过 1 MiB 直接判验签失败，不调用驱动。
func TestPluginCallbackHeadersAndBodyLimit(t *testing.T) {
	ctx := context.Background()
	host := &callbackHostStub{}
	adapter.RegisterPluginHost(host)
	t.Cleanup(func() { adapter.RegisterPluginHost(nil) })
	repo, _ := newTestRepo(t)
	const driver, base = "plugin:cb-driver", "https://8.8.8.8"
	enc, err := repo.SealCredentials(driver, base, `{"api_key":"k"}`)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := repo.CreateConnection(ctx, &ent.SupplyConnection{
		Name: "plugin-cb", Driver: driver, BaseURL: base, Credentials: enc,
		Status: supplyconnection.StatusActive, RetryIntervals: "[30,60,300]", ExchangeRate: 1,
		PriceRoundingMode: supplyconnection.PriceRoundingModeNone, StockMode: supplyconnection.StockModeReal,
	})
	if err != nil {
		t.Fatal(err)
	}
	g := NewGateway(repo, nil, nil)

	auth := &supplyport.UpstreamCallbackAuth{Method: "POST", Path: "/cb", Headers: map[string]string{"X-Acme-Signature": "sig-1", "Content-Type": "application/json"}, Body: []byte(`{}`)}
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); err != nil {
		t.Fatal(err)
	}
	var in pc.SupplyCallbackInput
	if err := json.Unmarshal(host.calls[0].Input, &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Headers) != 2 || in.Headers["x-acme-signature"] != "sig-1" || in.Headers["content-type"] != "application/json" {
		t.Fatalf("headers=%v", in.Headers)
	}

	// 恰好 1 MiB 放行，多 1 字节拒绝且不调用驱动。
	auth.Body = bytes.Repeat([]byte("a"), 1<<20)
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); err != nil {
		t.Fatal(err)
	}
	calls := host.invocations()
	auth.Body = bytes.Repeat([]byte("a"), 1<<20+1)
	if _, err := g.VerifyUpstreamCallback(ctx, conn.ID, auth); !errors.Is(err, supplyport.ErrCallbackVerifyFailed) {
		t.Fatalf("超长请求体: %v", err)
	}
	if host.invocations() != calls {
		t.Fatal("超长请求体不应调用驱动")
	}
}
