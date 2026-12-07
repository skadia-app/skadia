package model

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// ErrLLMEndpointBlocked is returned whenever an LLM endpoint violates SSRF or
// allowlist policy (permanent, non-retryable).
var ErrLLMEndpointBlocked = errors.New("LLM endpoint blocked by SSRF policy")

// LLMEndpointPolicy enforces SSRF rules for LLM provider endpoints across both
// admin configuration validation and dial-time HTTP transport enforcement.
// A nil policy applies the built-in strict defaults with no extra allowlist.
type LLMEndpointPolicy struct {
	hosts      map[string]llmHostRule
	cidrs      []llmCIDRRule
	ownIPs     map[netip.Addr]struct{}                         // nil queries current local interfaces
	lookupHost func(context.Context, string) ([]string, error) // nil uses net.DefaultResolver.LookupHost
}

// WithLookupHost returns a shallow copy of the policy using the supplied DNS
// lookup function (primarily for deterministic offline tests).
func (p *LLMEndpointPolicy) WithLookupHost(fn func(context.Context, string) ([]string, error)) *LLMEndpointPolicy {
	if p == nil {
		return &LLMEndpointPolicy{lookupHost: fn}
	}
	cp := *p
	cp.lookupHost = fn
	return &cp
}

func (p *LLMEndpointPolicy) lookup(ctx context.Context, host string) ([]string, error) {
	if p != nil && p.lookupHost != nil {
		return p.lookupHost(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

type llmHostRule struct {
	pinnedCIDR *netip.Prefix
}

type llmCIDRRule struct {
	prefix netip.Prefix
	port   uint16
}

var (
	builtinLocalLLMEndpoints = map[string]struct{}{
		"ollama:11434":                   {},
		"host.containers.internal:11434": {},
		"host.containers.internal:8000":  {},
		"host.containers.internal:8080":  {},
	}

	// skadiaInternalServices lists all non-LLM compose service names that must
	// never be targeted by LLM endpoints, even when LLM_ALLOWED_ENDPOINTS is set.
	skadiaInternalServices = map[string]struct{}{
		"postgres":             {},
		"garage":               {},
		"nats":                 {},
		"nats-box":             {},
		"api":                  {},
		"brouter-profile-init": {},
		"martin":               {},
		"brouter":              {},
		"ml":                   {},
		"proxy":                {},
		"traefik-acme":         {},
		"tiles":                {},
		"litellm":              {},
	}

	loopbackHostnames = map[string]struct{}{
		"localhost":             {},
		"localhost.localdomain": {},
		"ip6-localhost":         {},
		"ip6-loopback":          {},
	}

	hardBlockedPrefixes = mustParsePrefixes(
		"0.0.0.0/8",
		"::/128",
		"100.100.100.200/32",
		"169.254.169.254/32",
		"169.254.170.2/32",
		"fd00:ec2::254/128",
		"224.0.0.0/4",
		"ff00::/8",
		"255.255.255.255/32",
		"240.0.0.0/4",
	)

	allowlistForbiddenPrefixes = mustParsePrefixes(
		"0.0.0.0/8",
		"::/128",
		"127.0.0.0/8",
		"::1/128",
		"169.254.0.0/16",
		"fe80::/10",
		"fd00:ec2::254/128",
		"224.0.0.0/4",
		"ff00::/8",
		"255.255.255.255/32",
		"240.0.0.0/4",
	)

	exactForbiddenAllowlistIPs = []netip.Addr{
		netip.MustParseAddr("100.100.100.200"),
	}

	restrictedByDefaultPrefixes = mustParsePrefixes(
		"0.0.0.0/8",
		"::/128",
		"127.0.0.0/8",
		"::1/128",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"100.64.0.0/10",
		"169.254.0.0/16",
		"fe80::/10",
		"fc00::/7",
		"fec0::/10",
		"192.0.0.0/24",
		"198.18.0.0/15",
		"224.0.0.0/4",
		"ff00::/8",
		"240.0.0.0/4",
		"255.255.255.255/32",
		"64:ff9b::/96",
		"64:ff9b:1::/48",
		"2002::/16",
		"2001::/32",
		"::/96",
		"::ffff:0:0:0/96",
	)

	prefixLoopbackV4  = netip.MustParsePrefix("127.0.0.0/8")
	prefixLoopbackV6  = netip.MustParsePrefix("::1/128")
	prefixLinkLocalV4 = netip.MustParsePrefix("169.254.0.0/16")
	prefixLinkLocalV6 = netip.MustParsePrefix("fe80::/10")
	prefixNAT64Well   = netip.MustParsePrefix("64:ff9b::/96")
	prefixNAT64Local  = netip.MustParsePrefix("64:ff9b:1::/48")
	prefix6to4        = netip.MustParsePrefix("2002::/16")
	prefixTeredo      = netip.MustParsePrefix("2001::/32")
	prefixIPv4Compat  = netip.MustParsePrefix("::/96")
	prefixSIIT        = netip.MustParsePrefix("::ffff:0:0:0/96")
)

func mustParsePrefixes(raw ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func currentLocalInterfaceIPs() map[netip.Addr]struct{} {
	ips := make(map[netip.Addr]struct{})
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, raw := range addrs {
		var ip net.IP
		switch v := raw.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil {
			continue
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			addr = addr.Unmap()
			if !addr.IsLoopback() && !addr.IsUnspecified() {
				ips[addr] = struct{}{}
			}
		}
	}
	return ips
}

// ParseLLMEndpointAllowlist parses the comma-separated LLM_ALLOWED_ENDPOINTS
// configuration value. Supported entry formats (explicit port always required):
//   - host:port                   (e.g. host.containers.internal:8181, gpu-box.lan:8000)
//   - host=cidr:port              (e.g. gpu-box.lan=192.168.1.0/24:8000)
//   - ip:port or [ipv6]:port      (e.g. 192.168.1.50:11434, [fd00::10]:8000)
//   - cidr:port or [ipv6/n]:port  (e.g. 192.168.1.0/24:11434, [fd00::/64]:8000)
func ParseLLMEndpointAllowlist(raw string) (*LLMEndpointPolicy, error) {
	policy := &LLMEndpointPolicy{
		hosts: make(map[string]llmHostRule),
	}
	if strings.TrimSpace(raw) == "" {
		return policy, nil
	}
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		target, portStr, err := splitAllowlistTargetPort(entry)
		if err != nil {
			return nil, fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q must include an explicit host/ip/cidr and port: %w", entry, err)
		}
		portNum, err := parseStrictPort(portStr)
		if err != nil {
			return nil, fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q: %w", entry, err)
		}
		if err := policy.addEntry(entry, target, portNum); err != nil {
			return nil, err
		}
	}
	return policy, nil
}

// splitAllowlistTargetPort handles host:port, [ipv6]:port, [ipv6/n]:port,
// host=cidr:port, and host=[ipv6/n]:port cleanly.
func splitAllowlistTargetPort(entry string) (string, string, error) {
	if hostPart, rest, hasEq := strings.Cut(entry, "="); hasEq {
		cidrPart, portStr, err := net.SplitHostPort(rest)
		if err != nil {
			return "", "", err
		}
		return hostPart + "=" + cidrPart, portStr, nil
	}
	return net.SplitHostPort(entry)
}

func (p *LLMEndpointPolicy) addEntry(rawEntry, target string, port uint16) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q has empty host", rawEntry)
	}

	// Optional CIDR-pinned hostname: host=cidr (or host=[ipv6/n])
	if hostPart, cidrPart, ok := strings.Cut(target, "="); ok {
		host := NormalizeLLMHostname(hostPart)
		if err := validateAllowlistHostname(rawEntry, host); err != nil {
			return err
		}
		cidrPart = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(cidrPart), "]"), "[")
		prefix, err := parseValidatedAllowlistPrefix(rawEntry, cidrPart)
		if err != nil {
			return err
		}
		p.hosts[endpointKey(host, port)] = llmHostRule{pinnedCIDR: &prefix}
		return nil
	}

	// CIDR entry
	if strings.Contains(target, "/") {
		prefix, err := parseValidatedAllowlistPrefix(rawEntry, target)
		if err != nil {
			return err
		}
		p.cidrs = append(p.cidrs, llmCIDRRule{prefix: prefix, port: port})
		return nil
	}

	// Single IP literal
	if addr, err := netip.ParseAddr(target); err == nil {
		if addr.Zone() != "" {
			return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q must not contain an IPv6 zone ID", rawEntry)
		}
		addr = addr.Unmap()
		prefix := netip.PrefixFrom(addr, addr.BitLen())
		if err := validateAllowlistPrefix(rawEntry, prefix); err != nil {
			return err
		}
		p.cidrs = append(p.cidrs, llmCIDRRule{prefix: prefix, port: port})
		return nil
	}

	// Hostname entry
	host := NormalizeLLMHostname(target)
	if err := validateAllowlistHostname(rawEntry, host); err != nil {
		return err
	}
	p.hosts[endpointKey(host, port)] = llmHostRule{}
	return nil
}

