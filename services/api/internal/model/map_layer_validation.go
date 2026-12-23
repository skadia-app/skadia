package model

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// Sentinel errors returned by ValidateURLTemplate. Callers should use errors.Is.
var (
	// ErrPrivateIPBlocked is returned when blockPrivateIPs=true and the URL resolves
	// to an address in mapLayerBlocked.
	ErrPrivateIPBlocked = errors.New("tile-URL on private network address blocked")
	// ErrPrivateNetwork is the ErrPrivateIPBlocked for a server in a private
	// network, which the Skadia server may load tiles from once the operator has
	// opened it. The other blocked addresses stay closed to it as well.
	ErrPrivateNetwork = fmt.Errorf("%w: private network", ErrPrivateIPBlocked)
	// ErrProxyTargetNotAllowed is returned when the Skadia server must not load
	// tiles from the server of an address.
	ErrProxyTargetNotAllowed = errors.New("the Skadia server may not load this map: the operator has not opened its server")
	// ErrProxyTargetBlocked is the ErrProxyTargetNotAllowed for a server that the
	// operator cannot open either: the local machine, a container of the
	// installation or a metadata service.
	ErrProxyTargetBlocked = fmt.Errorf("%w and cannot do so", ErrProxyTargetNotAllowed)
	// ErrStyleURLTooLong is returned when style_url exceeds 2048 chars (DB CHECK).
	ErrStyleURLTooLong = errors.New("style_url too long (max 2048)")
	// ErrStyleURLEmpty is returned when style_url is required but empty.
	ErrStyleURLEmpty = errors.New("style_url must not be empty")
	// ErrStyleURLInvalid is returned when style_url is neither a same-origin
	// /api/v1/ relative path nor a parseable https URL.
	ErrStyleURLInvalid = errors.New("style_url must be an https URL or a /api/v1/ relative path")
	// ErrBlockedHostname is returned when blockPrivateIPs=true and the hostname
	// is one of the local machine or of a container of the installation.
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
func ValidateURLTemplate(ctx context.Context, tpl string, blockPrivateIPs bool) error {
	if !blockPrivateIPs {
		return validateURLTemplate(tpl, noHostCheck)
	}
	return validateNewURLTemplate(ctx, tpl, nil)
}

func validateNewURLTemplate(ctx context.Context, tpl string, lookup HostLookup) error {
	ctx, cancel := context.WithTimeout(ctx, addressLookupTimeout)
	defer cancel()
	return validateURLTemplate(tpl, resolvingHostCheck(ctx, lookup))
}

// ProxyTargetCheck decides whether the Skadia server may load tiles from a
// server. It returns ErrProxyTargetNotAllowed, ErrProxyTargetBlocked or
// ErrHostResolutionFailed. Without one, no layer can be loaded through the
// Skadia server.
type ProxyTargetCheck func(ctx context.Context, server TileServer) error

// NewLayerAddress validates the address of a new layer or a changed address
// with the lookups bound to Context.
type NewLayerAddress struct {
	Context     context.Context
	ProxyTarget ProxyTargetCheck
}

func (a NewLayerAddress) URLTemplate(tpl string) error {
	return ValidateURLTemplate(a.Context, tpl, true)
}

// ProxiedURLTemplate checks the address of a layer that is loaded through the
// Skadia server. It may use http and lead to an internal server, if the
// operator has opened that server.
func (a NewLayerAddress) ProxiedURLTemplate(tpl string) error {
	ctx, cancel := context.WithTimeout(a.Context, addressLookupTimeout)
	defer cancel()
	return validateProxiedURLTemplate(ctx, tpl, a.ProxyTarget)
}

func validateProxiedURLTemplate(ctx context.Context, tpl string, allowed ProxyTargetCheck) error {
	servers, err := tileTemplateServers(tpl, true)
	if err != nil {
		return err
	}
	if allowed == nil {
		return ErrProxyTargetNotAllowed
	}
	return checkAll(servers, func(server TileServer) error { return allowed(ctx, server) })
}

func (a NewLayerAddress) StyleURL(style string) error {
	return ValidateStyleURL(a.Context, style, true)
}

// validateImportedURLTemplate is for a url_template from an export, which may
// have the older form too. A user name or password is never accepted.
func validateImportedURLTemplate(tpl string, check hostCheck) error {
	if strings.Contains(urlAuthority(tpl), "@") {
		return errTileTemplateCredentials()
	}
	err := validateURLTemplate(tpl, noHostCheck)
	if err == nil {
		return validateURLTemplate(tpl, check)
	}
	olderHosts, olderErr := olderTileTemplateHosts(tpl)
	if olderErr != nil {
		return err
	}
	return checkAll(olderHosts, check)
}

// hostCheck checks the host of an absolute layer URL: noHostCheck (tests and
// dry runs only), a resolvingHostCheck or the one of a LayerAddressChecker.
type hostCheck func(host string) error

func noHostCheck(string) error { return nil }

// resolvingHostCheck checks the host with blockPrivateHost, looking it up
// with lookup (nil: the system resolver) within ctx.
func resolvingHostCheck(ctx context.Context, lookup HostLookup) hostCheck {
	return func(host string) error { return blockPrivateHost(ctx, host, lookup) }
}

func validateURLTemplate(tpl string, check hostCheck) error {
	servers, err := tileTemplateServers(tpl, false)
	if err != nil {
		return err
	}
	return checkAll(servers, func(server TileServer) error { return check(server.Host) })
}

// checkAll checks every server. A blocked one decides, also when another one
// cannot be resolved: an import keeps layers whose host does not resolve. One
// for which there is a remedy, loading through the Skadia server or opening it
// for that, only decides if no other is refused for another reason.
func checkAll[Server any](servers []Server, check func(Server) error) error {
	var unresolved, curable error
	for _, server := range servers {
		switch err := check(server); {
		case err == nil:
		case errors.Is(err, ErrHostResolutionFailed):
			unresolved = err
		case errors.Is(err, ErrPrivateNetwork),
			errors.Is(err, ErrProxyTargetNotAllowed) && !errors.Is(err, ErrProxyTargetBlocked):
			curable = err
		default:
			return err
		}
	}
	return cmp.Or(curable, unresolved)
}

var (
	reOlderPlaceholder  = regexp.MustCompile(`\{[^}]+\}`)
	olderPlaceholders   = map[string]bool{"{z}": true, "{x}": true, "{y}": true}
	errOlderPlaceholder = errors.New("url_template must contain {z}, {x} and {y} and no unsupported placeholder")
)

// olderTileTemplateHosts checks a url_template by the rules that applied before
// tileTemplateServers: {z}, {x} and {y} required, any number of {switch:...}, no
// other placeholder, and no rule about where they stand. It returns the host of
// every server the first {switch:...} names, the only one the web interface
// expands. {z}, {x} and {y} in the host name are filled with 1, so other hosts
// they lead to are not seen and only the browser may load such an address. For
// imported addresses only.
func olderTileTemplateHosts(tpl string) ([]string, error) {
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
		u, err := parseLayerURL(reSwitch.ReplaceAllString(address, "a"))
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
func parseLayerURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errAddressInvalid
	}
	if u.Scheme == "http" {
		return nil, ErrHTTPSRequired
	}
	if u.Scheme != "https" {
		return nil, errAddressStart
	}
	// Without a host here, browsers take one from what follows
	// (https:///10.0.0.1/... loads from 10.0.0.1), so it must be explicit.
	if u.Hostname() == "" {
		return nil, ErrInvalidHost
	}
	return u, nil
}

