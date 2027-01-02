package geocoding

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

func TestValidateBaseURL_Addresses(t *testing.T) {
	const (
		open    = false
		blocked = true
	)
	want := map[string]bool{
		"public v4":        open,
		"public v4 mapped": open,
		"public v6":        open,

		"unspecified v4":  blocked,
		"this network v4": blocked,
		"unspecified v6":  blocked,

		"loopback v4":        blocked,
		"loopback v4 last":   blocked,
		"loopback v4 mapped": blocked,
		"loopback v6":        blocked,

		"link-local v4": blocked,
		"link-local v6": blocked,

		"metadata v4":           blocked,
		"metadata v4 mapped":    blocked,
		"metadata v4 container": blocked,
		"metadata v4 shared":    blocked,
		"metadata v6":           blocked,

		"private 10":         blocked,
		"private 10 mapped":  blocked,
		"private 172 first":  blocked,
		"private 172 last":   blocked,
		"private 192":        blocked,
		"unique local v6":    blocked,
		"unique local v6 fc": blocked,
		"site-local v6":      blocked,

		"shared first": blocked,
		"shared last":  blocked,

		"documentation v4 1": open,
		"documentation v4 2": open,
		"documentation v4 3": open,
		"documentation v6":   open,
		"benchmark":          open,

		"multicast v4":           blocked,
		"multicast v4 last":      blocked,
		"multicast v6 interface": blocked,
		"multicast v6 link":      blocked,
		"multicast v6 global":    blocked,
		"broadcast":              blocked,

		"protocol assignments": blocked,
		"future use":           blocked,
		"discard-only":         blocked,
		"reserved v6":          blocked,

		"nat64 public":                   open,
		"nat64 loopback":                 blocked,
		"nat64 metadata":                 blocked,
		"nat64 private":                  blocked,
		"local nat64 public":             blocked,
		"local nat64 public with subnet": blocked,
		"local nat64 private":            blocked,
		"local nat64 private at /48":     blocked,
		"6to4 public":                    open,
		"6to4 private":                   blocked,
		"siit public":                    open,
		"siit private":                   blocked,
		"v4-compatible public":           open,
		"v4-compatible private":          blocked,
		"teredo public":                  open,
		"teredo private":                 blocked,
	}
	outboundtest.Check(t, want, func(_ *testing.T, ip string) bool {
		host := ip
		if netip.MustParseAddr(ip).Is6() {
			host = "[" + ip + "]"
		}
		return ValidateBaseURL("https://"+host+"/reverse") != nil
	})
}

// useEndpointLookup makes endpointTransport resolve names with lookup and
// connect to srv in place of the checked address. The returned function lists
// the addresses it would have connected to.
func useEndpointLookup(t *testing.T, srv *httptest.Server, lookup func(host string) []string) func() []string {
	t.Helper()
	var (
		mu     sync.Mutex
		dialed []string
	)
	previous := endpointTransport
	endpointTransport = newEndpointTransport(
		func(_ context.Context, host string) ([]string, error) { return lookup(host), nil },
		func(ctx context.Context, network, address string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, address)
			mu.Unlock()
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		})
	t.Cleanup(func() {
		endpointTransport.CloseIdleConnections()
		endpointTransport = previous
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(dialed)
	}
}

func providersAt(base string) []Provider {
	return []Provider{
		&Nominatim{BaseURL: base, Timeout: 2 * time.Second},
		&Photon{BaseURL: base, Timeout: 2 * time.Second},
	}
}

func TestReverse_PublicEndpointConnectsToCheckedAddress(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	dialed := useEndpointLookup(t, srv, func(string) []string { return []string{"45.33.0.10"} })
	for _, p := range providersAt("http://geo.example/reverse") {
		if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); err != nil {
			t.Errorf("%s: %v", p.Name(), err)
		}
	}
	for _, address := range dialed() {
		if address != "45.33.0.10:80" {
			t.Errorf("dialed %s", address)
		}
	}
	if len(dialed()) == 0 {
		t.Error("the endpoint was never reached through endpointTransport")
	}
}

func TestReverse_NameWithPrivateAddress(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	dialed := useEndpointLookup(t, srv, func(string) []string { return []string{"45.33.0.10", "10.0.0.5"} })
	for _, p := range providersAt("http://geo.example/reverse") {
		if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); !errors.Is(err, ErrInvalidBaseURL) {
			t.Errorf("%s: err = %v, want ErrInvalidBaseURL", p.Name(), err)
		}
	}
	if got := dialed(); len(got) != 0 {
		t.Errorf("dialed %v", got)
	}
}