func parseValidatedAllowlistPrefix(rawEntry, rawPrefix string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(rawPrefix)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q has invalid CIDR %q: %w", rawEntry, rawPrefix, err)
	}
	if prefix.Addr().Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q must not contain an IPv6 zone ID", rawEntry)
	}
	if prefix.Addr().Is4In6() {
		bits := prefix.Bits() - 96
		if bits < 0 {
			return netip.Prefix{}, fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q uses invalid IPv4-mapped prefix", rawEntry)
		}
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), bits)
	}
	prefix = prefix.Masked()
	if err := validateAllowlistPrefix(rawEntry, prefix); err != nil {
		return netip.Prefix{}, err
	}
	return prefix, nil
}

func validateAllowlistPrefix(rawEntry string, prefix netip.Prefix) error {
	if prefix.Bits() == 0 {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q must not use a /0 wildcard prefix", rawEntry)
	}
	for _, forbidden := range allowlistForbiddenPrefixes {
		if prefix.Overlaps(forbidden) {
			return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q overlaps forbidden IP range %s", rawEntry, forbidden)
		}
	}
	if prefix.IsSingleIP() {
		for _, ip := range exactForbiddenAllowlistIPs {
			if prefix.Addr() == ip {
				return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q targets forbidden metadata IP %s", rawEntry, ip)
			}
		}
	}
	return nil
}

