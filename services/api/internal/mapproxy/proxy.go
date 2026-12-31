// Package mapproxy loads map tiles for layers the browser cannot load itself:
// from servers without CORS headers, over plain http and in the home network.
//
// Which servers it may reach is decided by Proxy.CheckTarget, when a layer is
// saved and again for every connection.
package mapproxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/gate"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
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
	// Secret keys the version of the tiles, see Proxy.Version. All API
	// processes need the same.
	Secret []byte
	// Secrets decrypts the keys of the layers.
	Secrets *secretstore.Ring
	// Lookup and Dial replace the resolver and the network, for tests.
	Lookup outbound.LookupFunc
	Dial   outbound.DialFunc
}

// Proxy loads tiles. It keeps no tiles, so several API processes can run side
// by side; which servers cannot be reached is known to each process on its own.
type Proxy struct {
	allowlist  *outbound.Allowlist
	lookup     outbound.LookupFunc
	versionKey []byte
	secrets    *secretstore.Ring
	users      *gate.Gate[string]
	servers    *serverPool
	failures   *failureLog
	// A connection is reused without checking its address again, so requests
	// under different rules must not share any.
	public, listed *http.Client
}

// New returns a proxy.
func New(cfg Config) *Proxy {
	p := &Proxy{
		allowlist:  cfg.Allowlist,
		lookup:     cfg.Lookup,
		versionKey: versionKey(cfg.Secret),
		secrets:    cfg.Secrets,
		users:      gate.New[string](maxTilesPerUser, gate.Unlimited),
		servers:    newServerPool(),
		failures:   newFailureLog(),
	}
	p.public = p.newClient(cfg.Dial, true)
	p.listed = p.newClient(cfg.Dial, false)
	return p
}

func (p *Proxy) newClient(dial outbound.DialFunc, publicAllowed bool) *http.Client {
	dialer := &outbound.Dialer{
		CheckHost: func(host string, port uint16) error { return p.checkHost(host, port, publicAllowed) },
		CheckAddr: func(_ context.Context, host string, port uint16, addr netip.Addr) error {
			return p.checkAddr(host, port, addr, publicAllowed)
		},
		Lookup:  p.lookup,
		Timeout: connectTimeout,
		Dial:    dial,
	}
	transport := dialer.Transport()
	transport.TLSHandshakeTimeout = connectTimeout
	transport.MaxIdleConnsPerHost = maxConnsPerServer
	// A connection that is being opened outlives a request the client gives up,
	// so the limit of serverPool alone would not hold.
	transport.MaxConnsPerHost = maxConnsPerServer
	return &http.Client{
		Transport: transport,
		// A redirect could lead anywhere, and the address of the layer is wrong.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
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

// TargetCheck is CheckTarget for the layers of one scope.
func (p *Proxy) TargetCheck(scope model.MapLayerScope) model.ProxyTargetCheck {
	return func(ctx context.Context, server model.TileServer) error { return p.CheckTarget(ctx, scope, server) }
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

const (
	// connectTimeout limits the lookup and opening a connection, and once more
	// the TLS handshake.
	connectTimeout = 5 * time.Second
	// waitTimeout limits waiting for a free connection. That time says nothing
	// about the server, so it is not part of requestTimeout.
	waitTimeout = 10 * time.Second
	// requestTimeout limits the request to the server.
	requestTimeout = 20 * time.Second
	maxTileBytes   = 5 << 20
	// maxTilesPerUser is how many tiles a user can load at the same time. A map
	// asks for up to 16; the limit keeps one user from filling the queue of a
	// server and the memory with images on their way.
	maxTilesPerUser = 32
)