// mapLayerBlocked holds the classes a map layer address must not lead to.
// The browser loads the map, not the server, so shared addresses stay allowed:
// that is how it reaches a map server in a VPN. A NAT64 address leads through
// the network of the browser too, so the IPv4 address inside it does not count.
const mapLayerBlocked = outbound.Invalid | outbound.Unspecified | outbound.Loopback |
	outbound.LinkLocal | outbound.Metadata | outbound.Private | outbound.Multicast

func checkIPBlocked(ip net.IP) error {
	// An unreadable address becomes the zero address, which is Invalid.
	addr, _ := netip.AddrFromSlice(ip)
	switch {
	case outbound.Private.Contain(addr):
		return ErrPrivateNetwork
	case mapLayerBlocked.Contain(addr):
		return ErrPrivateIPBlocked
	}
	return nil
}

// blockPrivateHostLiteral applies the checks of blockPrivateHost that need no
// DNS lookup, on the host as browsers read it (browserHost): blocked IP
// addresses in any notation, names of the local machine and names of the
// containers of the installation.
func blockPrivateHostLiteral(host string) error {
	name, ip, err := browserHost(host)
	switch {
	case err != nil:
		return err
	case ip != nil:
		return checkIPBlocked(ip)
	case outbound.IsInternalName(name):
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
//  1. IP literals in mapLayerBlocked.
//  2. Names of the local machine and of the containers of the installation
//     (covers DNS-lying cases).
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
// hostnameLookupTimeout) and rejects it when any address is blocked, with
// ErrPrivateNetwork only if all blocked ones are in a private network.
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
	var blocked error
	for _, a := range addrs {
		err := checkIPBlocked(a.IP)
		if err != nil && !errors.Is(err, ErrPrivateNetwork) {
			return err
		}
		blocked = cmp.Or(blocked, err)
	}
	return blocked
}

// ValidateStyleURL checks a vector_style / protomaps_offline style document URL.
// Accepted shapes:
//   - same-origin relative path beginning with "/api/v1/" (e.g. "/api/v1/tiles/style.json")
//   - absolute https URL (plain http: ErrHTTPSRequired); for blockPrivateIPs=true, hosts are
//     checked like in ValidateURLTemplate (SSRF defense).
//
// The 2048-char limit mirrors the DB CHECK constraint.
func ValidateStyleURL(ctx context.Context, s string, blockPrivateIPs bool) error {
	check := noHostCheck
	if blockPrivateIPs {
		check = resolvingHostCheck(ctx, nil)
	}
	return validateStyleURL(s, check)
}

func validateStyleURL(s string, hosts hostCheck) error {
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
	if u.Scheme == "http" {
		return fmt.Errorf("style_url: %w", ErrHTTPSRequired)
	}
	if u.Scheme != "https" {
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