func validateAllowlistHostname(rawEntry, host string) error {
	if host == "" {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q has empty hostname", rawEntry)
	}
	if strings.ContainsAny(host, " \t\r\n/\\*@:") {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q contains invalid hostname characters", rawEntry)
	}
	if _, isLoopback := loopbackHostnames[host]; isLoopback {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q: use host.containers.internal:<port> instead of loopback host %q", rawEntry, host)
	}
	if isSkadiaInternalServiceHost(host) {
		return fmt.Errorf("LLM_ALLOWED_ENDPOINTS entry %q targets blocked internal service %q", rawEntry, host)
	}
	return nil
}

func parseStrictPort(portStr string) (uint16, error) {
	portStr = strings.TrimSpace(portStr)
	if portStr == "" {
		return 0, fmt.Errorf("port is required")
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("invalid port %q (must be 1..65535)", portStr)
	}
	return uint16(n), nil
}

func endpointKey(host string, port uint16) string {
	return fmt.Sprintf("%s:%d", NormalizeLLMHostname(host), port)
}

// NormalizeLLMHostname canonicalizes a hostname consistently across URL
// normalization, allowlist parsing, and dial-time checks.
func NormalizeLLMHostname(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isSkadiaInternalServiceHost(host string) bool {
	host = NormalizeLLMHostname(host)
	if host == "" {
		return false
	}
	if _, blocked := skadiaInternalServices[host]; blocked {
		return true
	}
	// Strip compose container wrapper: skadia-<service>-<replica> or skadia-<service>
	if rest, ok := strings.CutPrefix(host, "skadia-"); ok {
		for svc := range skadiaInternalServices {
			if rest == svc || strings.HasPrefix(rest, svc+"-") {
				return true
			}
		}
	}
	// Strip internal DNS suffixes for known Skadia service labels.
	for _, suffix := range []string{".dns.podman", ".svc.cluster.local", ".internal"} {
		if base, ok := strings.CutSuffix(host, suffix); ok {
			firstLabel, _, _ := strings.Cut(base, ".")
			if _, blocked := skadiaInternalServices[firstLabel]; blocked {
				return true
			}
		}
	}
	return false
}

// ParseAndUnmapLLMIP parses an IP literal safely (rejecting zone IDs and
// unmapping IPv4-mapped IPv6 including hex forms such as ::ffff:a9fe:a9fe).
func ParseAndUnmapLLMIP(raw string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func extractEmbeddedIPv4(addr netip.Addr) []netip.Addr {
	if !addr.Is6() {
		return nil
	}
	b := addr.As16()
	var out []netip.Addr
	switch {
	case prefixNAT64Well.Contains(addr) || prefixNAT64Local.Contains(addr) || prefixIPv4Compat.Contains(addr) || prefixSIIT.Contains(addr):
		out = append(out, netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	case prefix6to4.Contains(addr):
		out = append(out, netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
	case prefixTeredo.Contains(addr):
		out = append(out,
			netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]}),
			netip.AddrFrom4([4]byte{^b[12], ^b[13], ^b[14], ^b[15]}),
		)
	}
	return out
}

func isLoopbackLLMIP(addr netip.Addr) bool {
	if prefixLoopbackV4.Contains(addr) || prefixLoopbackV6.Contains(addr) {
		return true
	}
	for _, emb := range extractEmbeddedIPv4(addr) {
		if prefixLoopbackV4.Contains(emb) {
			return true
		}
	}
	return false
}

func isLinkLocalLLMIP(addr netip.Addr) bool {
	if prefixLinkLocalV4.Contains(addr) || prefixLinkLocalV6.Contains(addr) {
		return true
	}
	for _, emb := range extractEmbeddedIPv4(addr) {
		if prefixLinkLocalV4.Contains(emb) {
			return true
		}
	}
	return false
}

// IsHardBlockedLLMIP returns true for addresses that must never be reached by
// LLM HTTP clients even when LLM_ALLOWED_ENDPOINTS is configured.
func IsHardBlockedLLMIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	for _, p := range hardBlockedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	for _, emb := range extractEmbeddedIPv4(addr) {
		for _, p := range hardBlockedPrefixes {
			if p.Contains(emb) {
				return true
			}
		}
	}
	return false
}

