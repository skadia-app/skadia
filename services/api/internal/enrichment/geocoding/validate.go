package geocoding

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// ErrInvalidBaseURL is returned by ValidateBaseURL when the configured
// provider URL is rejected as unsafe.
//
// Handler/UI code may inspect this via errors.Is to surface a user-friendly
// error; admin-level log messages should include the wrapped detail for
// diagnostics.
var ErrInvalidBaseURL = errors.New("invalid geocoding base URL")

// ValidateBaseURL checks the endpoint a user configured: scheme http or
// https and a host that endpointTransport would connect to. It sees only
// what the URL says, so it rejects names of the local network and addresses
// written as numbers; where any other name leads is checked on connecting.
//
// There is deliberately no exception for private addresses: a user may not
// send the instance's requests into its own network. The endpoint of the
// instance operator is checked by ValidateOperatorURL instead.
func ValidateBaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		// Empty is fine — provider falls back to its public default.
		return nil
	}
	u, err := parseEndpointURL(raw)
	if err != nil {
		return err
	}
	host := outbound.CanonicalHost(u.Hostname())
	if err := checkEndpointHost(host); err != nil {
		return err
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return checkEndpointAddr(addr)
	}
	return nil
}

// ValidateOperatorURL checks an endpoint URL the instance operator
// configured (an environment variable, never a user setting): scheme http
// or https and a host. Unlike ValidateBaseURL it accepts private and
// loopback addresses, since an operator may run the service next to the
// instance; users cannot point it anywhere.
func ValidateOperatorURL(raw string) error {
	_, err := parseEndpointURL(raw)
	return err
}

func parseEndpointURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBaseURL, outbound.WithoutURL(err))
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: scheme %q not allowed (only http, https)", ErrInvalidBaseURL, u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("%w: host is empty", ErrInvalidBaseURL)
	}
	return u, nil
}
