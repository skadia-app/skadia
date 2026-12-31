package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// LookupFunc resolves a host name to IP addresses.
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// DialFunc connects to an "ip:port" address.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Resolve resolves host once, asks check about every address and returns them
// in the order of the resolver, at least one. One rejected address rejects the
// host. An IP address as host needs no lookup. A nil lookup uses the system
// resolver.
func Resolve(ctx context.Context, lookup LookupFunc, host string, check func(netip.Addr) error) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := check(addr); err != nil {
			return nil, err
		}
		return []netip.Addr{addr}, nil
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("DNS resolution failed: %w", err)
	}
	if len(ips) == 0 {
		return nil, errors.New("DNS resolution returned no addresses")
	}
	addrs := make([]netip.Addr, len(ips))
	for i, ip := range ips {
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return nil, fmt.Errorf("DNS resolution returned an invalid address: %w", err)
		}
		if err := check(addr); err != nil {
			return nil, err
		}
		addrs[i] = addr
	}
	return addrs, nil
}

// Dialer connects to a host only after the caller's rule has accepted every
// address the name resolves to. It connects to a checked address instead of
// the name, so a second lookup cannot lead elsewhere. If one does not answer,
// it tries the next. Use it through Transport.
type Dialer struct {
	// CheckHost may reject a canonical host before it is resolved.
	CheckHost func(host string, port uint16) error
	// CheckAddr decides about one address of the canonical host. Required.
	CheckAddr func(ctx context.Context, host string, port uint16, addr netip.Addr) error
	// Lookup resolves names; nil uses the system resolver.
	Lookup LookupFunc
	// Timeout limits the lookup and opening the connection, for all addresses
	// together; every address but the last gets at most dialWait. Without it, a slow name server can hold up a lookup longer than
	// the timeout of the HTTP client, which does not reach this far.
	Timeout time.Duration
	// Dial opens the connection instead of DefaultDial, for tests.
	Dial DialFunc
}

// DefaultDial opens the connections of every Dialer without a Dial of its
// own. Only tests that run the whole server replace it.
var DefaultDial DialFunc = new(net.Dialer).DialContext

// Transport returns a transport that opens all its connections through the
// dialer. It ignores the HTTP proxy of the environment, which would resolve
// the name itself. The caller may set further limits, but no Proxy.
func (d *Dialer) Transport() *http.Transport {
	return &http.Transport{
		DialContext:         d.DialContext,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
}

// DialContext has the signature of http.Transport.DialContext.
func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	rawHost, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if d.CheckAddr == nil {
		return nil, errors.New("outbound: Dialer without CheckAddr")
	}
	port, err := parsePort(portStr)
	if err != nil {
		return nil, err
	}
	host := CanonicalHost(rawHost)
	if d.CheckHost != nil {
		if err := d.CheckHost(host, port); err != nil {
			return nil, err
		}
	}
	if d.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.Timeout)
		defer cancel()
	}
	// Keep an absolute DNS name absolute; only policy comparisons use host.
	addrs, err := Resolve(ctx, d.Lookup, rawHost, func(addr netip.Addr) error {
		return d.CheckAddr(ctx, host, port, addr)
	})
	if err != nil {
		return nil, err
	}
	return d.dialFirst(ctx, network, addrs, portStr)
}

// dialWait is how long an address may take to answer while there are others.
// It is short, because the client that waits for the connection often has a
// timeout of a few seconds of its own, which the dialer does not know.
const dialWait = 2 * time.Second

// dialFirst connects to the first of addrs that answers. If all fail, it
// returns the first error.
func (d *Dialer) dialFirst(ctx context.Context, network string, addrs []netip.Addr, port string) (net.Conn, error) {
	dial := d.Dial
	if dial == nil {
		dial = DefaultDial
	}
	var firstErr error
	for i, addr := range addrs {
		dialCtx, cancel := ctx, context.CancelFunc(func() {})
		if i < len(addrs)-1 {
			dialCtx, cancel = context.WithTimeout(ctx, dialWait)
		}
		conn, err := dial(dialCtx, network, net.JoinHostPort(addr.String(), port))
		cancel()
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}
