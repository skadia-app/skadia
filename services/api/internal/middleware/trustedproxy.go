package middleware

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
)

// TrustedProxyRealIP returns middleware that sets r.RemoteAddr to the client's real IP
// when the direct connection comes from a trusted proxy.
// trustedCIDRs is a comma-separated list of CIDRs or bare IPs (e.g. "10.89.0.0/16,127.0.0.1").
//
// X-Forwarded-For headers are walked from right to left so a client cannot spoof the
// leftmost entry to bypass rate limits or poison audit/session IPs.
func TrustedProxyRealIP(trustedCIDRs string) func(http.Handler) http.Handler {
	var networks []*net.IPNet
	for entry := range strings.SplitSeq(trustedCIDRs, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			networks = append(networks, network)
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				networks = append(networks, &net.IPNet{IP: ip4, Mask: net.CIDRMask(32, 32)})
			} else {
				networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)})
			}
			continue
		}
		slog.Warn("trusted proxy: ignoring invalid CIDR/IP entry", "entry", entry)
	}

	isTrusted := func(ip net.IP) bool {
		for _, network := range networks {
			if network.Contains(ip) {
				return true
			}
		}
		return false
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(networks) > 0 {
				ip := net.ParseIP(ClientIP(r))
				if ip != nil && isTrusted(ip) {
					if resolved := resolveClientIPFromXFF(r.Header.Values("X-Forwarded-For"), isTrusted); resolved != nil {
						r.RemoteAddr = net.JoinHostPort(resolved.String(), "0")
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// resolveClientIPFromXFF traverses all X-Forwarded-For header values from right to left
// and returns the rightmost IP that is not a trusted proxy. Traversal stops immediately
// on any malformed hop so untrusted entries to its left are never trusted.
func resolveClientIPFromXFF(headers []string, isTrusted func(net.IP) bool) net.IP {
	if len(headers) == 0 {
		return nil
	}

	var hops []string
	for _, hdr := range headers {
		for part := range strings.SplitSeq(hdr, ",") {
			hops = append(hops, strings.TrimSpace(part))
		}
	}

	var lastValidTrusted net.IP
	for i := len(hops) - 1; i >= 0; i-- {
		parsed := net.ParseIP(hops[i])
		if parsed == nil {
			return lastValidTrusted
		}
		if !isTrusted(parsed) {
			return parsed
		}
		lastValidTrusted = parsed
	}
	return lastValidTrusted
}

// ClientIP extracts the IP address from r.RemoteAddr (after TrustedProxyRealIP has run).
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
