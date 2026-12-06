package procurement

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	supplyport "github.com/NovaWorks/zcard-next/server/internal/mods/supply/port"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

// recordingCallbackGW 记录回调验签收到的入参，验签一律失败（处理函数随即返回 401）。
type recordingCallbackGW struct {
	fakeGW
	auth *supplyport.UpstreamCallbackAuth
}

func (g *recordingCallbackGW) VerifyUpstreamCallback(_ context.Context, _ uint64, auth *supplyport.UpstreamCallbackAuth) (*supplyport.UpstreamCallbackResult, error) {
	g.auth = auth
	return nil, supplyport.ErrCallbackVerifyFailed
}

// 回调处理函数转发全部请求头（规范头名 → 第一个值），内置驱动的固定头名照旧可取。
func TestUpstreamCallbackForwardsAllHeaders(t *testing.T) {
	srv := khttp.NewServer()
	gw := &recordingCallbackGW{}
	RegisterUpstreamCallback(srv, &ProcureService{}, gw)
	req := httptest.NewRequest(http.MethodPost, UpstreamCallbackPath+"?connection_id=7", strings.NewReader(`{"a":1}`))
	req.Header.Set("X-Acme-Signature", "sig-1")
	req.Header.Add("X-Acme-Signature", "sig-2")
	req.Header.Set("x-supply-key", "key-1")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || gw.auth == nil {
		t.Fatalf("code=%d auth=%v", rec.Code, gw.auth)
	}
	h := gw.auth.Headers
	if h["X-Acme-Signature"] != "sig-1" || h["X-Supply-Key"] != "key-1" || h["Dujiao-Next-Signature"] != "" {
		t.Fatalf("headers=%v", h)
	}
	if string(gw.auth.Body) != `{"a":1}` || gw.auth.RawQuery != "connection_id=7" {
		t.Fatalf("auth=%+v", gw.auth)
	}
}

// I4：回调请求体超过 4 MiB 时不读完、不验签，按验签失败返回；恰好 4 MiB 照常交给验签。
func TestUpstreamCallbackBodyLimit(t *testing.T) {
	srv := khttp.NewServer()
	gw := &recordingCallbackGW{}
	RegisterUpstreamCallback(srv, &ProcureService{}, gw)
	post := func(n int) int {
		req := httptest.NewRequest(http.MethodPost, UpstreamCallbackPath+"?connection_id=7", strings.NewReader(strings.Repeat("a", n)))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(4<<20 + 1); code != http.StatusUnauthorized || gw.auth != nil {
		t.Fatalf("超限请求体进入了验签: code=%d", code)
	}
	if code := post(4 << 20); code != http.StatusUnauthorized || gw.auth == nil || len(gw.auth.Body) != 4<<20 {
		t.Fatalf("恰好 4 MiB 应交给验签: code=%d", code)
	}
}
