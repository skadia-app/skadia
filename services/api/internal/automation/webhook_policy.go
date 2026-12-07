package automation

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// WebhookEndpointPolicy is the server-configured allowlist for webhook targets
// that would otherwise be rejected by the SSRF protection (private networks,
// plain-HTTP endpoints). It is built once from WEBHOOK_ALLOWED_ENDPOINTS and is
// immutable afterwards, so it is safe for concurrent use.
//
// Entry syntax (comma-separated, every entry needs an explicit port):
//
//	<hostname>:<port>      e.g. hub.lan:8123
//	<ipv4>:<port>          e.g. 192.168.1.50:8123   (treated as /32)
//	<ipv4-cidr>:<port>     e.g. 10.0.0.0/24:8080
//	[<ipv6>]:<port>        e.g. [fd12::5]:8123      (treated as /128)
//	[<ipv6-cidr>]:<port>   e.g. [fd12::/64]:8123
//
// Rejected: entries without a port, /0 prefixes, wildcards, IPv6 zone IDs,
// targets on the hard blocklist (loopback, link-local, cloud metadata
// endpoints, unspecified, multicast, broadcast, IPv6 forms embedding an IPv4
// address) and internal service hostnames.
// A nil or empty policy allows nothing.
type WebhookEndpointPolicy struct {
	hosts    map[hostPort]struct{}
	prefixes []prefixPort
}

type hostPort struct {
	host string
	port uint16
}

type prefixPort struct {
	prefix netip.Prefix
	port   uint16
}

// internalServiceHostnames are compose/service names of the Skadia stack.
// Webhooks must never target them, even when an admin lists them.
var internalServiceHostnames = map[string]struct{}{
	"postgres": {},
	"garage":   {},
	"nats":     {},
	"api":      {},
	"ml":       {},
	"brouter":  {},
	"martin":   {},
	"tiles":    {},
	"proxy":    {},
	"litellm":  {},
	"ollama":   {},
}

// hardBlockedPrefixes can never be reached by a webhook, regardless of the
// admin allowlist. 169.254.0.0/16 covers the IPv4 cloud metadata endpoints
// 169.254.169.254 and 169.254.170.2.
var hardBlockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),          // "this network", incl. unspecified
	netip.MustParsePrefix("127.0.0.0/8"),        // loopback
	netip.MustParsePrefix("169.254.0.0/16"),     // link-local incl. cloud metadata
	netip.MustParsePrefix("100.100.100.200/32"), // cloud metadata endpoint
	netip.MustParsePrefix("224.0.0.0/4"),        // multicast
	netip.MustParsePrefix("255.255.255.255/32"), // limited broadcast
	netip.MustParsePrefix("::/128"),             // unspecified
	netip.MustParsePrefix("::1/128"),            // loopback
	netip.MustParsePrefix("fe80::/10"),          // link-local
	netip.MustParsePrefix("fd00:ec2::254/128"),  // cloud metadata endpoint
	netip.MustParsePrefix("ff00::/8"),           // multicast
	// IPv6 forms that embed an IPv4 address. A translator or relay may
	// forward them to the embedded IPv4 target (e.g. 64:ff9b::7f00:1 to
	// 127.0.0.1), which would bypass the IPv4 blocklist above.
	netip.MustParsePrefix("::/96"),           // IPv4-compatible (deprecated)
	netip.MustParsePrefix("::ffff:0:0:0/96"), // SIIT IPv4-translated
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 well-known prefix
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("2002::/16"),       // 6to4
}

// canonicalWebhookHost lower-cases a hostname and strips one trailing dot.
func canonicalWebhookHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// isForbiddenWebhookHostname reports whether a canonical hostname must never
// be used as a webhook target: localhost names and internal service names.
func isForbiddenWebhookHostname(canonicalHost string) bool {
	if canonicalHost == "localhost" || strings.HasSuffix(canonicalHost, ".localhost") {
		return true
	}
	_, internal := internalServiceHostnames[canonicalHost]
	return internal
}

// isHardBlockedIP reports whether addr may never be dialed by a webhook, even
// when it is covered by the admin allowlist. Fail-closed: invalid addresses
// and addresses with an IPv6 zone are blocked.
func isHardBlockedIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return true
	}
	for _, p := range hardBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ParseWebhookEndpointPolicy parses the WEBHOOK_ALLOWED_ENDPOINTS value.
// An empty (or whitespace-only) value yields an empty policy and no error.
// Any malformed or forbidden entry makes the whole value invalid.
func ParseWebhookEndpointPolicy(raw string) (*WebhookEndpointPolicy, error) {
	policy := &WebhookEndpointPolicy{hosts: map[hostPort]struct{}{}}
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if err := policy.addEntry(entry); err != nil {
			return nil, fmt.Errorf("WEBHOOK_ALLOWED_ENDPOINTS entry %q: %w", entry, err)
		}
	}
	return policy, nil
}

