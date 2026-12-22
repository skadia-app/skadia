package model

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"
)

// Sentinel errors returned by ValidateURLTemplate. Callers should use errors.Is.
var (
	// ErrPrivateIPBlocked is returned when blockPrivateIPs=true and the URL resolves
	// to an RFC1918, loopback, or link-local address.
	ErrPrivateIPBlocked = errors.New("tile-URL on private network address blocked")
	// ErrIPv6ULABlocked is returned when blockPrivateIPs=true and the URL resolves
	// to an IPv6 ULA address (fc00::/7).
	ErrIPv6ULABlocked = errors.New("tile-URL on IPv6 ULA blocked")
	// ErrStyleURLTooLong is returned when style_url exceeds 2048 chars (DB CHECK).
	ErrStyleURLTooLong = errors.New("style_url too long (max 2048)")
	// ErrStyleURLEmpty is returned when style_url is required but empty.
	ErrStyleURLEmpty = errors.New("style_url must not be empty")
	// ErrStyleURLInvalid is returned when style_url is neither a same-origin
	// /api/v1/ relative path nor a parseable https URL.
	ErrStyleURLInvalid = errors.New("style_url must be an https URL or a /api/v1/ relative path")
	// ErrBlockedHostname is returned when blockPrivateIPs=true and the hostname
	// is in the blocked-hostname list (e.g. localhost, postgres, internal service names).
	ErrBlockedHostname = errors.New("tile-URL hostname is blocked")
	// ErrHostResolutionFailed is returned when DNS resolution fails for a
	// hostname during the SSRF check. The original net.DNSError (or other
	// resolver error) is wrapped — callers can use errors.Is to detect this
	// sentinel and surface a distinct "host_resolution_failed" code rather than
	// conflating it with a syntactically invalid URL. The validator still
	// fails closed (rejects the URL) for security.
	ErrHostResolutionFailed = errors.New("hostname resolution failed")
	// ErrHTTPSRequired is returned for an absolute url_template or style_url
	// with the plain http scheme. The browser loads map layers directly from
	// their server, and the web interface's Content-Security-Policy only lets
	// it load images and data from https servers, so such a layer would stay
	// empty.
	ErrHTTPSRequired = errors.New("map layer URL must use https")
)

// blockedHostnames is an exact-match list of hostnames that must never be the
// target of a user-submitted tile URL. Includes loopback aliases and well-known
// container service names that resolve inside the deployment network. Kept
// in-source (not env-driven) so the security boundary is auditable.
var blockedHostnames = map[string]struct{}{
	"localhost":             {},
	"localhost.localdomain": {},
	"ip6-localhost":         {},
	"ip6-loopback":          {},
	// Container service names that exist on the project's compose network.
	"postgres": {},
	"api":      {},
	"nats":     {},
	"garage":   {},
	"martin":   {},
	"brouter":  {},
	"litellm":  {},
	"ml":       {},
}

// hostnameLookupTimeout bounds DNS resolution at validation time. SSRF mitigation
// reduces (but does not eliminate) DNS-rebind risk: the hostname is resolved here,
// but the browser/server fetcher resolves again later and may receive a different
// address. Document this in any user-facing privacy notice.
const hostnameLookupTimeout = 1 * time.Second

// addressLookupTimeout bounds the lookups of all hosts of one address, which
// may name several servers.
const addressLookupTimeout = 3 * time.Second

var (
	reSwitch = regexp.MustCompile(`\{switch:([a-z0-9]+(?:,[a-z0-9]+)*)\}`)

	// attribution policy: only <a href="https?://"> + plain text; strip everything else.
	// Tighter than bluemonday default: only http/https schemes (no mailto, no relative URLs).
	attribPolicy = func() *bluemonday.Policy {
		p := bluemonday.StrictPolicy()
		p.AllowElements("a")
		p.AllowAttrs("href").OnElements("a")
		p.AllowURLSchemes("http", "https")
		p.RequireParseableURLs(true)
		p.RequireNoFollowOnLinks(true)
		return p
	}()
)

