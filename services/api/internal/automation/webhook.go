package automation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
)

const (
	webhookRequestTimeout = 5 * time.Second
	webhookMaxDrainBytes  = 1 << 20
)

// errPlainHTTPNotAllowlisted is returned when a plain-HTTP webhook resolves to
// at least one address that is not covered by the admin allowlist.
var errPlainHTTPNotAllowlisted = errors.New("plain HTTP webhooks require an allowlisted endpoint")

// webhookDenyPrefixes are reserved, special-purpose and non-public ranges that
// a webhook must not reach unless an admin allowlist entry covers the target.
var webhookDenyPrefixes = []netip.Prefix{
	// IPv4
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"), // reserved, incl. 255.255.255.255
	// IPv6
	netip.MustParsePrefix("::/8"), // reserved: unspecified, loopback, IPv4-compatible, IPv4-mapped forms
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"), // SIIT
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4
	netip.MustParsePrefix("fc00::/7"),        // unique local
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
	netip.MustParsePrefix("fe80::/10"),       // link-local
	netip.MustParsePrefix("ff00::/8"),        // multicast
}

// isBlockedIP reports whether a webhook must not connect to ipStr without an
// admin allowlist entry. Fail-closed: unparsable input and addresses carrying
// an IPv6 zone are blocked.
func isBlockedIP(ipStr string) bool {
	addr, err := netip.ParseAddr(ipStr)
	if err != nil {
		return true
	}
	// Prefix.Contains never matches an address with a zone, so the zone check
	// has to happen before any prefix test.
	if addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range webhookDenyPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// plainHTTPContextKey marks requests whose URL scheme is http so the dialer
// can enforce the allowlist requirement after DNS resolution.
type plainHTTPContextKey struct{}

// webhookSender owns one shared transport bound to one policy. It is rebuilt
// only when the policy changes, never per request.
type webhookSender struct {
	policy    *WebhookEndpointPolicy
	transport *http.Transport
	client    *http.Client

	// lookupHost resolves a hostname. Production uses net.DefaultResolver.
	lookupHost func(ctx context.Context, host string) ([]string, error)
	// dialPinned dials the already-validated "ip:port" address. Production
	// uses a plain net.Dialer.
	dialPinned func(ctx context.Context, network, addr string) (net.Conn, error)
}

// newWebhookSender builds a sender for policy. lookupHost and dialPinned may
// be nil to use the production resolver and dialer; tests inject both to
// reach local test servers without relaxing any address check.
func newWebhookSender(
	policy *WebhookEndpointPolicy,
	lookupHost func(ctx context.Context, host string) ([]string, error),
	dialPinned func(ctx context.Context, network, addr string) (net.Conn, error),
) *webhookSender {
	if lookupHost == nil {
		lookupHost = net.DefaultResolver.LookupHost
	}
	if dialPinned == nil {
		dialer := &net.Dialer{Timeout: webhookRequestTimeout}
		dialPinned = dialer.DialContext
	}
	s := &webhookSender{policy: policy, lookupHost: lookupHost, dialPinned: dialPinned}
	s.transport = &http.Transport{
		// No proxy: a proxy would bypass the dial-time address checks.
		Proxy:                 nil,
		DialContext:           s.dialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   webhookRequestTimeout,
		ResponseHeaderTimeout: webhookRequestTimeout,
	}
	s.client = &http.Client{
		Timeout:   webhookRequestTimeout,
		Transport: s.transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("webhook redirects are disabled")
		},
	}
	return s
}

