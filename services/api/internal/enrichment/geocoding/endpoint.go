package geocoding

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// endpointBlocked holds the classes a user's endpoint must not lead to.
// Transition addresses count as the IPv4 address inside them, so that
// instances behind NAT64 can still use an endpoint of their own choice.
// Documentation and benchmark addresses lead to no real server.
const endpointBlocked = ^(outbound.Public | outbound.Documentation | outbound.Benchmark)

// checkEndpointHost rejects names of the local machine and network.
func checkEndpointHost(host string) error {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("%w: host %q is a local/loopback name", ErrInvalidBaseURL, host)
	}
	return nil
}

func checkEndpointAddr(addr netip.Addr) error {
	if endpointBlocked.MayReach(addr) {
		return fmt.Errorf("%w: address %s is in a private/reserved IP range", ErrInvalidBaseURL, addr)
	}
	return nil
}

// endpointTransport serves the endpoints users configured. It checks every
// connection, also after a redirect. It uses no HTTP proxy, because the proxy
// would resolve the name and the address could not be checked.
var endpointTransport = newEndpointTransport(nil, nil)

// newEndpointTransport builds the transport. Tests replace lookup and dial;
// nil uses the system's.
func newEndpointTransport(lookup outbound.LookupFunc, dial outbound.DialFunc) *http.Transport {
	dialer := &outbound.Dialer{
		CheckHost: func(host string, _ uint16) error { return checkEndpointHost(host) },
		CheckAddr: func(_ context.Context, _ string, _ uint16, addr netip.Addr) error { return checkEndpointAddr(addr) },
		Lookup:    lookup,
		Timeout:   10 * time.Second,
		Dial:      dial,
	}
	transport := dialer.Transport()
	transport.ForceAttemptHTTP2 = true
	transport.MaxIdleConns = 32
	return transport
}

// defaultClient returns the client of a provider without its own: the
// checked transport for a user's endpoint, the usual one for the public
// default.
func defaultClient(baseURL string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	if baseURL != "" {
		client.Transport = endpointTransport
	}
	return client
}