// IsRestrictedByDefaultLLMIP returns true for any private, loopback, link-local,
// CGNAT, transition, or hard-blocked IP address.
func IsRestrictedByDefaultLLMIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if IsHardBlockedLLMIP(addr) {
		return true
	}
	for _, p := range restrictedByDefaultPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	for _, emb := range extractEmbeddedIPv4(addr) {
		for _, p := range restrictedByDefaultPrefixes {
			if p.Contains(emb) {
				return true
			}
		}
	}
	return false
}

// IsBlockedLLMIPString is a fail-closed helper for checking raw IP strings
// against the default SSRF block policy.
func IsBlockedLLMIPString(raw string) bool {
	addr, ok := ParseAndUnmapLLMIP(raw)
	if !ok {
		return true
	}
	return IsRestrictedByDefaultLLMIP(addr)
}

func (p *LLMEndpointPolicy) isOwnContainerIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	var ips map[netip.Addr]struct{}
	if p != nil && p.ownIPs != nil {
		ips = p.ownIPs
	} else {
		ips = currentLocalInterfaceIPs()
	}
	_, found := ips[addr]
	return found
}

func (p *LLMEndpointPolicy) allowsHostPort(host string, port uint16) (llmHostRule, bool) {
	if p == nil || len(p.hosts) == 0 {
		return llmHostRule{}, false
	}
	rule, ok := p.hosts[endpointKey(host, port)]
	return rule, ok
}

