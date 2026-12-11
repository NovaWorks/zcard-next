package checkoutguard

import (
	"context"
	"net/netip"
	"strings"

	khttp "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/grpc/peer"
)

func parseAddress(raw string) netip.Addr {
	raw = strings.TrimSpace(raw)
	if address, err := netip.ParseAddrPort(raw); err == nil {
		return address.Addr().WithZone("").Unmap()
	}
	address, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Addr{}
	}
	return address.WithZone("").Unmap()
}

// ClientIP resolves the transport peer first. Forwarded hops are only followed
// from configured trusted proxies, starting at the right of the appended chain.
func ClientIP(ctx context.Context, trusted []netip.Prefix, fallback string) string {
	if req, ok := khttp.RequestFromServerContext(ctx); ok {
		address := parseAddress(req.RemoteAddr)
		if !isTrusted(trusted, address) {
			return addressString(address)
		}
		for _, header := range reverseHeaders(req.Header.Values("X-Forwarded-For")) {
			if !isTrusted(trusted, address) {
				break
			}
			hop := parseAddress(header)
			if !hop.IsValid() {
				break
			}
			address = hop
		}
		return addressString(address)
	}
	if session, ok := peer.FromContext(ctx); ok && session.Addr != nil {
		return addressString(parseAddress(session.Addr.String()))
	}
	return addressString(parseAddress(fallback))
}

func reverseHeaders(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	parts := strings.Split(strings.Join(values, ","), ",")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return parts
}

func isTrusted(prefixes []netip.Prefix, address netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func addressString(address netip.Addr) string {
	if !address.IsValid() {
		return ""
	}
	return address.String()
}

// RiskIP uses a stable IPv4 address or IPv6 /64 regardless of source port.
func RiskIP(raw string) string {
	address := parseAddress(raw)
	if address.Is6() {
		address = netip.PrefixFrom(address, 64).Masked().Addr()
	}
	return addressString(address)
}
