package llmwire

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// NewSSRFProtectedHTTPClientWithPolicy returns an HTTP client that enforces the
// unified LLMEndpointPolicy on every outbound TCP dial and never follows HTTP
// redirects. Passing nil applies the strict built-in defaults.
func NewSSRFProtectedHTTPClientWithPolicy(timeout time.Duration, policy *model.LLMEndpointPolicy) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext:         ssrfProtectedDialContextWithPolicy(policy, nil),
			IdleConnTimeout:     30 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
}

// NewSSRFProtectedHTTPClient preserves the legacy allowlist-slice helper used
// by unit tests (explicitly allowing exact host:port entries for httptest
// servers when allowlist is non-nil, or strict defaults when nil).
func NewSSRFProtectedHTTPClient(timeout time.Duration, allowlist []string) *http.Client {
	if allowlist == nil {
		return NewSSRFProtectedHTTPClientWithPolicy(timeout, nil)
	}
	allowed := make(map[string]bool, len(allowlist))
	for _, addr := range allowlist {
		allowed[strings.ToLower(strings.TrimSpace(addr))] = true
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext:         ssrfProtectedDialContextWithPolicy(nil, allowed),
			IdleConnTimeout:     30 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
}

func ssrfProtectedDialContextWithPolicy(
	policy *model.LLMEndpointPolicy,
	explicitTestAllowlist map[string]bool,
) func(context.Context, string, string) (net.Conn, error) {
	var dialer net.Dialer
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if len(explicitTestAllowlist) > 0 {
			normHost := model.NormalizeLLMHostname(host)
			key := net.JoinHostPort(normHost, strings.TrimSpace(port))
			if explicitTestAllowlist[key] || explicitTestAllowlist[normHost+":"+strings.TrimSpace(port)] {
				return dialer.DialContext(ctx, network, addr)
			}
		}
		dialIP, err := policy.EvaluateDial(ctx, host, port, net.DefaultResolver.LookupHost)
		if err != nil {
			return nil, err
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(dialIP, port))
	}
}

func isBlockedLLMIP(ipStr string) bool {
	return model.IsBlockedLLMIPString(ipStr)
}
