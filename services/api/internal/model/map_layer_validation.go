package model

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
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

var (
	// {z}, {x}, {y} are mandatory; {switch:a,b,c} optional.
	rePlaceholderZ    = regexp.MustCompile(`\{z\}`)
	rePlaceholderX    = regexp.MustCompile(`\{x\}`)
	rePlaceholderY    = regexp.MustCompile(`\{y\}`)
	reSwitch          = regexp.MustCompile(`\{switch:([a-z0-9]+(?:,[a-z0-9]+)*)\}`)
	rePlaceholder     = regexp.MustCompile(`\{[^}]+\}`)
	knownPlaceholders = map[string]bool{"{z}": true, "{x}": true, "{y}": true}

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

// ValidateURLTemplate checks placeholder presence, scheme (https only; plain
// http returns ErrHTTPSRequired), length, and optionally
// blocks private/loopback IP literals (SSRF defense). Set blockPrivateIPs=true
// for any URL persisted to the database — both user_map_layers AND admin-managed
// map_layers — because system layers are served back to every user. Internal
// references (e.g. own backend endpoints) belong on relative /api/v1/ paths,
// not on absolute internal-IP/hostname URLs. blockPrivateIPs=false remains
// available for tests / dry-run paths only.
func ValidateURLTemplate(tpl string, blockPrivateIPs bool) error {
	check := noHostCheck
	if blockPrivateIPs {
		check = resolvingHostCheck(context.Background(), nil)
	}
	return validateURLTemplate(tpl, check, true)
}

// ValidateStoredURLTemplate is only for a url_template that a layer already
// stores and that is sent back unchanged: layers saved before https was
// required keep their plain http address until it is changed. It applies the
// syntax and scheme checks of ValidateURLTemplate without the https
// requirement and checks the host without a DNS lookup (private IP literals
// and blocked hostnames only), so an edit of other fields does not depend on
// the stored host still resolving.
func ValidateStoredURLTemplate(tpl string) error {
	return validateURLTemplate(tpl, blockPrivateHostLiteral, false)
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

func validateURLTemplate(tpl string, hosts hostCheck, requireHTTPS bool) error {
	if len(tpl) > 2048 {
		return errors.New("url_template too long (max 2048)")
	}
	if !rePlaceholderZ.MatchString(tpl) || !rePlaceholderX.MatchString(tpl) || !rePlaceholderY.MatchString(tpl) {
		return errors.New("url_template must contain {z}, {x}, and {y}")
	}
	// Reject unknown placeholders other than the supported set.
	for _, m := range rePlaceholder.FindAllString(tpl, -1) {
		if knownPlaceholders[m] {
			continue
		}
		if strings.HasPrefix(m, "{switch:") {
			if !reSwitch.MatchString(m) {
				return fmt.Errorf("invalid switch placeholder: %s", m)
			}
			continue
		}
		return fmt.Errorf("unsupported placeholder: %s (Phase 1 supports only {z},{x},{y},{switch:a,b,...})", m)
	}
	// Replace placeholders with valid characters before URL parsing.
	probe := tpl
	probe = rePlaceholderZ.ReplaceAllString(probe, "1")
	probe = rePlaceholderX.ReplaceAllString(probe, "1")
	probe = rePlaceholderY.ReplaceAllString(probe, "1")
	probe = reSwitch.ReplaceAllString(probe, "a")
	// Strip accidental leading/trailing whitespace before parsing so a URL
	// pasted with a leading space does not produce a cryptic "first path
	// segment cannot contain colon" error from net/url.
	probe = strings.TrimSpace(probe)
	u, err := url.Parse(probe)
	if err != nil {
		return fmt.Errorf("url_template parse error: %w", err)
	}
	if u.Scheme == "http" && requireHTTPS {
		return fmt.Errorf("url_template: %w", ErrHTTPSRequired)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("url_template scheme must be https, got %q", u.Scheme)
	}
	// Without a host here, browsers take one from what follows
	// (https:///10.0.0.1/... loads from 10.0.0.1), so it must be explicit.
	if u.Hostname() == "" {
		return fmt.Errorf("url_template: %w", ErrInvalidHost)
	}
	return hosts(u.Hostname())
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
			return fmt.Errorf("style_url parse error: %w", err)
		}
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("style_url parse error: %w", err)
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
