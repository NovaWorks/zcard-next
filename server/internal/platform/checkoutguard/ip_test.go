package checkoutguard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	khttp "github.com/go-kratos/kratos/v3/transport/http"
)

func TestClientIPTrustChain(t *testing.T) {
	proxies, err := parseProxies("10.0.0.0/24\n2001:db8:cafe::/64")
	if err != nil {
		t.Fatal(err)
	}
	srv := khttp.NewServer()
	srv.Route("/").GET("/ip", func(ctx khttp.Context) error {
		return ctx.Result(http.StatusOK, ClientIP(ctx, proxies, ""))
	})
	for _, tc := range []struct {
		addr, forwarded, want string
	}{
		{"192.0.2.9:45500", "203.0.113.7", "192.0.2.9"},
		{"10.0.0.3:45500", "192.0.2.8, 203.0.113.7, 10.0.0.2", "203.0.113.7"},
		{"[2001:db8:cafe::1]:45500", "2001:db8:aaaa::1234", "2001:db8:aaaa::1234"},
		{"10.0.0.3:45500", "203.0.113.7, malformed", "10.0.0.3"},
	} {
		req := httptest.NewRequest("GET", "/ip", nil)
		req.RemoteAddr = tc.addr
		req.Header.Set("X-Forwarded-For", tc.forwarded)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Body.String() != `"`+tc.want+`"` {
			t.Errorf("peer %s: expected %s, got %d %q", tc.addr, tc.want, rec.Code, rec.Body.String())
		}
	}
	if first, second := RiskIP("[2001:db8:aaaa:1::10]:4000"), RiskIP("2001:db8:aaaa:1::40"); first != "2001:db8:aaaa:1::" || second != first {
		t.Fatalf("IPv6 grouping: %q vs %q", first, second)
	}
}
