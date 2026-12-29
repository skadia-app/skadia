package testdb

import (
	"context"
	"fmt"
	"net"
	"net/http"
)

// Tests must not depend on services outside this machine. An import asks for
// the weather of every activity with a position, and a test that does not
// replace that lookup waited for the real service. The default transport
// therefore only connects to this machine in every test that uses this
// package. Other addresses fail at once, before the name is resolved. A test
// that needs one, such as a measurement run, brings its own transport.
func init() {
	transport := http.DefaultTransport.(*http.Transport)
	transport.Proxy = nil // a local proxy would pass the requests on
	transport.DialContext = localOnly(transport.DialContext)
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

func localOnly(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("testdb: tests must not connect to %s, replace the client or use a local server", addr)
		}
		return dial(ctx, network, addr)
	}
}
