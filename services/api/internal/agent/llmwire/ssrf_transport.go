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
		Transport: ssrfProtectedTransport(policy, nil),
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
		Transport: ssrfProtectedTransport(nil, allowed),
	}
}

func ssrfProtectedTransport(policy *model.LLMEndpointPolicy, explicitTestAllowlist map[string]bool) *http.Transport {
	transport := policy.Dialer().Transport()
	transport.IdleConnTimeout = 30 * time.Second
	checked := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if len(explicitTestAllowlist) > 0 {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			normHost := model.NormalizeLLMHostname(host)
			key := net.JoinHostPort(normHost, strings.TrimSpace(port))
			if explicitTestAllowlist[key] || explicitTestAllowlist[normHost+":"+strings.TrimSpace(port)] {
				return new(net.Dialer).DialContext(ctx, network, addr)
			}
		}
		return checked(ctx, network, addr)
	}
	return transport
}

func isBlockedLLMIP(ipStr string) bool {
	return model.IsBlockedLLMIPString(ipStr)
}
