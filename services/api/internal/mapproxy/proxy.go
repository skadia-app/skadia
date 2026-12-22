// Package mapproxy is about map tiles the browser cannot load itself: from
// servers without CORS headers, over plain http and in the home network.
//
// Which servers they may come from is decided by Proxy.CheckTarget.
package mapproxy

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
)

// AllowedEndpointsVariable is the environment variable with the allowlist.
const AllowedEndpointsVariable = "MAP_PROXY_ALLOWED_ENDPOINTS"

const (
	// never can never be reached, whatever the allowlist says.
	never = outbound.Invalid | outbound.Unspecified | outbound.Loopback |
		outbound.LinkLocal | outbound.Metadata | outbound.Multicast
	// neverListed cannot be part of an allowlist entry. An address that carries
	// an IPv4 address is judged by that one.
	neverListed = never | outbound.Transition | outbound.Teredo
)

// ParseAllowedEndpoints parses the value of MAP_PROXY_ALLOWED_ENDPOINTS: the
// servers the proxy may load tiles from although they are internal, use plain
// http or were entered by a user. See outbound.Allowlist for the syntax.
func ParseAllowedEndpoints(raw string) (*outbound.Allowlist, error) {
	return outbound.ParseAllowlist(raw, outbound.AllowlistRules{
		Variable:      AllowedEndpointsVariable,
		Never:         neverListed,
		ForbiddenHost: outbound.IsInternalName,
	})
}

// Config sets up a Proxy.
type Config struct {
	// Allowlist comes from ParseAllowedEndpoints; nil allows no server that
	// needs an entry.
	Allowlist *outbound.Allowlist
	// Lookup replaces the resolver, for tests.
	Lookup outbound.LookupFunc
}

// Proxy knows the servers tiles may be loaded from.
type Proxy struct {
	allowlist *outbound.Allowlist
	lookup    outbound.LookupFunc
}

// New returns a proxy.
func New(cfg Config) *Proxy {
	return &Proxy{allowlist: cfg.Allowlist, lookup: cfg.Lookup}
}

// publicAllowed reports whether a layer may load from any public server without
// an allowlist entry: an administrator has entered it, and nobody on the way
// can read or change the tiles.
func publicAllowed(scope model.MapLayerScope, server model.TileServer) bool {
	return scope == model.InstanceMapLayer && server.Scheme == "https"
}

// CheckTarget looks the server up and reports whether a layer of the scope may
// load from it: nil, model.ErrProxyTargetNotAllowed, model.ErrProxyTargetBlocked
// or model.ErrHostResolutionFailed.
func (p *Proxy) CheckTarget(ctx context.Context, scope model.MapLayerScope, server model.TileServer) error {
	public := publicAllowed(scope, server)
	if err := p.checkHost(server.Host, server.Port, public); err != nil {
		return err
	}
	_, err := outbound.Resolve(ctx, p.lookup, server.Host, func(addr netip.Addr) error {
		return p.checkAddr(server.Host, server.Port, addr, public)
	})
	if err != nil && !errors.Is(err, model.ErrProxyTargetNotAllowed) {
		// The message of the resolver may name its address.
		return model.ErrHostResolutionFailed
	}
	return err
}

// checkHost judges a host before it is looked up. A name that no allowlist entry
// can match is refused here, so neither an import without DNS has to look it up
// nor does the answer tell whether an internal name exists. An entry for an
// address or a network can match every name.
func (p *Proxy) checkHost(host string, port uint16, publicAllowed bool) error {
	if outbound.IsInternalName(host) {
		return fmt.Errorf("%w: host %q", model.ErrProxyTargetBlocked, host)
	}
	if _, err := netip.ParseAddr(host); err != nil && !publicAllowed && !p.allowlist.MayAllow(host, port) {
		return notAllowed(host)
	}
	return nil
}

func (p *Proxy) checkAddr(host string, port uint16, addr netip.Addr, publicAllowed bool) error {
	if never.MayReach(addr) {
		return fmt.Errorf("%w: host %q", model.ErrProxyTargetBlocked, host)
	}
	targets := []netip.Addr{addr}
	if embedded := outbound.EmbeddedIPv4(addr); len(embedded) > 0 {
		targets = embedded
	}
	for _, target := range targets {
		if publicAllowed && outbound.Public.Contain(target) || p.allowlist.Allows(host, port, target) {
			continue
		}
		return notAllowed(host)
	}
	return nil
}

func notAllowed(host string) error {
	return fmt.Errorf("%w: host %q", model.ErrProxyTargetNotAllowed, host)
}