// dialContext resolves the host once, validates every resolved address
// against the hard blocklist, the deny ranges and the admin policy, and pins
// the connection to the first address (DNS rebinding protection).
func (s *webhookSender) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	rawHost, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("webhook dial: %w", err)
	}
	port64, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port64 == 0 {
		return nil, fmt.Errorf("webhook dial: invalid port %q", portStr)
	}
	port := uint16(port64)
	host := canonicalWebhookHost(rawHost)
	if isForbiddenWebhookHostname(host) {
		return nil, fmt.Errorf("webhook host %q is not allowed", host)
	}

	var ips []string
	if _, err := netip.ParseAddr(rawHost); err == nil {
		// IP literal (zones included, so they fail the hard-block check).
		ips = []string{rawHost}
	} else {
		ips, err = s.lookupHost(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("webhook DNS resolution failed: %w", err)
		}
	}
	if len(ips) == 0 {
		return nil, errors.New("webhook DNS resolution returned no addresses")
	}

	plainHTTP, _ := ctx.Value(plainHTTPContextKey{}).(bool)
	for _, ipStr := range ips {
		addr, err := netip.ParseAddr(ipStr)
		if err != nil || isHardBlockedIP(addr) {
			return nil, fmt.Errorf("webhook URL resolves to forbidden address %s (SSRF blocked)", ipStr)
		}
		allowed := s.policy.Allows(host, port, addr)
		if isBlockedIP(ipStr) && !allowed {
			return nil, fmt.Errorf("webhook URL resolves to private address %s (SSRF blocked)", ipStr)
		}
		if plainHTTP && !allowed {
			return nil, errPlainHTTPNotAllowlisted
		}
	}

	return s.dialPinned(ctx, network, net.JoinHostPort(ips[0], portStr))
}

// send performs the POST. The error never contains the URL path or query,
// which may carry secrets.
func (s *webhookSender) send(ctx context.Context, webhookURL string, payload []byte) error {
	parsed, err := url.Parse(webhookURL)
	if err != nil {
		return errors.New("invalid webhook URL")
	}
	var plainHTTP bool
	switch parsed.Scheme {
	case "https":
	case "http":
		plainHTTP = true
	default:
		return fmt.Errorf("webhook scheme %q is not allowed", parsed.Scheme)
	}
	if parsed.User != nil {
		return errors.New("webhook URL must not contain credentials")
	}
	host := canonicalWebhookHost(parsed.Hostname())
	if host == "" {
		return errors.New("webhook URL has no host")
	}
	if isForbiddenWebhookHostname(host) {
		return fmt.Errorf("webhook host %q is not allowed", host)
	}

	ctx = context.WithValue(ctx, plainHTTPContextKey{}, plainHTTP)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsed.String(), bytes.NewReader(payload))
	if err != nil {
		return errors.New("failed to create webhook request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Skadia-Webhook/1.0")

	resp, err := s.client.Do(req)
	if err != nil {
		// url.Error embeds the full URL; keep only the underlying cause.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("webhook request to %s failed: %w", host, err)
	}
	defer resp.Body.Close()

	// Drain a bounded amount of the body to allow connection reuse.
	io.Copy(io.Discard, io.LimitReader(resp.Body, webhookMaxDrainBytes)) //nolint:errcheck

	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// defaultWebhookSender holds the process-wide sender. Its transport is shared
// by all webhook requests and replaced only by SetDefaultWebhookPolicy.
var defaultWebhookSender atomic.Pointer[webhookSender]

func init() {
	defaultWebhookSender.Store(newWebhookSender(nil, nil, nil))
}

// SetDefaultWebhookPolicy installs the admin allowlist for all subsequent
// webhook requests. It rebuilds the shared transport once; idle connections
// of the previous transport are closed. A nil policy allows nothing.
func SetDefaultWebhookPolicy(policy *WebhookEndpointPolicy) {
	old := defaultWebhookSender.Swap(newWebhookSender(policy, nil, nil))
	if old != nil {
		old.transport.CloseIdleConnections()
	}
}

// SendWebhookContext POSTs payload to webhookURL using the default policy.
// It returns an error if the URL is not allowed (SSRF protection), the
// request fails or times out, a redirect is returned, or the response status
// is >= 400.
func SendWebhookContext(ctx context.Context, webhookURL string, payload []byte) error {
	return defaultWebhookSender.Load().send(ctx, webhookURL, payload)
}

// sendWebhookWithPolicy sends one webhook with an explicit policy. It builds
// a dedicated transport and closes it afterwards; production code paths use
// SendWebhookContext and its shared transport instead.
func sendWebhookWithPolicy(ctx context.Context, webhookURL string, payload []byte, policy *WebhookEndpointPolicy) error {
	s := newWebhookSender(policy, nil, nil)
	defer s.transport.CloseIdleConnections()
	return s.send(ctx, webhookURL, payload)
}