// ValidateURLTemplate checks a new or changed url_template: the form described
// at TileTemplateError, the scheme (https only; plain http returns
// ErrHTTPSRequired) and optionally the host of every server it names, blocking
// private and loopback addresses (SSRF defense). Set blockPrivateIPs=true
// for any URL persisted to the database — both user_map_layers AND admin-managed
// map_layers — because system layers are served back to every user. Internal
// references (e.g. own backend endpoints) belong on relative /api/v1/ paths,
// not on absolute internal-IP/hostname URLs. blockPrivateIPs=false remains
// available for tests / dry-run paths only.
func ValidateURLTemplate(tpl string, blockPrivateIPs bool) error {
	check := noHostCheck
	if blockPrivateIPs {
		ctx, cancel := context.WithTimeout(context.Background(), addressLookupTimeout)
		defer cancel()
		check = resolvingHostCheck(ctx, nil)
	}
	return validateURLTemplate(tpl, check, true)
}

// ValidateStoredURLTemplate is only for a url_template that a layer already
// stores and that is sent back unchanged. Rules that were added later must not
// keep the other fields of such a layer from being edited: it may still have
// the older form (see olderTileTemplateHosts) and a plain http address. The host
// is checked without a DNS lookup (private IP literals and blocked hostnames
// only), so an edit does not depend on the stored host still resolving.
func ValidateStoredURLTemplate(tpl string) error {
	if hosts, err := olderTileTemplateHosts(tpl, false); err == nil && checkHosts(hosts, blockPrivateHostLiteral) == nil {
		return nil
	}
	return validateURLTemplate(tpl, blockPrivateHostLiteral, false)
}

// validateImportedURLTemplate is for a url_template from an export, which may
// have the older form too. A user name or password is never accepted.
func validateImportedURLTemplate(tpl string, check hostCheck) error {
	if strings.Contains(urlAuthority(tpl), "@") {
		return errTileTemplateCredentials()
	}
	hosts, err := tileTemplateHosts(tpl, true)
	if err != nil {
		olderHosts, olderErr := olderTileTemplateHosts(tpl, true)
		if olderErr != nil {
			return err
		}
		hosts = olderHosts
	}
	return checkHosts(hosts, check)
}

// hostCheck checks the host of an absolute layer URL: noHostCheck (tests and
// dry runs only), blockPrivateHostLiteral (no lookup) or a resolvingHostCheck.
type hostCheck func(host string) error

func noHostCheck(string) error { return nil }

// resolvingHostCheck checks the host with blockPrivateHost, looking it up
// with lookup (nil: the system resolver) within ctx.
func resolvingHostCheck(ctx context.Context, lookup HostLookup) hostCheck {
	return func(host string) error { return blockPrivateHost(ctx, host, lookup) }
}

func validateURLTemplate(tpl string, check hostCheck, requireHTTPS bool) error {
	hosts, err := tileTemplateHosts(tpl, requireHTTPS)
	if err != nil {
		return err
	}
	return checkHosts(hosts, check)
}

// checkHosts checks every host. A blocked one decides, also when another one
// cannot be resolved: an import keeps layers whose host does not resolve.
func checkHosts(hosts []string, check hostCheck) error {
	var unresolved error
	for _, host := range hosts {
		switch err := check(host); {
		case err == nil:
		case errors.Is(err, ErrHostResolutionFailed):
			unresolved = err
		default:
			return err
		}
	}
	return unresolved
}

var (
	reOlderPlaceholder  = regexp.MustCompile(`\{[^}]+\}`)
	olderPlaceholders   = map[string]bool{"{z}": true, "{x}": true, "{y}": true}
	errOlderPlaceholder = errors.New("url_template must contain {z}, {x} and {y} and no unsupported placeholder")
)