func (p *WebhookEndpointPolicy) addEntry(entry string) error {
	if strings.Contains(entry, "*") {
		return errors.New("wildcards are not allowed")
	}
	if strings.Contains(entry, "%") {
		return errors.New("IPv6 zone IDs are not allowed")
	}

	var hostPart, portPart string
	bracketed := strings.HasPrefix(entry, "[")
	if bracketed {
		end := strings.Index(entry, "]")
		if end < 0 {
			return errors.New("missing closing bracket")
		}
		hostPart = entry[1:end]
		rest := entry[end+1:]
		if !strings.HasPrefix(rest, ":") {
			return errors.New("explicit port required (use [ipv6]:port)")
		}
		portPart = rest[1:]
	} else {
		idx := strings.LastIndex(entry, ":")
		if idx < 0 {
			return errors.New("explicit port required (use host:port)")
		}
		hostPart, portPart = entry[:idx], entry[idx+1:]
		if strings.Contains(hostPart, ":") {
			return errors.New("IPv6 addresses must be enclosed in brackets: [ipv6]:port")
		}
	}

	port, err := parseWebhookPort(portPart)
	if err != nil {
		return err
	}
	if hostPart == "" {
		return errors.New("empty host")
	}

	// CIDR entry.
	if strings.Contains(hostPart, "/") {
		prefix, err := netip.ParsePrefix(hostPart)
		if err != nil {
			return fmt.Errorf("invalid CIDR: %w", err)
		}
		if bracketed != prefix.Addr().Is6() {
			return errors.New("IPv6 CIDRs must be bracketed and IPv4 CIDRs must not")
		}
		prefix = canonicalPrefix(prefix)
		if prefix.Bits() == 0 {
			return errors.New("/0 prefixes are not allowed")
		}
		for _, hb := range hardBlockedPrefixes {
			if prefix.Overlaps(hb) {
				return fmt.Errorf("CIDR overlaps hard-blocked range %s", hb)
			}
		}
		p.prefixes = append(p.prefixes, prefixPort{prefix: prefix, port: port})
		return nil
	}

	// Single IP entry.
	if addr, err := netip.ParseAddr(hostPart); err == nil {
		if bracketed != addr.Is6() {
			return errors.New("IPv6 addresses must be bracketed and IPv4 addresses must not")
		}
		if isHardBlockedIP(addr) {
			return fmt.Errorf("address %s is hard-blocked", addr)
		}
		addr = addr.Unmap()
		p.prefixes = append(p.prefixes, prefixPort{prefix: netip.PrefixFrom(addr, addr.BitLen()), port: port})
		return nil
	}
	if bracketed {
		return errors.New("invalid IPv6 address")
	}

	// Hostname entry.
	host := canonicalWebhookHost(hostPart)
	if err := validateWebhookHostname(host); err != nil {
		return err
	}
	if isForbiddenWebhookHostname(host) {
		return fmt.Errorf("hostname %q is hard-blocked", host)
	}
	p.hosts[hostPort{host: host, port: port}] = struct{}{}
	return nil
}

// canonicalPrefix masks the prefix and maps IPv4-mapped IPv6 prefixes to
// their IPv4 form so that matching against unmapped addresses works.
func canonicalPrefix(prefix netip.Prefix) netip.Prefix {
	prefix = prefix.Masked()
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked()
	}
	return prefix
}

func parseWebhookPort(s string) (uint16, error) {
	if s == "" {
		return 0, errors.New("explicit port required")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("invalid port %q", s)
		}
	}
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return uint16(n), nil
}

// validateWebhookHostname checks a canonical hostname for DNS-safe syntax.
func validateWebhookHostname(host string) error {
	if host == "" || len(host) > 253 {
		return errors.New("invalid hostname length")
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("invalid hostname %q", host)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("invalid hostname %q", host)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return fmt.Errorf("invalid hostname %q", host)
			}
		}
	}
	// A numeric last label is never a valid hostname; it is most likely a
	// malformed IP address.
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" {
		return fmt.Errorf("invalid hostname or IP address %q", host)
	}
	return nil
}

// Empty reports whether the policy allows nothing.
func (p *WebhookEndpointPolicy) Empty() bool {
	return p == nil || (len(p.hosts) == 0 && len(p.prefixes) == 0)
}

// Allows reports whether the target is covered by the allowlist, either via
// a <hostname>:<port> entry matching canonicalHost (which must already be
// canonicalized with the same rules as the parser) or via a CIDR/IP entry
// containing addr. The port must always match. Allows does not apply the
// hard blocklist; callers must check isHardBlockedIP separately.
func (p *WebhookEndpointPolicy) Allows(canonicalHost string, port uint16, addr netip.Addr) bool {
	if p.Empty() {
		return false
	}
	if canonicalHost != "" {
		if _, ok := p.hosts[hostPort{host: canonicalHost, port: port}]; ok {
			return true
		}
	}
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	for _, pp := range p.prefixes {
		if pp.port == port && pp.prefix.Contains(addr) {
			return true
		}
	}
	return false
}