// AllowsIPPort checks whether an explicit IP/CIDR rule in the policy permits
// dialing addr on port.
func (p *LLMEndpointPolicy) AllowsIPPort(addr netip.Addr, port uint16) bool {
	if p == nil || len(p.cidrs) == 0 || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if IsHardBlockedLLMIP(addr) || p.isOwnContainerIP(addr) || isLoopbackLLMIP(addr) || isLinkLocalLLMIP(addr) {
		return false
	}
	for _, rule := range p.cidrs {
		if rule.port == port && rule.prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isBuiltinLocalLLMHost(host string) bool {
	host = NormalizeLLMHostname(host)
	return host == "ollama" || host == "host.containers.internal"
}

func isBuiltinLocalEndpoint(host string, port uint16) bool {
	_, ok := builtinLocalLLMEndpoints[endpointKey(host, port)]
	return ok
}

// CheckStatic performs pure, zero-DNS static policy checks for URL syntax
// normalization (safe for hot paths such as LLMResolver.Resolve).
func (p *LLMEndpointPolicy) CheckStatic(host, effectivePort string, hasExplicitPort bool) error {
	host = NormalizeLLMHostname(host)
	if host == "" {
		return fmt.Errorf("api_base host is required")
	}
	portNum, err := parseStrictPort(effectivePort)
	if err != nil {
		return fmt.Errorf("api_base port invalid: %w", err)
	}
	if isSkadiaInternalServiceHost(host) {
		return fmt.Errorf("%w: host %q", ErrLLMEndpointBlocked, host)
	}
	if _, isLoopback := loopbackHostnames[host]; isLoopback {
		return fmt.Errorf("%w: host %q", ErrLLMEndpointBlocked, host)
	}

	// Built-in local hosts (ollama, host.containers.internal) must match either
	// built-in default ports (11434/8000/8080) or an explicit LLM_ALLOWED_ENDPOINTS
	// rule (which may include default ports 80/443 canonicalized after save).
	if isBuiltinLocalLLMHost(host) {
		if isBuiltinLocalEndpoint(host, portNum) {
			return nil
		}
		if _, ok := p.allowsHostPort(host, portNum); ok {
			return nil
		}
		if !hasExplicitPort {
			return fmt.Errorf("%w: host %q requires an explicit allowed port", ErrLLMEndpointBlocked, host)
		}
		return fmt.Errorf("%w: address %q", ErrLLMEndpointBlocked, net.JoinHostPort(host, effectivePort))
	}

	// Explicit allowlisted hostname passes static check (resolved & verified at dial/save time).
	if _, ok := p.allowsHostPort(host, portNum); ok {
		return nil
	}

	// Literal IP check (covers IPv4, IPv6, and IPv4-mapped IPv6 hex forms).
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return fmt.Errorf("%w: IP %q must not include a zone ID", ErrLLMEndpointBlocked, host)
		}
		addr = addr.Unmap()
		if IsHardBlockedLLMIP(addr) || p.isOwnContainerIP(addr) {
			return fmt.Errorf("%w: address %q", ErrLLMEndpointBlocked, net.JoinHostPort(host, effectivePort))
		}
		if IsRestrictedByDefaultLLMIP(addr) && !p.AllowsIPPort(addr, portNum) {
			return fmt.Errorf("%w: address %q", ErrLLMEndpointBlocked, net.JoinHostPort(host, effectivePort))
		}
		return nil
	}

	return nil
}

