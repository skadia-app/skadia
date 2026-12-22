package automation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

const (
	webhookRequestTimeout = 5 * time.Second
	webhookMaxDrainBytes  = 1 << 20
)

// errPlainHTTPNotAllowlisted is returned when a plain-HTTP webhook resolves to
// at least one address that is not covered by the admin allowlist.
var errPlainHTTPNotAllowlisted = errors.New("plain HTTP webhooks require an allowlisted endpoint")

// webhookNever can never be reached by a webhook, whatever the allowlist says.
const webhookNever = outbound.Invalid | outbound.Unspecified | outbound.Loopback |
	outbound.LinkLocal | outbound.Metadata | outbound.Multicast | outbound.Transition

// webhookServiceHostnames are compose/service names of the Skadia stack.
// Webhooks must never target them, even when an admin lists them.
var webhookServiceHostnames = map[string]struct{}{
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

// isForbiddenWebhookHostname reports whether a canonical hostname must never
// be used as a webhook target: localhost names and internal service names.
func isForbiddenWebhookHostname(canonicalHost string) bool {
	if canonicalHost == "localhost" || strings.HasSuffix(canonicalHost, ".localhost") {
		return true
	}
	_, internal := webhookServiceHostnames[canonicalHost]
	return internal
}

// ParseWebhookEndpointPolicy parses the WEBHOOK_ALLOWED_ENDPOINTS value: targets
// that the address checks would otherwise reject (private networks, plain-HTTP
// endpoints). See outbound.Allowlist for the syntax.
func ParseWebhookEndpointPolicy(raw string) (*outbound.Allowlist, error) {
	return outbound.ParseAllowlist(raw, outbound.AllowlistRules{
		Variable:      "WEBHOOK_ALLOWED_ENDPOINTS",
		Never:         webhookNever,
		ForbiddenHost: isForbiddenWebhookHostname,
	})
}

// plainHTTPContextKey marks requests whose URL scheme is http so the dialer
// can enforce the allowlist requirement after DNS resolution.
type plainHTTPContextKey struct{}

// webhookSender owns one shared transport bound to one policy. It is rebuilt
// only when the policy changes, never per request.
type webhookSender struct {
	policy    *outbound.Allowlist
	transport *http.Transport
	client    *http.Client
}

// newWebhookSender builds a sender for policy. lookup and dial may be nil
// to use the production resolver and dialer; tests inject both to reach local
// test servers without relaxing any address check.
func newWebhookSender(policy *outbound.Allowlist, lookup outbound.LookupFunc, dial outbound.DialFunc) *webhookSender {
	s := &webhookSender{policy: policy}
	dialer := &outbound.Dialer{
		CheckHost: func(host string, _ uint16) error { return checkWebhookHost(host) },
		CheckAddr: s.checkAddr,
		Lookup:    lookup,
		Timeout:   webhookRequestTimeout,
		Dial:      dial,
	}
	s.transport = dialer.Transport()
	s.transport.ForceAttemptHTTP2 = true
	s.transport.MaxIdleConns = 32
	s.transport.TLSHandshakeTimeout = webhookRequestTimeout
	s.transport.ResponseHeaderTimeout = webhookRequestTimeout
	s.client = &http.Client{
		Timeout:   webhookRequestTimeout,
		Transport: s.transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("webhook redirects are disabled")
		},
	}
	return s
}

func checkWebhookHost(host string) error {
	if isForbiddenWebhookHostname(host) {
		return fmt.Errorf("webhook host %q is not allowed", host)
	}
	return nil
}

// checkAddr accepts public addresses over HTTPS and allowlisted endpoints
// over both schemes.
func (s *webhookSender) checkAddr(ctx context.Context, host string, port uint16, addr netip.Addr) error {
	if webhookNever.Contain(addr) {
		return fmt.Errorf("webhook URL resolves to forbidden address %s (SSRF blocked)", addr)
	}
	if s.policy.Allows(host, port, addr) {
		return nil
	}
	if !outbound.Public.Contain(addr) {
		return fmt.Errorf("webhook URL resolves to private address %s (SSRF blocked)", addr)
	}
	if plainHTTP, _ := ctx.Value(plainHTTPContextKey{}).(bool); plainHTTP {
		return errPlainHTTPNotAllowlisted
	}
	return nil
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
	host := outbound.CanonicalHost(parsed.Hostname())
	if host == "" {
		return errors.New("webhook URL has no host")
	}
	if err := checkWebhookHost(host); err != nil {
		return err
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
func SetDefaultWebhookPolicy(policy *outbound.Allowlist) {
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
func sendWebhookWithPolicy(ctx context.Context, webhookURL string, payload []byte, policy *outbound.Allowlist) error {
	s := newWebhookSender(policy, nil, nil)
	defer s.transport.CloseIdleConnections()
	return s.send(ctx, webhookURL, payload)
}
