package checkoutguard

import (
	"context"
	"testing"
)

func TestClientIPTrustChain(t *testing.T) {
	proxies, err := parseProxies("10.0.0.0/24\n2001:db8:cafe::/64")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		addr, forwarded, want string
	}{
		{"192.0.2.9:45500", "203.0.113.7", "192.0.2.9"},
		{"10.0.0.3:45500", "192.0.2.8, 203.0.113.7, 10.0.0.2", "203.0.113.7"},
		{"[2001:db8:cafe::1]:45500", "2001:db8:aaaa::1234", "2001:db8:aaaa::1234"},
		{"10.0.0.3:45500", "203.0.113.7, malformed", "10.0.0.3"},
	} {
		ctx := WithHTTPPeer(context.Background(), tc.addr, []string{tc.forwarded})
		if got := ClientIP(ctx, proxies, ""); got != tc.want {
			t.Errorf("peer %s: expected %s, got %q", tc.addr, tc.want, got)
		}
	}
	if first, second := RiskIP("[2001:db8:aaaa:1::10]:4000"), RiskIP("2001:db8:aaaa:1::40"); first != "2001:db8:aaaa:1::" || second != first {
		t.Fatalf("IPv6 grouping: %q vs %q", first, second)
	}
}