// EvaluateDial resolves host (using lookupFn), validates every resolved IP
// against the unified SSRF policy, and returns the first verified IP literal
// to dial directly (preventing DNS rebinding).
func (p *LLMEndpointPolicy) EvaluateDial(
	ctx context.Context,
	host, port string,
	lookupFn func(context.Context, string) ([]string, error),
) (string, error) {
	host = NormalizeLLMHostname(host)
	if host == "" {
		return "", fmt.Errorf("LLM api_base host is empty")
	}
	portNum, err := parseStrictPort(port)
	if err != nil {
		return "", fmt.Errorf("LLM api_base port invalid: %w", err)
	}
	if isSkadiaInternalServiceHost(host) {
		return "", fmt.Errorf("%w: host %q", ErrLLMEndpointBlocked, host)
	}
	if _, isLoopback := loopbackHostnames[host]; isLoopback {
		return "", fmt.Errorf("%w: host %q", ErrLLMEndpointBlocked, host)
	}
	if lookupFn == nil {
		lookupFn = net.DefaultResolver.LookupHost
	}

	// Case 1: Built-in local container/host hostnames (ollama, host.containers.internal).
	if isBuiltinLocalLLMHost(host) {
		_, explicitlyAllowed := p.allowsHostPort(host, portNum)
		if !isBuiltinLocalEndpoint(host, portNum) && !explicitlyAllowed {
			return "", fmt.Errorf("%w: LLM api_base address %s is not allowed", ErrLLMEndpointBlocked, net.JoinHostPort(host, port))
		}
		ips, err := lookupFn(ctx, host)
		if err != nil {
			return "", fmt.Errorf("LLM DNS resolution failed: %w", err)
		}
		if len(ips) == 0 {
			return "", fmt.Errorf("LLM DNS resolution returned no addresses")
		}
		var first netip.Addr
		for _, ipStr := range ips {
			addr, ok := ParseAndUnmapLLMIP(ipStr)
			if !ok || IsHardBlockedLLMIP(addr) || p.isOwnContainerIP(addr) || isLoopbackLLMIP(addr) {
				return "", fmt.Errorf("%w: resolves to blocked IP %s", ErrLLMEndpointBlocked, ipStr)
			}
			// Note: rootless Podman resolves host.containers.internal to 169.254.1.2
			// (link-local, non-metadata). Allow that for host.containers.internal only.
			if host != "host.containers.internal" && isLinkLocalLLMIP(addr) {
				return "", fmt.Errorf("%w: resolves to blocked link-local IP %s", ErrLLMEndpointBlocked, ipStr)
			}
			if !first.IsValid() {
				first = addr
			}
		}
		return first.String(), nil
	}

	// Case 2: Explicit allowlisted hostname from LLM_ALLOWED_ENDPOINTS.
	if rule, ok := p.allowsHostPort(host, portNum); ok {
		ips, err := lookupFn(ctx, host)
		if err != nil {
			return "", fmt.Errorf("LLM DNS resolution failed: %w", err)
		}
		if len(ips) == 0 {
			return "", fmt.Errorf("LLM DNS resolution returned no addresses")
		}
		var first netip.Addr
		for _, ipStr := range ips {
			addr, ok := ParseAndUnmapLLMIP(ipStr)
			if !ok || IsHardBlockedLLMIP(addr) || p.isOwnContainerIP(addr) {
				return "", fmt.Errorf("%w: resolves to blocked IP %s", ErrLLMEndpointBlocked, ipStr)
			}
			if isLoopbackLLMIP(addr) || isLinkLocalLLMIP(addr) {
				return "", fmt.Errorf("%w: resolves to blocked local IP %s", ErrLLMEndpointBlocked, ipStr)
			}
			if rule.pinnedCIDR != nil && !rule.pinnedCIDR.Contains(addr) {
				return "", fmt.Errorf("%w: resolved IP %s is outside pinned CIDR %s", ErrLLMEndpointBlocked, addr, rule.pinnedCIDR)
			}
			if !first.IsValid() {
				first = addr
			}
		}
		return first.String(), nil
	}

	// Case 3: Literal IP or arbitrary hostname.
	var rawIPs []string
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", fmt.Errorf("%w: IP %q must not include a zone ID", ErrLLMEndpointBlocked, host)
		}
		rawIPs = []string{addr.Unmap().String()}
	} else {
		rawIPs, err = lookupFn(ctx, host)
		if err != nil {
			return "", fmt.Errorf("LLM DNS resolution failed: %w", err)
		}
		if len(rawIPs) == 0 {
			return "", fmt.Errorf("LLM DNS resolution returned no addresses")
		}
	}

	var first netip.Addr
	for _, ipStr := range rawIPs {
		addr, ok := ParseAndUnmapLLMIP(ipStr)
		if !ok || IsHardBlockedLLMIP(addr) || p.isOwnContainerIP(addr) {
			return "", fmt.Errorf("%w: resolves to blocked IP %s", ErrLLMEndpointBlocked, ipStr)
		}
		if IsRestrictedByDefaultLLMIP(addr) && !p.AllowsIPPort(addr, portNum) {
			return "", fmt.Errorf("%w: resolves to blocked private IP %s", ErrLLMEndpointBlocked, addr)
		}
		if !first.IsValid() {
			first = addr
		}
	}
	return first.String(), nil
}
