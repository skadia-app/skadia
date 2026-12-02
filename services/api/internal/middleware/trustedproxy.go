package middleware

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

type trustedProxyCtxKey struct{}

// IsFromTrustedProxy reports whether the direct TCP peer of the request matched
// a configured TRUSTED_PROXY_CIDRS entry. Downstream handlers must check this
// before trusting X-Forwarded-Proto or X-Forwarded-Host headers.
func IsFromTrustedProxy(ctx context.Context) bool {
	v, _ := ctx.Value(trustedProxyCtxKey{}).(bool)
	return v
}

// WithTrustedProxyContext marks ctx with trusted-proxy peer provenance (primarily for tests).
func WithTrustedProxyContext(ctx context.Context, trusted bool) context.Context {
	return context.WithValue(ctx, trustedProxyCtxKey{}, trusted)
}

// TrustedProxyRealIP returns middleware that sets r.RemoteAddr to the client's real IP
// when the direct connection comes from a trusted proxy, and records peer trust in the
// request context (retrievable via IsFromTrustedProxy).
//
// trustedCIDRs is a comma-separated list of CIDRs or bare IPs (e.g. "127.0.0.1,10.89.0.2/32").
// Invalid entries and /0 wildcards (0.0.0.0/0, ::/0) are rejected with a warning.
//
// X-Forwarded-For headers are scanned right-to-left without allocating a slice over the
// entire header so an unauthenticated client cannot trigger memory amplification or spoof
// the leftmost entry to bypass rate limits or poison audit/session IPs.
func TrustedProxyRealIP(trustedCIDRs string) func(http.Handler) http.Handler {
	prefixes := parseTrustedProxyPrefixes(trustedCIDRs)

	isTrusted := func(addr netip.Addr) bool {
		for _, p := range prefixes {
			if p.Contains(addr) {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(prefixes) > 0 {
				if peerAddr, ok := parseHopAddr(r.RemoteAddr); ok && isTrusted(peerAddr) {
					r = r.WithContext(context.WithValue(r.Context(), trustedProxyCtxKey{}, true))
					if resolved, found := resolveClientIPFromXFF(r.Header.Values("X-Forwarded-For"), isTrusted); found {
						r.RemoteAddr = net.JoinHostPort(resolved.String(), "0")
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func parseTrustedProxyPrefixes(trustedCIDRs string) []netip.Prefix {
	var prefixes []netip.Prefix
	for entry := range strings.SplitSeq(trustedCIDRs, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if p, err := netip.ParsePrefix(entry); err == nil {
			if p.Addr().Zone() != "" {
				slog.Warn("trusted proxy: ignoring CIDR entry with IPv6 zone", "entry", entry)
				continue
			}
			p = normalizePrefix(p)
			if p.Bits() == 0 {
				slog.Warn("trusted proxy: ignoring overly broad /0 wildcard CIDR", "entry", entry)
				continue
			}
			prefixes = append(prefixes, p)
			continue
		}
		if addr, err := netip.ParseAddr(entry); err == nil {
			if addr.Zone() != "" {
				slog.Warn("trusted proxy: ignoring IP entry with IPv6 zone", "entry", entry)
				continue
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		slog.Warn("trusted proxy: ignoring invalid CIDR/IP entry", "entry", entry)
	}
	return prefixes
}

func normalizePrefix(p netip.Prefix) netip.Prefix {
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked()
	}
	return p.Masked()
}

// resolveClientIPFromXFF scans all X-Forwarded-For header values from right to left
// without splitting the full header into a slice. It returns the rightmost IP that is
// not a trusted proxy.
//
// Empty tokens (e.g. a trailing comma or empty trailing header) are skipped so a
// misformatted delimiter cannot force fallback to the proxy IP and collapse shared
// rate-limit buckets. Any non-empty malformed hop immediately halts traversal so
// untrusted attacker-controlled tokens to its left are never trusted.
func resolveClientIPFromXFF(headers []string, isTrusted func(netip.Addr) bool) (netip.Addr, bool) {
	var lastValidTrusted netip.Addr
	var hasValidTrusted bool

	for h := len(headers) - 1; h >= 0; h-- {
		rem := headers[h]
		for {
			var token string
			if idx := strings.LastIndexByte(rem, ','); idx >= 0 {
				token = strings.TrimSpace(rem[idx+1:])
				rem = rem[:idx]
			} else {
				token = strings.TrimSpace(rem)
				rem = ""
			}

			if token != "" {
				addr, ok := parseHopAddr(token)
				if !ok {
					return lastValidTrusted, hasValidTrusted
				}
				if !isTrusted(addr) {
					return addr, true
				}
				lastValidTrusted = addr
				hasValidTrusted = true
			}

			if rem == "" {
				break
			}
		}
	}

	return lastValidTrusted, hasValidTrusted
}

// parseHopAddr parses a bare IP, ip:port, [ipv6]:port, or [ipv6] token into a
// normalized, zone-free, IPv4-unmapped netip.Addr.
func parseHopAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.WithZone("").Unmap(), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().WithZone("").Unmap(), true
	}
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		if addr, err := netip.ParseAddr(s[1 : len(s)-1]); err == nil {
			return addr.WithZone("").Unmap(), true
		}
	}
	return netip.Addr{}, false
}

// ClientIP extracts the normalized IP address from r.RemoteAddr (after TrustedProxyRealIP has run).
// Strips ports, IPv6 brackets, IPv6 zone IDs, and unmaps IPv4-mapped IPv6 addresses.
func ClientIP(r *http.Request) string {
	if addr, ok := parseHopAddr(r.RemoteAddr); ok {
		return addr.String()
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
