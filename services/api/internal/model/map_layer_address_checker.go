package model

import (
	"context"
	"errors"
	"net"
	"strings"
)

// errDNSUnavailable stands for the lookups a LayerAddressChecker skips
// after DNS turned out to be unavailable.
var errDNSUnavailable = errors.New("DNS unavailable")

// LayerAddressChecker validates the addresses of many map layers in one run,
// such as an account import, like ValidateURLTemplate and ValidateStyleURL
// with blockPrivateIPs=true. It looks each host up once within its context
// and reuses the result. Once a lookup shows that DNS is unavailable (a
// timeout or a server failure, not an unknown name), it looks up no further
// hosts: they fail with ErrHostResolutionFailed right away, so a run without
// DNS does not wait for every layer. Not safe for concurrent use.
type LayerAddressChecker struct {
	ctx            context.Context
	lookup         HostLookup
	results        map[string]error
	dnsUnavailable bool
}

// NewLayerAddressChecker returns a checker that resolves hosts with lookup
// (nil: the system resolver) within ctx.
func NewLayerAddressChecker(ctx context.Context, lookup HostLookup) *LayerAddressChecker {
	return &LayerAddressChecker{ctx: ctx, lookup: lookup, results: map[string]error{}}
}

// URLTemplate validates a url_template like ValidateURLTemplate(tpl, true).
func (c *LayerAddressChecker) URLTemplate(tpl string) error {
	return validateURLTemplate(tpl, c.checkHost, true)
}

// StyleURL validates a style_url like ValidateStyleURL(s, true).
func (c *LayerAddressChecker) StyleURL(s string) error {
	return validateStyleURL(s, c.checkHost, true)
}

func (c *LayerAddressChecker) checkHost(host string) error {
	if err := blockPrivateHostLiteral(host); err != nil {
		return err
	}
	if host == "" || net.ParseIP(strings.Trim(host, "[]")) != nil {
		return nil
	}
	key := strings.ToLower(host)
	if err, ok := c.results[key]; ok {
		return err
	}
	var err error
	if c.dnsUnavailable {
		err = &hostResolutionError{err: errDNSUnavailable}
	} else {
		err = blockResolvedHost(c.ctx, host, c.lookup)
		c.dnsUnavailable = dnsUnavailable(err)
	}
	c.results[key] = err
	return err
}

// dnsUnavailable reports whether a lookup failed because no DNS answer could
// be obtained, as opposed to the name not existing.
func dnsUnavailable(err error) bool {
	if !errors.Is(err, ErrHostResolutionFailed) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsTimeout || (dnsErr.IsTemporary && !dnsErr.IsNotFound)
	}
	return errors.Is(err, context.DeadlineExceeded)
}
