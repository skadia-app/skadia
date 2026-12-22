package model

import (
	"errors"
	"math"
	"net"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// ErrInvalidHost is returned for a layer URL host that browsers reject or
// would read differently than a plain name: a host that ends in a number
// but is no valid IPv4 address (such as 1.2.3.4.5 or 0x1g), an IPv6 literal
// that does not parse, a name of dots only, a name with a character that no
// host name can contain, or a non-ASCII name without a valid ASCII form.
var ErrInvalidHost = errors.New("map layer URL host is not valid")

// browserHostProfile maps a non-ASCII host name to its ASCII form the way
// browsers do (WHATWG URL "domain to ASCII": UTS #46 mapping, no
// transitional processing, no STD3 rules, no hyphen or length checks).
var browserHostProfile = idna.New(
	idna.MapForLookup(),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.BidiRule(),
	idna.CheckJoiners(true),
	idna.Transitional(false),
	idna.VerifyDNSLength(false),
)

// browserHost reads a URL host (url.URL.Hostname(): no port, no brackets)
// the way browsers do (WHATWG URL host parsing), so the address checks see
// the host the browser will connect to:
//   - an IPv6 literal is that address;
//   - a non-ASCII name is converted to its ASCII form, and names are
//     compared in lower case;
//   - a host whose last label is a number (decimal, 0x hexadecimal, or
//     octal with a leading 0) is an IPv4 address in any notation browsers
//     accept: 127.1, 2130706433, 0x7f000001 and 0177.0.0.1 are all
//     127.0.0.1;
//   - one trailing dot does not change the host (localhost. is localhost).
//
// It returns the address for an IP host, otherwise the lower-case name
// without the trailing dot. A host that browsers reject returns
// ErrInvalidHost.
func browserHost(host string) (name string, ip net.IP, err error) {
	if host == "" {
		return "", nil, nil
	}
	if strings.Contains(host, ":") {
		if ip := net.ParseIP(host); ip != nil {
			return "", ip, nil
		}
		return "", nil, ErrInvalidHost
	}
	if !isASCII(host) {
		ascii, err := browserHostProfile.ToASCII(host)
		if err != nil || !isASCII(ascii) {
			return "", nil, ErrInvalidHost
		}
		host = ascii
	}
	host = strings.ToLower(host)
	if endsInNumber(host) {
		ip, ok := parseBrowserIPv4(host)
		if !ok {
			return "", nil, ErrInvalidHost
		}
		return "", ip, nil
	}
	name = strings.TrimSuffix(host, ".")
	if strings.Trim(name, ".") == "" || strings.ContainsFunc(name, forbiddenInHost) {
		return "", nil, ErrInvalidHost
	}
	return name, nil, nil
}

// forbiddenInHost reports the characters browsers reject in a host name (WHATWG
// URL "forbidden domain code points"), which the mapping of a non-ASCII name can
// produce: a no-break space becomes a space, a fullwidth slash a slash.
func forbiddenInHost(r rune) bool {
	return r <= ' ' || r == 0x7f || strings.ContainsRune("#/:<>?@[\\]^|%", r)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// ipv4Parts splits a host into its labels, dropping one empty last label
// (a trailing dot), as the WHATWG IPv4 parser does.
func ipv4Parts(host string) []string {
	parts := strings.Split(host, ".")
	if len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// endsInNumber is the WHATWG "ends in a number" check.
func endsInNumber(host string) bool {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return false
		}
		parts = parts[:len(parts)-1]
	}
	last := parts[len(parts)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	_, ok := parseIPv4Number(last)
	return ok
}

// parseIPv4Number parses one IPv4 label: 0x/0X hexadecimal, a leading 0
// octal, decimal otherwise; "0x" alone is 0.
func parseIPv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	base := 10
	switch {
	case len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X"):
		base, s = 16, s[2:]
	case len(s) >= 2 && s[0] == '0':
		base, s = 8, s[1:]
	}
	if s == "" {
		return 0, true
	}
	for i := 0; i < len(s); i++ {
		if !isDigitInBase(s[i], base) {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, base, 64)
	if err != nil {
		// All digits valid, so the number is too large for any address.
		return math.MaxUint64, true
	}
	return n, true
}

func isDigitInBase(c byte, base int) bool {
	switch base {
	case 8:
		return c >= '0' && c <= '7'
	case 16:
		return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
	}
	return c >= '0' && c <= '9'
}

// parseBrowserIPv4 is the WHATWG IPv4 parser: one to four labels, each
// below 256 except the last, which fills the remaining bytes.
func parseBrowserIPv4(host string) (net.IP, bool) {
	parts := ipv4Parts(host)
	if len(parts) > 4 {
		return nil, false
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok {
			return nil, false
		}
		numbers[i] = n
	}
	for _, n := range numbers[:len(numbers)-1] {
		if n > 255 {
			return nil, false
		}
	}
	last := numbers[len(numbers)-1]
	if last >= uint64(1)<<(8*(5-len(numbers))) {
		return nil, false
	}
	addr := last
	for i, n := range numbers[:len(numbers)-1] {
		addr += n << (8 * (3 - i))
	}
	return net.IPv4(byte(addr>>24), byte(addr>>16), byte(addr>>8), byte(addr)), true
}

// isLocalhostName reports names that browsers and resolvers send to the
// local machine: localhost and every name below it.
func isLocalhostName(name string) bool {
	return name == "localhost" || strings.HasSuffix(name, ".localhost")
}
