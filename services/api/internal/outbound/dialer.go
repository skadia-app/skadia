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

// Resolve resolves host once, asks check about every address and returns the
// first one. One rejected address rejects the host. An IP address as host
// needs no lookup. A nil lookup uses the system resolver.
func Resolve(ctx context.Context, lookup LookupFunc, host string, check func(netip.Addr) error) (netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr, check(addr)
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("DNS resolution failed: %w", err)
	}
	if len(ips) == 0 {
		return netip.Addr{}, errors.New("DNS resolution returned no addresses")
	}
	var first netip.Addr
	for i, ip := range ips {
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("DNS resolution returned an invalid address: %w", err)
		}
		if err := check(addr); err != nil {
			return netip.Addr{}, err
		}
		if i == 0 {
			first = addr
		}
	}
	return first, nil
}

// Dialer connects to a host only after the caller's rule has accepted every
// address the name resolves to. It connects to the checked address instead of
// the name, so a second lookup cannot lead elsewhere. Use it through Transport.
type Dialer struct {
	// CheckHost may reject a canonical host before it is resolved.
	CheckHost func(host string, port uint16) error
	// CheckAddr decides about one address of the canonical host. Required.
	CheckAddr func(ctx context.Context, host string, port uint16, addr netip.Addr) error
	// Lookup resolves names; nil uses the system resolver.
	Lookup LookupFunc
	// Timeout limits opening the connection. It does not apply to Dial.
	Timeout time.Duration
	// Dial opens the connection instead of a net.Dialer, for tests.
	Dial DialFunc
}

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
	// Keep an absolute DNS name absolute; only policy comparisons use host.
	addr, err := Resolve(ctx, d.Lookup, rawHost, func(addr netip.Addr) error {
		return d.CheckAddr(ctx, host, port, addr)
	})
	if err != nil {
		return nil, err
	}
	dial := d.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: d.Timeout}).DialContext
	}
	return dial(ctx, network, net.JoinHostPort(addr.String(), portStr))
}
