package model

import (
	"context"
	"errors"
	"net"
	"time"
)

// layerLookupBudget is the time one LayerAddressChecker may spend on lookups,
// so slow answers cannot hold up a run over many layers.
const layerLookupBudget = 30 * time.Second

// errDNSUnavailable stands for the lookups a LayerAddressChecker skips
// after DNS turned out to be unavailable.
var errDNSUnavailable = errors.New("DNS unavailable or too slow")

// LayerAddressChecker validates the addresses of many map layers in one run,
// such as an account import, like ValidateURLTemplate and ValidateStyleURL
// with blockPrivateIPs=true. For layers the browser loads, it looks each host up
// once within its context and reuses the result. Once a lookup shows that DNS is
// unavailable (a timeout or a server failure, not an unknown name), it looks up
// no further hosts: they fail with ErrHostResolutionFailed right away, so a run
// without DNS does not wait for every layer. The same applies once all lookups
// together took layerLookupBudget. Not safe for concurrent use.
type LayerAddressChecker struct {
	// ProxyTarget decides about the servers of layers that are loaded through
	// the Skadia server.
	ProxyTarget ProxyTargetCheck

	ctx            context.Context
	lookup         HostLookup
	results        map[string]error
	dnsUnavailable bool
	lookupTime     time.Duration
}

// NewLayerAddressChecker returns a checker that resolves hosts with lookup
// (nil: the system resolver) within ctx.
func NewLayerAddressChecker(ctx context.Context, lookup HostLookup) *LayerAddressChecker {
	return &LayerAddressChecker{ctx: ctx, lookup: lookup, results: map[string]error{}}
}

// URLTemplate validates a url_template like ValidateURLTemplate, but
// also accepts the older form of a layer saved by an earlier version.
func (c *LayerAddressChecker) URLTemplate(tpl string) error {
	return validateImportedURLTemplate(tpl, c.checkHost)
}

// ProxiedURLTemplate validates the url_template of a layer that is loaded
// through the Skadia server, like NewLayerAddress. Its lookups count towards
// the same time; without any left, only names fail.
func (c *LayerAddressChecker) ProxiedURLTemplate(tpl string) error {
	limit := min(addressLookupTimeout, layerLookupBudget-c.lookupTime)
	if c.dnsUnavailable {
		limit = 0
	}
	ctx, cancel := context.WithTimeout(c.ctx, limit)
	defer cancel()
	started := time.Now()
	err := validateProxiedURLTemplate(ctx, tpl, c.ProxyTarget)
	c.lookupTime += time.Since(started)
	c.dnsUnavailable = c.dnsUnavailable || errors.Is(ctx.Err(), context.DeadlineExceeded)
	return err
}

// StyleURL validates a style_url like ValidateStyleURL.
func (c *LayerAddressChecker) StyleURL(s string) error {
	return validateStyleURL(s, c.checkHost)
}

func (c *LayerAddressChecker) checkHost(host string) error {
	if err := blockPrivateHostLiteral(host); err != nil {
		return err
	}
	name := lookupName(host)
	if name == "" {
		return nil
	}
	if err, ok := c.results[name]; ok {
		return err
	}
	var err error
	if c.dnsUnavailable {
		err = &hostResolutionError{err: errDNSUnavailable}
	} else {
		started := time.Now()
		err = blockResolvedHost(c.ctx, name, c.lookup)
		c.lookupTime += time.Since(started)
		c.dnsUnavailable = dnsUnavailable(err) || c.lookupTime >= layerLookupBudget
	}
	c.results[name] = err
	return err
}

// dnsUnavailable reports whether a lookup failed because no DNS answer could
// be obtained, as opposed to the name not existing.
func dnsUnavailable(err error) bool {
	if !errors.Is(err, ErrHostResolutionFailed) {
		return false
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		return dnsErr.IsTimeout || (dnsErr.IsTemporary && !dnsErr.IsNotFound)
	}
	return errors.Is(err, context.DeadlineExceeded)
}