// olderTileTemplateHosts checks a url_template by the rules that applied before
// tileTemplateHosts: {z}, {x} and {y} required, any number of {switch:...}, no
// other placeholder, and no rule about where they stand. It returns the host of
// every server the first {switch:...} names, the only one the web interface
// expands. {z}, {x} and {y} in the host name are filled with 1, so other hosts
// they lead to are not seen and only the browser may load such an address. For
// stored and imported addresses only.
func olderTileTemplateHosts(tpl string, requireHTTPS bool) ([]string, error) {
	if len(tpl) > tileTemplateMaxLen {
		return nil, errors.New("url_template too long")
	}
	for placeholder := range olderPlaceholders {
		if !strings.Contains(tpl, placeholder) {
			return nil, errOlderPlaceholder
		}
	}
	for _, m := range reOlderPlaceholder.FindAllString(tpl, -1) {
		if !olderPlaceholders[m] && (!strings.HasPrefix(m, "{switch:") || !reSwitch.MatchString(m)) {
			return nil, errOlderPlaceholder
		}
	}
	filled := strings.TrimSpace(strings.NewReplacer("{z}", "1", "{x}", "1", "{y}", "1").Replace(tpl))
	addresses := []string{filled}
	if list := reSwitch.FindStringSubmatch(filled); list != nil {
		addresses = nil
		for server := range strings.SplitSeq(list[1], ",") {
			addresses = append(addresses, strings.ReplaceAll(filled, list[0], server))
		}
	}
	var hosts []string
	for _, address := range addresses {
		u, err := parseLayerURL(reSwitch.ReplaceAllString(address, "a"), requireHTTPS)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(hosts, u.Hostname()) {
			hosts = append(hosts, u.Hostname())
		}
	}
	return hosts, nil
}

// errAddressStart and errAddressInvalid are fixed texts: the message of the
// URL parser repeats the address, which may contain a password or key.
var (
	errAddressStart   = errors.New("must start with https:// and a host name")
	errAddressInvalid = errors.New("is not a valid address")
)

// parseLayerURL parses an absolute layer address without placeholders.
func parseLayerURL(address string, requireHTTPS bool) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errAddressInvalid
	}
	if u.Scheme == "http" && requireHTTPS {
		return nil, ErrHTTPSRequired
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, errAddressStart
	}
	// Without a host here, browsers take one from what follows
	// (https:///10.0.0.1/... loads from 10.0.0.1), so it must be explicit.
	if u.Hostname() == "" {
		return nil, ErrInvalidHost
	}
	return u, nil
}

// checkIPBlocked returns the appropriate sentinel error for a private/loopback/
// link-local/ULA address, or nil if the IP is publicly routable.
func checkIPBlocked(ip net.IP) error {
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsPrivate() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return ErrPrivateIPBlocked
	}
	// IPv6 ULA (fc00::/7) — not covered by IsPrivate in all Go versions; double-check.
	if ip4 := ip.To4(); ip4 == nil && len(ip) == 16 && (ip[0]&0xfe) == 0xfc {
		return ErrIPv6ULABlocked
	}
	// 0.0.0.0/8 — Go's IsUnspecified covers only the bare 0.0.0.0; explicitly
	// reject the rest of the /8 ("this network").
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return ErrPrivateIPBlocked
	}
	return nil
}

// blockPrivateHostLiteral applies the checks of blockPrivateHost that need no
// DNS lookup, on the host as browsers read it (browserHost): blocked IP
// addresses in any notation, localhost and names below it, and the
// blockedHostnames list.
func blockPrivateHostLiteral(host string) error {
	name, ip, err := browserHost(host)
	switch {
	case err != nil:
		return err
	case ip != nil:
		return checkIPBlocked(ip)
	case isLocalhostName(name):
		return ErrBlockedHostname
	}
	if _, blocked := blockedHostnames[name]; blocked {
		return ErrBlockedHostname
	}
	return nil
}

// lookupName returns the name to resolve for a host that passed
// blockPrivateHostLiteral, or "" when there is nothing to resolve (no host,
// or an IP address).
func lookupName(host string) string {
	name, ip, err := browserHost(host)
	if err != nil || ip != nil {
		return ""
	}
	return name
}

// blockPrivateHost is the SSRF gatekeeper used by both validators when
// blockPrivateIPs=true. It rejects:
//  1. IP literals in private/loopback/link-local/ULA/0.0.0.0/8 ranges.
//  2. Hostnames in the exact-match blockedHostnames list (covers DNS-lying cases).
//  3. Hostnames that resolve via DNS to any blocked address (any A/AAAA record).
//
// DNS rebinding caveat: validation-time and fetch-time resolutions may differ.
// This function reduces but does not eliminate that risk. Reproduce the warning
// in user-facing privacy text where these URLs are configured.
func blockPrivateHost(ctx context.Context, host string, lookup HostLookup) error {
	if err := blockPrivateHostLiteral(host); err != nil {
		return err
	}
	name := lookupName(host)
	if name == "" {
		// No host, or an IP address — already checked above.
		return nil
	}
	return blockResolvedHost(ctx, name, lookup)
}

