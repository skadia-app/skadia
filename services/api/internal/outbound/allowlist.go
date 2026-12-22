package outbound

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Allowlist names the endpoints an operator has opened although the rule of
// the caller would reject them. It is immutable after parsing, so it is safe
// for concurrent use.
//
// Entry syntax (comma-separated, every entry needs an explicit port):
//
//	<hostname>:<port>      e.g. hub.lan:8123
//	<ipv4>:<port>          e.g. 192.168.1.50:8123   (treated as /32)
//	<ipv4-cidr>:<port>     e.g. 10.0.0.0/24:8080
//	[<ipv6>]:<port>        e.g. [fd12::5]:8123      (treated as /128)
//	[<ipv6-cidr>]:<port>   e.g. [fd12::/64]:8123
//
// Rejected: entries without a port, /0 prefixes, wildcards, IPv6 zone IDs and
// whatever AllowlistRules excludes. A nil or empty allowlist allows nothing.
type Allowlist struct {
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

// AllowlistRules states what an operator cannot open. Every field is required.
type AllowlistRules struct {
	// Variable is the environment variable named in error messages.
	Variable string
	// Never holds the classes no entry may cover.
	Never Classes
	// ForbiddenHost reports canonical host names no entry may use.
	ForbiddenHost func(host string) bool
}

// ParseAllowlist parses the value of the variable. An empty (or
// whitespace-only) value yields an empty allowlist and no error. Any malformed
// or forbidden entry makes the whole value invalid.
func ParseAllowlist(raw string, rules AllowlistRules) (*Allowlist, error) {
	if rules.Never == 0 || rules.ForbiddenHost == nil {
		return nil, errors.New("outbound: AllowlistRules without Never or ForbiddenHost")
	}
	allowlist := &Allowlist{hosts: map[hostPort]struct{}{}}
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if err := allowlist.addEntry(entry, rules); err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", rules.Variable, entry, err)
		}
	}
	return allowlist, nil
}

func (a *Allowlist) addEntry(entry string, rules AllowlistRules) error {
	hostPart, port, bracketed, err := splitEntry(entry)
	if err != nil {
		return err
	}
	if strings.Contains(hostPart, "/") {
		prefix, err := parseEntryPrefix(hostPart, bracketed, rules.Never)
		if err != nil {
			return err
		}
		a.prefixes = append(a.prefixes, prefixPort{prefix: prefix, port: port})
		return nil
	}
	if addr, err := netip.ParseAddr(hostPart); err == nil {
		if bracketed != addr.Is6() {
			return errors.New("IPv6 addresses must be bracketed and IPv4 addresses must not")
		}
		if rules.Never.Contain(addr) {
			return fmt.Errorf("address %s is hard-blocked", addr)
		}
		addr = addr.Unmap()
		a.prefixes = append(a.prefixes, prefixPort{prefix: netip.PrefixFrom(addr, addr.BitLen()), port: port})
		return nil
	}
	if bracketed {
		return errors.New("invalid IPv6 address")
	}
	host := CanonicalHost(hostPart)
	if err := validateHostname(host); err != nil {
		return err
	}
	if rules.ForbiddenHost(host) {
		return fmt.Errorf("hostname %q is hard-blocked", host)
	}
	a.hosts[hostPort{host: host, port: port}] = struct{}{}
	return nil
}

// splitEntry separates host and port and reports whether the host was
// written in brackets.
func splitEntry(entry string) (host string, port uint16, bracketed bool, err error) {
	if strings.Contains(entry, "*") {
		return "", 0, false, errors.New("wildcards are not allowed")
	}
	if strings.Contains(entry, "%") {
		return "", 0, false, errors.New("IPv6 zone IDs are not allowed")
	}
	host, portPart, ok := strings.CutLast(entry, ":")
	if inner, isBracketed := strings.CutPrefix(entry, "["); isBracketed {
		bracketed = true
		var rest string
		if host, rest, ok = strings.Cut(inner, "]"); !ok {
			return "", 0, false, errors.New("missing closing bracket")
		}
		if portPart, ok = strings.CutPrefix(rest, ":"); !ok {
			return "", 0, false, errors.New("explicit port required (use [ipv6]:port)")
		}
	} else if !ok {
		return "", 0, false, errors.New("explicit port required (use host:port)")
	} else if strings.Contains(host, ":") {
		return "", 0, false, errors.New("IPv6 addresses must be enclosed in brackets: [ipv6]:port")
	}
	if port, err = parsePort(portPart); err != nil {
		return "", 0, false, err
	}
	if host == "" {
		return "", 0, false, errors.New("empty host")
	}
	return host, port, bracketed, nil
}

func parseEntryPrefix(s string, bracketed bool, never Classes) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid CIDR: %w", err)
	}
	if bracketed != prefix.Addr().Is6() {
		return netip.Prefix{}, errors.New("IPv6 CIDRs must be bracketed and IPv4 CIDRs must not")
	}
	prefix = canonicalPrefix(prefix)
	if prefix.Bits() == 0 {
		return netip.Prefix{}, errors.New("/0 prefixes are not allowed")
	}
	if blocked, ok := never.Overlap(prefix); ok {
		return netip.Prefix{}, fmt.Errorf("CIDR overlaps hard-blocked range %s", blocked)
	}
	return prefix, nil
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

func parsePort(s string) (uint16, error) {
	if s == "" {
		return 0, errors.New("explicit port required")
	}
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return uint16(n), nil
}

// Empty reports whether the allowlist allows nothing.
func (a *Allowlist) Empty() bool {
	return a == nil || (len(a.hosts) == 0 && len(a.prefixes) == 0)
}

// MayAllow reports whether Allows can be true for some address of the host, so
// that a name without any matching entry needs no lookup.
func (a *Allowlist) MayAllow(canonicalHost string, port uint16) bool {
	if a.Empty() {
		return false
	}
	_, named := a.hosts[hostPort{host: canonicalHost, port: port}]
	return named || slices.ContainsFunc(a.prefixes, func(pp prefixPort) bool { return pp.port == port })
}

// Allows reports whether the target is covered by the allowlist, either via
// a <hostname>:<port> entry matching canonicalHost (see CanonicalHost) or via
// a CIDR/IP entry containing addr. The port must always match. A host name
// entry says nothing about the address behind it, so callers must check the
// classes that are never reachable separately.
func (a *Allowlist) Allows(canonicalHost string, port uint16, addr netip.Addr) bool {
	if a.Empty() {
		return false
	}
	if canonicalHost != "" {
		if _, ok := a.hosts[hostPort{host: canonicalHost, port: port}]; ok {
			return true
		}
	}
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	for _, pp := range a.prefixes {
		if pp.port == port && pp.prefix.Contains(addr) {
			return true
		}
	}
	return false
}