// The name is public for the first connection and private for the next one.
func TestReverse_NameThatTurnsPrivate(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	answer := "45.33.0.10"
	dialed := useEndpointLookup(t, srv, func(string) []string { return []string{answer} })
	p := &Photon{BaseURL: "http://geo.example/reverse", Timeout: 2 * time.Second}
	if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); err != nil {
		t.Fatal(err)
	}
	answer = "192.168.1.50"
	if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); !errors.Is(err, ErrInvalidBaseURL) {
		t.Errorf("err = %v, want ErrInvalidBaseURL", err)
	}
	if got := dialed(); len(got) != 1 {
		t.Errorf("dialed %v, want only the public address", got)
	}
}

func TestReverse_RedirectToPrivateAddress(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.RedirectHandler("http://10.0.0.5/reverse", http.StatusFound))
	defer srv.Close()
	dialed := useEndpointLookup(t, srv, func(string) []string { return []string{"45.33.0.10"} })
	p := &Nominatim{BaseURL: "http://geo.example/reverse", Timeout: 2 * time.Second}
	if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); !errors.Is(err, ErrInvalidBaseURL) {
		t.Errorf("err = %v, want ErrInvalidBaseURL", err)
	}
	if got := dialed(); len(got) != 1 {
		t.Errorf("dialed %v, want only the endpoint", got)
	}
}

// The address of the name is public, so only the check of the name rejects it.
func TestReverse_RedirectToLocalName(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.RedirectHandler("http://printer.local/reverse", http.StatusFound))
	defer srv.Close()
	dialed := useEndpointLookup(t, srv, func(string) []string { return []string{"45.33.0.10"} })
	p := &Photon{BaseURL: "http://geo.example/reverse", Timeout: 2 * time.Second}
	if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); !errors.Is(err, ErrInvalidBaseURL) {
		t.Errorf("err = %v, want ErrInvalidBaseURL", err)
	}
	if got := dialed(); len(got) != 1 {
		t.Errorf("dialed %v, want only the endpoint", got)
	}
}

func TestDefaultClient(t *testing.T) {
	if got := defaultClient("https://geo.example/reverse", time.Second); got.Transport != endpointTransport {
		t.Error("a user's endpoint must use endpointTransport")
	}
	if endpointTransport.Proxy != nil {
		t.Error("endpointTransport must not use an HTTP proxy")
	}
	if !endpointTransport.ForceAttemptHTTP2 {
		t.Error("endpointTransport must use HTTP/2 where the service offers it")
	}
	// The usual transport honours the HTTP proxy of the environment.
	if got := defaultClient("", 0); got.Transport != nil || got.Timeout != 5*time.Second {
		t.Errorf("client of the public default = %+v", got)
	}
}

// Errors are logged, and the address may contain a key.
func TestReverse_ErrorsDoNotRepeatTheAddress(t *testing.T) {
	withRelaxedLimiters(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()
	providers := providersAt(publicEndpoint(t, srv) + "/reverse?key=secret")
	providers = append(providers, providersAt("http://geo.example:port/reverse?key=secret")...)
	for _, p := range providers {
		if _, err := p.Reverse(t.Context(), OutsidePosition{47.1, 11.2, true}, ""); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", p.Name(), err)
		}
	}
}

// The default timeout of a request is long enough to try the next address of a
// service whose first one does not answer.
func TestEndpointTransport_NextAddressWithinTheDefaultTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var tried []time.Duration
		client := defaultClient("", 0)
		client.Transport = newEndpointTransport(
			func(context.Context, string) ([]string, error) { return []string{"45.33.0.10", "45.33.0.11"}, nil },
			func(ctx context.Context, _, _ string) (net.Conn, error) {
				tried = append(tried, time.Since(start))
				<-ctx.Done()
				return nil, ctx.Err()
			})
		_, err := client.Get("http://geo.example/reverse")
		// The transport is still dialing in its own goroutine. Wait makes its
		// writes to tried visible here.
		synctest.Wait()
		if err == nil || len(tried) != 2 || tried[1] >= client.Timeout {
			t.Errorf("err = %v, tried after %v", err, tried)
		}
		// Let the dial run into its own timeout, so that no goroutine is left.
		time.Sleep(10 * time.Second)
	})
}