// HostLookup resolves a host name to its addresses; nil means the system
// resolver (net.DefaultResolver.LookupIPAddr).
type HostLookup func(ctx context.Context, host string) ([]net.IPAddr, error)

// hostResolutionError reports a failed lookup with a fixed message: the
// resolver's own message names the resolver address, which must not reach
// API responses or import warnings. errors.Is matches
// ErrHostResolutionFailed; errors.As still reaches the resolver error.
type hostResolutionError struct{ err error }

func (e *hostResolutionError) Error() string   { return ErrHostResolutionFailed.Error() }
func (e *hostResolutionError) Unwrap() []error { return []error{ErrHostResolutionFailed, e.err} }

// blockResolvedHost looks the host name up (bounded by
// hostnameLookupTimeout) and rejects it when any address is blocked.
func blockResolvedHost(ctx context.Context, host string, lookup HostLookup) error {
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ctx, cancel := context.WithTimeout(ctx, hostnameLookupTimeout)
	defer cancel()
	addrs, err := lookup(ctx, host)
	if err != nil {
		// Resolution failed (NXDOMAIN, timeout, network down). Fail closed
		// (reject the URL) but tag with ErrHostResolutionFailed so handlers can
		// surface a distinct "host_resolution_failed" code instead of the
		// generic "invalid_url".
		return &hostResolutionError{err: err}
	}
	for _, a := range addrs {
		if err := checkIPBlocked(a.IP); err != nil {
			return err
		}
	}
	return nil
}

// ValidateStyleURL checks a vector_style / protomaps_offline style document URL.
// Accepted shapes:
//   - same-origin relative path beginning with "/api/v1/" (e.g. "/api/v1/tiles/style.json")
//   - absolute https URL (plain http: ErrHTTPSRequired); for blockPrivateIPs=true, IP-literal hosts in the
//     RFC1918 / loopback / link-local / ULA ranges are rejected (SSRF defense).
//
// The 2048-char limit mirrors the DB CHECK constraint.
func ValidateStyleURL(s string, blockPrivateIPs bool) error {
	check := noHostCheck
	if blockPrivateIPs {
		check = resolvingHostCheck(context.Background(), nil)
	}
	return validateStyleURL(s, check, true)
}

// ValidateStoredStyleURL is the style_url counterpart of
// ValidateStoredURLTemplate: no https requirement and no DNS lookup.
func ValidateStoredStyleURL(s string) error {
	return validateStyleURL(s, blockPrivateHostLiteral, false)
}

func validateStyleURL(s string, hosts hostCheck, requireHTTPS bool) error {
	// Strip accidental leading/trailing whitespace before any check so a URL
	// pasted with surrounding spaces is accepted rather than producing a cryptic
	// parse error.
	s = strings.TrimSpace(s)
	if s == "" {
		return ErrStyleURLEmpty
	}
	if len(s) > 2048 {
		return ErrStyleURLTooLong
	}
	if strings.HasPrefix(s, "/api/v1/") {
		// Same-origin relative path; must still parse cleanly so admins can't
		// smuggle "/api/v1/..\\evil" or whitespace through.
		if _, err := url.Parse(s); err != nil {
			return fmt.Errorf("style_url %w", errAddressInvalid)
		}
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("style_url %w", errAddressInvalid)
	}
	if u.Scheme == "http" && requireHTTPS {
		return fmt.Errorf("style_url: %w", ErrHTTPSRequired)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return ErrStyleURLInvalid
	}
	if u.Hostname() == "" {
		return ErrStyleURLInvalid
	}
	return hosts(u.Hostname())
}

// SanitizeAttribution strips all HTML except <a href="https?://..."> and plain text.
// The returned string is safe for storage and rendering; never returns an error.
func SanitizeAttribution(input string) string {
	return attribPolicy.Sanitize(input)
}
