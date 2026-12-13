package server

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/NovaWorks/zcard-next/server/internal/platform/checkoutguard"
	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/grpc/peer"
)

func TestCheckoutPeerFilter(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	srv := khttp.NewServer(khttp.Filter(checkoutPeerFilter))
	srv.Route("/").GET("/ip", func(ctx khttp.Context) error {
		return ctx.Result(http.StatusOK, checkoutguard.ClientIP(ctx, trusted, "192.0.2.1"))
	})
	for _, tc := range []struct{ remote, want string }{
		{"10.0.0.3:45500", "203.0.113.7"},
		{"192.0.2.9:45500", "192.0.2.9"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = tc.remote
		req.Header.Add("X-Forwarded-For", "192.0.2.8, 203.0.113.7")
		req.Header.Add("X-Forwarded-For", "10.0.0.2")
		ctx := peer.NewContext(req.Context(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("192.0.2.2")}})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusOK || rec.Body.String() != `"`+tc.want+`"` {
			t.Errorf("peer %s: expected %s, got %d %q", tc.remote, tc.want, rec.Code, rec.Body.String())
		}
	}
}
