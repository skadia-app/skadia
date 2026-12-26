package mapproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"image"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
)

const testUser = "11111111-2222-4333-8444-555555555555"

var testSecrets = secretstoretest.Ring(1)

const (
	publicIP = "8.8.4.4"
	homeIP   = "192.168.1.50"
)

func pngTile(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testProxy returns a proxy whose connections all end at srv. Names resolve as
// in addresses, every other one to a public address.
func testProxy(t *testing.T, srv *httptest.Server, allowed string, addresses map[string]string) *Proxy {
	t.Helper()
	allowlist, err := ParseAllowedEndpoints(allowed)
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{
		Allowlist: allowlist,
		Secret:    []byte("test"),
		Secrets:   testSecrets,
		Lookup: func(_ context.Context, host string) ([]string, error) {
			if address, ok := addresses[host]; ok {
				return strings.Split(address, ","), nil
			}
			return []string{publicIP}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	})
	if srv != nil && srv.Certificate() != nil {
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		for _, client := range []*http.Client{p.public, p.listed} {
			client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
		}
	}
	return p
}

func layerAt(address string) *model.MapLayerFields {
	return &model.MapLayerFields{SourceKind: "raster_tiles", URLTemplate: &address, TileSize: 256, ProxyThroughBackend: true}
}

func fetch(t *testing.T, p *Proxy, scope model.MapLayerScope, address string) (*Tile, *Error) {
	t.Helper()
	return fetchLayer(t, p, scope, layerAt(address))
}

func fetchLayer(t *testing.T, p *Proxy, scope model.MapLayerScope, layer *model.MapLayerFields) (*Tile, *Error) {
	t.Helper()
	tile, err := p.Fetch(t.Context(), scope, testUser, layer, model.TileCoordinate{Z: 3, X: 4, Y: 2})
	if err == nil {
		return tile, nil
	}
	failure, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("%s: unexpected error %v", *layer.URLTemplate, err)
	}
	return nil, failure
}

func TestFetch(t *testing.T) {
	tile := pngTile(t)
	var got *http.Request
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("Set-Cookie", "a=b")
		_, _ = w.Write(tile)
	}))
	defer srv.Close()
	p := testProxy(t, srv, "", nil)

	for range 2 {
		loaded, failure := fetch(t, p, model.InstanceMapLayer, "https://tiles.example.org/{z}/{x}/{-y}.png?key=a")
		if failure != nil {
			t.Fatal(failure)
		}
		if !bytes.Equal(loaded.Image, tile) || loaded.ContentType != "image/png" || loaded.CacheControl.String() != "private, max-age=600" {
			t.Errorf("got %+v", loaded)
		}
	}
	if got.Method != http.MethodGet || got.Host != "tiles.example.org" || got.RequestURI != "/3/4/5.png?key=a" {
		t.Errorf("asked %s %s %s", got.Method, got.Host, got.RequestURI)
	}
	got.Header.Del("Accept-Encoding")
	if len(got.Header) != 2 || got.UserAgent() != "Skadia" || got.Header.Get("Accept") != "image/*" {
		t.Errorf("sent headers %v", got.Header)
	}
}

func TestFetch_Answers(t *testing.T) {
	tile := pngTile(t)
	reply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Location", "https://other.example.org/")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		code    string // "" for a tile
		image   string
	}{
		{"image", reply(200, string(tile)), "", string(tile)},
		{"empty tile", reply(204, ""), "", ""},
		{"no tile", reply(404, "x"), CodeNotFound, ""},
		{"tile gone", reply(410, "x"), CodeNotFound, ""},
		{"redirect", reply(302, ""), CodeRedirect, ""},
		{"not modified", reply(304, ""), CodeRedirect, ""},
		{"access denied", reply(403, "x"), CodeStatus, ""},
		{"too many requests", reply(429, "x"), CodeStatus, ""},
		{"server error", reply(500, "x"), CodeStatus, ""},
		{"error description", reply(200, `<?xml version="1.0"?><ServiceExceptionReport/>`), CodeNoImage, ""},
		{"SVG", reply(200, `<svg xmlns="http://www.w3.org/2000/svg"/>`), CodeNoImage, ""},
		{"SVG in XML", reply(200, `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`), CodeNoImage, ""},
		{"web page", reply(200, `<!DOCTYPE html><html>`), CodeNoImage, ""},
		{"empty tile with status 200", reply(200, ""), "", ""},
		{"largest image", reply(200, string(tile)+strings.Repeat("x", maxTileBytes-len(tile))), "", string(tile) + strings.Repeat("x", maxTileBytes-len(tile))},
		{"too large", reply(200, string(tile)+strings.Repeat("x", maxTileBytes)), CodeTooLarge, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			p := testProxy(t, srv, "tiles.example.org:80", nil)
			loaded, failure := fetch(t, p, model.InstanceMapLayer, "http://tiles.example.org/{z}/{x}/{y}.png?key=hunter2")
			if tc.code == "" {
				if failure != nil || string(loaded.Image) != tc.image {
					t.Fatalf("got %v, %v", loaded, failure)
				}
				return
			}
			if failure == nil || failure.Code != tc.code {
				t.Fatalf("got %v, want %s", failure, tc.code)
			}
			if failure.Server != "http://tiles.example.org:80" || strings.Contains(failure.Error(), "hunter2") {
				t.Errorf("server %q, error %q", failure.Server, failure)
			}
		})
	}
}

func TestImageType(t *testing.T) {
	for content, want := range map[string]string{
		"\xff\xd8\xff\xe0":             "image/jpeg",
		"RIFF\x00\x00\x00\x00WEBPVP8 ": "image/webp",
		"GIF89a":                       "image/gif",
		"\x00\x00\x00\x20ftypavif\x00\x00\x00\x00":         "image/avif",
		"\x00\x00\x00\x20ftypavis\x00\x00\x00\x00":         "image/avif",
		"\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1avif": "image/avif",
		"\x00\x00\x00\x14ftypmif1\x00\x00\x00\x00mif1avif": "", // behind the list of brands
		"\x00\x00\x00\x10ftypmif1avif":                     "", // the version number
		"\xff\xff\xff\xffftypmif1\x00\x00":                 "",
		"\x00\x00\x00\x20ftypheic\x00\x00\x00\x00":         "",
		"\x00\x00\x00\x20ftypisom\x00\x00\x00\x00":         "",
		"BM\x00\x00\x00\x00\x00\x00":                       "",
		"\x00\x00\x01\x00":                                 "",
		"%PDF-1.7":                                         "",
	} {
		if got := imageType([]byte(content)); got != want {
			t.Errorf("%q: got %q, want %q", content, got, want)
		}
	}
}

// Which server may be reached, by the same rule when a layer is saved and for
// every connection.
func TestTargets(t *testing.T) {
	tile := pngTile(t)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tile) }))
	defer plain.Close()
	secure := httptest.NewTLSServer(plain.Config.Handler)
	defer secure.Close()

	addresses := map[string]string{
		"home.example.org":      homeIP,
		"mixed.example.org":     publicIP + "," + homeIP,
		"local.example.org":     "127.0.0.1",
		"metadata.example.org":  "169.254.169.254",
		"nat64.example.org":     "64:ff9b::808:404",
		"nat64home.example.org": "64:ff9b::c0a8:132",
	}
	const (
		instance = model.InstanceMapLayer
		own      = model.OwnMapLayer
	)
	for _, tc := range []struct {
		name, allowed, address string
		scope                  model.MapLayerScope
		reached, blocked       bool
	}{
		{"public server", "", "https://tiles.example.org", instance, true, false},
		{"public server on another port", "", "https://tiles.example.org:8443", instance, true, false},
		{"public server behind NAT64", "", "https://nat64.example.org", instance, true, false},
		{"public server over http", "", "http://tiles.example.org", instance, false, false},
		{"public server over http, listed", "tiles.example.org:80", "http://tiles.example.org", instance, true, false},
		{"public server over http, other port listed", "tiles.example.org:8080", "http://tiles.example.org", instance, false, false},
		{"public server of a user", "", "https://tiles.example.org", own, false, false},
		{"public server of a user, listed", "tiles.example.org:443", "https://tiles.example.org", own, true, false},
		{"home network", "", "https://home.example.org", instance, false, false},
		{"home network, address listed", homeIP + ":443", "https://home.example.org", instance, true, false},
		{"home network, range listed", "192.168.1.0/24:8080", "http://home.example.org:8080", instance, true, false},
		{"home network, name listed", "home.example.org:8080", "http://home.example.org:8080", instance, true, false},
		{"home network by address", homeIP + ":8080", "http://" + homeIP + ":8080", instance, true, false},
		{"home network by another notation", homeIP + ":8080", "http://0xC0A80132:8080", instance, true, false},
		{"home network behind NAT64", "", "https://nat64home.example.org", instance, false, false},
		{"home network behind NAT64, listed", homeIP + ":443", "https://nat64home.example.org", instance, true, false},
		{"one of two addresses is internal", "", "https://mixed.example.org", instance, false, false},
		{"this machine, name listed", "local.example.org:443", "https://local.example.org", instance, false, true},
		{"metadata service, name listed", "metadata.example.org:80", "http://metadata.example.org", instance, false, true},
		{"localhost", "", "https://localhost", instance, false, true},
		{"container of the installation", "10.0.0.0/8:5432", "http://postgres:5432", instance, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := plain
			if strings.HasPrefix(tc.address, "https:") {
				srv = secure
			}
			p := testProxy(t, srv, tc.allowed, addresses)

			save := model.NewLayerAddress{Context: t.Context(), ProxyTarget: func(ctx context.Context, server model.TileServer) error {
				return p.CheckTarget(ctx, tc.scope, server)
			}}
			template := tc.address + "/{z}/{x}/{y}.png"
			saved := save.ProxiedURLTemplate(template)
			if (saved == nil) != tc.reached || saved != nil && !errors.Is(saved, model.ErrProxyTargetNotAllowed) {
				t.Errorf("saving: got %v, allowed %t", saved, tc.reached)
			}
			_, failure := fetch(t, p, tc.scope, template)
			if (failure == nil) != tc.reached || failure != nil && failure.Code != CodeNotAllowed && failure.Code != CodeBlocked {
				t.Errorf("loading: got %v, allowed %t", failure, tc.reached)
			}
			// An entry in the allowlist must not be suggested for what it cannot open.
			if blocked := failure != nil && failure.Code == CodeBlocked; blocked != tc.blocked || blocked != errors.Is(saved, model.ErrProxyTargetBlocked) {
				t.Errorf("blocked: got %t and %v, want %t", blocked, saved, tc.blocked)
			}
		})
	}
}

type reach string

const (
	open   reach = "open"   // public: a layer of the instance needs no entry
	listed reach = "listed" // only with an allowlist entry
	closed reach = "closed" // never
)

func TestCheckAddr_Ranges(t *testing.T) {
	want := map[string]reach{
		"public v4": open, "public v4 mapped": open, "public v6": open,
		"unspecified v4": closed, "this network v4": closed, "unspecified v6": closed,
		"loopback v4": closed, "loopback v4 last": closed, "loopback v4 mapped": closed, "loopback v6": closed,
		"link-local v4": closed, "link-local v6": closed,
		"metadata v4": closed, "metadata v4 mapped": closed, "metadata v4 container": closed, "metadata v4 shared": closed, "metadata v6": closed,
		"private 10": listed, "private 10 mapped": listed, "private 172 first": listed, "private 172 last": listed, "private 192": listed,
		"unique local v6": listed, "unique local v6 fc": listed, "site-local v6": listed,
		"shared first": listed, "shared last": listed,
		"documentation v4 1": listed, "documentation v4 2": listed, "documentation v4 3": listed, "documentation v6": listed, "benchmark": listed,
		"multicast v4": closed, "multicast v4 last": closed, "multicast v6 interface": closed, "multicast v6 link": closed, "multicast v6 global": closed, "broadcast": closed,
		"protocol assignments": listed, "future use": listed, "discard-only": listed, "reserved v6": listed,
		"nat64 public": open, "nat64 loopback": closed, "nat64 metadata": closed, "nat64 private": listed,
		"local nat64 public": closed, "local nat64 public with subnet": closed, "local nat64 private": closed, "local nat64 private at /48": closed,
		"6to4 public": open, "6to4 private": listed, "siit public": open, "siit private": listed,
		"v4-compatible public": open, "v4-compatible private": listed, "teredo public": open, "teredo private": listed,
	}
	allowlist, err := ParseAllowedEndpoints("tiles.example.org:443")
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{Allowlist: allowlist})
	outboundtest.Check(t, want, func(_ *testing.T, ip string) reach {
		addr := netip.MustParseAddr(ip)
		switch {
		case p.checkAddr("other.example.org", 443, addr, true) == nil:
			return open
		case p.checkAddr("tiles.example.org", 443, addr, false) == nil:
			return listed
		}
		return closed
	})
}

// A name that leads elsewhere the second time is checked again.
func TestFetch_ChangedLookup(t *testing.T) {
	tile := pngTile(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "close")
		_, _ = w.Write(tile)
	}))
	defer srv.Close()
	addresses := map[string]string{"tiles.example.org": publicIP}
	p := testProxy(t, srv, "", addresses)
	const address = "https://tiles.example.org/{z}/{x}/{y}.png"
	if _, failure := fetch(t, p, model.InstanceMapLayer, address); failure != nil {
		t.Fatal(failure)
	}
	addresses["tiles.example.org"] = homeIP
	if _, failure := fetch(t, p, model.InstanceMapLayer, address); failure == nil || failure.Code != CodeNotAllowed {
		t.Errorf("got %v", failure)
	}
}

// A connection opened for a layer of the instance must not carry a request that
// may not open one.
func TestFetch_ConnectionsAreNotSharedBetweenRules(t *testing.T) {
	tile := pngTile(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tile) }))
	defer srv.Close()
	p := testProxy(t, srv, "", nil)
	const address = "https://tiles.example.org/{z}/{x}/{y}.png"
	if _, failure := fetch(t, p, model.InstanceMapLayer, address); failure != nil {
		t.Fatal(failure)
	}
	if _, failure := fetch(t, p, model.OwnMapLayer, address); failure == nil || failure.Code != CodeNotAllowed {
		t.Errorf("got %v", failure)
	}
}

func TestFetch_ServerWithoutAnswerIsPaused(t *testing.T) {
	var dials atomic.Int32
	refused := errors.New("connection refused")
	allowlist, err := ParseAllowedEndpoints("nas.example.org:80")
	if err != nil {
		t.Fatal(err)
	}
	p := New(Config{
		Allowlist: allowlist,
		Lookup:    func(context.Context, string) ([]string, error) { return []string{homeIP}, nil },
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, refused
		},
	})
	now := time.Now()
	p.servers.unreachable.now = func() time.Time { return now }
	const address = "http://nas.example.org/{z}/{x}/{y}.png?key=hunter2"

	for i := range pauseAfter {
		_, failure := fetch(t, p, model.InstanceMapLayer, address)
		if failure == nil || failure.Code != CodeTimeout || !errors.Is(failure, refused) || strings.Contains(failure.Error(), "hunter2") {
			t.Fatalf("request %d: got %v", i, failure)
		}
		want := minRetryAfter
		if i == pauseAfter-1 {
			want = pauseTime
		}
		if failure.RetryAfter != want {
			t.Errorf("request %d: retry after %s, want %s", i, failure.RetryAfter, want)
		}
	}
	now = now.Add(10 * time.Second)
	if _, failure := fetch(t, p, model.InstanceMapLayer, address); failure == nil || failure.RetryAfter != pauseTime-10*time.Second {
		t.Errorf("during the pause: got %+v", failure)
	}
	if got := dials.Load(); got != pauseAfter {
		t.Errorf("%d connections during the pause, want none", got-pauseAfter)
	}
	// Afterwards one request is enough to find out.
	now = now.Add(pauseTime)
	if _, failure := fetch(t, p, model.InstanceMapLayer, address); failure == nil || failure.RetryAfter != pauseTime {
		t.Errorf("after the pause: got %+v", failure)
	}
	if got := dials.Load(); got != pauseAfter+1 {
		t.Errorf("%d connections after the pause, want 1", got-pauseAfter)
	}
}

func TestServerPool(t *testing.T) {
	p := newServerPool()
	server := model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}
	acquire := func(ctx context.Context) func(outcome) {
		t.Helper()
		release, err := p.acquire(ctx, server, "layer")
		if err != nil {
			t.Fatal(err)
		}
		return release
	}

	// An answer in between ends the row of failures.
	for _, result := range []outcome{noConnection, noConnection, answered, noConnection, noConnection, unknown, noAnswer, noAnswer} {
		acquire(t.Context())(result)
	}
	acquire(t.Context())(answered)
	if len(p.unreachable.failing) != 0 || len(p.unanswered.failing) != 0 || len(p.gate.entries) != 0 {
		t.Error("server without news is remembered")
	}

	releases := make([]func(outcome), maxConnsPerServer)
	for i := range releases {
		releases[i] = acquire(t.Context())
	}
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := p.acquire(short, server, "layer"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one request too many: got %v", err)
	}
	other := server
	other.Port = 8080
	if release, err := p.acquire(t.Context(), other, "layer"); err != nil {
		t.Errorf("another server: %v", err)
	} else {
		release(answered)
	}
	for _, release := range releases {
		release(unknown)
	}
	if len(p.gate.entries) != 0 {
		t.Errorf("%d servers remembered", len(p.gate.entries))
	}
}

func TestFetch_ClientGivesUp(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(stopped)
	}))
	defer srv.Close()
	p := testProxy(t, srv, "nas.example.org:80", nil)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	_, err := p.Fetch(ctx, model.InstanceMapLayer, testUser, layerAt("http://nas.example.org/{z}/{x}/{y}.png"), model.TileCoordinate{})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	<-stopped
	if len(p.servers.unreachable.failing) != 0 || len(p.servers.unanswered.failing) != 0 {
		t.Error("counts as a failure of the server")
	}
}

// A connection that is being opened outlives the request the client gives up.
func TestFetch_LimitsConnectionsOfAbortedRequests(t *testing.T) {
	var open, most atomic.Int32
	allowlist, err := ParseAllowedEndpoints("nas.example.org:80")
	if err != nil {
		t.Fatal(err)
	}
	hang := make(chan struct{})
	defer close(hang)
	dialing := make(chan struct{}, 100)
	p := New(Config{
		Allowlist: allowlist,
		Lookup:    func(context.Context, string) ([]string, error) { return []string{homeIP}, nil },
		Dial: func(context.Context, string, string) (net.Conn, error) {
			most.Store(max(most.Load(), open.Add(1)))
			defer open.Add(-1)
			dialing <- struct{}{}
			<-hang
			return nil, errors.New("no route")
		},
	})
	for range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		var requests sync.WaitGroup
		for range maxConnsPerServer {
			requests.Go(func() {
				_, _ = p.Fetch(ctx, model.InstanceMapLayer, testUser, layerAt("http://nas.example.org/{z}/{x}/{y}.png"), model.TileCoordinate{})
			})
		}
		select {
		case <-dialing:
		case <-time.After(50 * time.Millisecond):
		}
		time.Sleep(20 * time.Millisecond)
		cancel()
		requests.Wait()
	}
	if got := most.Load(); got > maxConnsPerServer {
		t.Errorf("%d connections at the same time, want at most %d", got, maxConnsPerServer)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// More requests than a slow server can answer in time wait for a connection in
// vain, but the server works and must not be paused.
func TestFetch_QueueIsNoFailureOfTheServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New(Config{})
		p.public = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			select {
			case <-time.After(6 * time.Second):
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: r}, nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})}
		var loaded, waited atomic.Int32
		var requests sync.WaitGroup
		for range 5 * maxConnsPerServer {
			requests.Go(func() {
				_, err := p.Fetch(t.Context(), model.InstanceMapLayer, testUser, layerAt("https://maps.example.org/{z}/{x}/{y}.png"), model.TileCoordinate{})
				failure, _ := errors.AsType[*Error](err)
				switch {
				case err == nil:
					loaded.Add(1)
				case failure != nil && failure.Code == CodeBusy && failure.RetryAfter == minRetryAfter:
					waited.Add(1)
				default:
					t.Errorf("got %v", err)
				}
			})
		}
		requests.Wait()
		// The second round starts after 6 of the 10 seconds a request waits.
		if loaded.Load() != 2*maxConnsPerServer || waited.Load() != 3*maxConnsPerServer {
			t.Errorf("%d loaded, %d waited in vain", loaded.Load(), waited.Load())
		}
		if len(p.servers.unreachable.failing) != 0 || len(p.servers.unanswered.failing) != 0 {
			t.Error("the queue counts as a failure of the server")
		}
	})
}

func TestAdmit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New(Config{})
		var all []func()
		for range maxTilesPerUser {
			done, err := p.Admit(t.Context(), "a")
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, done)
		}
		_, err := p.Admit(t.Context(), "a")
		if failure, ok := errors.AsType[*Error](err); !ok || failure.Code != CodeBusy || failure.RetryAfter == 0 {
			t.Errorf("one tile too many: got %v", err)
		}
		if done, err := p.Admit(t.Context(), "b"); err != nil {
			t.Errorf("another user: %v", err)
		} else {
			done()
		}
		gone, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := p.Admit(gone, "a"); !errors.Is(err, context.Canceled) {
			t.Errorf("client that has gone away: got %v", err)
		}
		for _, done := range all {
			done()
		}
		if len(p.users.entries) != 0 {
			t.Errorf("%d users remembered", len(p.users.entries))
		}
	})
}

// The server answers, so the pause must not hide the reason.
func TestFetch_ServerWithoutHTTPS(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	defer srv.Close()
	p := testProxy(t, srv, "", nil)
	for range pauseAfter + 1 {
		if _, failure := fetch(t, p, model.InstanceMapLayer, "https://nas.example.org/{z}/{x}/{y}.png"); failure == nil || failure.Code != CodeNoHTTPS {
			t.Fatalf("got %v", failure)
		}
	}
}

func TestFetch_UntrustedCertificate(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	p := testProxy(t, srv, "", nil)
	p.public.Transport.(*http.Transport).TLSClientConfig = nil
	for range pauseAfter + 1 {
		_, failure := fetch(t, p, model.InstanceMapLayer, "https://nas.example.org/{z}/{x}/{y}.png?key=hunter2")
		if failure == nil || failure.Code != CodeCertificate || strings.Contains(failure.Error(), "hunter2") {
			t.Fatalf("got %v", failure)
		}
	}
}

func TestFetch_RepeatedFailures(t *testing.T) {
	status := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	p := testProxy(t, srv, "a.example.org:80,b.example.org:80", nil)
	now := time.Now()
	p.failures.now = func() time.Time { return now }
	check := func(name, host string, want bool) {
		t.Helper()
		_, failure := fetch(t, p, model.InstanceMapLayer, "http://"+host+"/{z}/{x}/{y}.png")
		if failure == nil || failure.Repeated != want {
			t.Errorf("%s: got %+v, want repeated %t", name, failure, want)
		}
	}
	check("first", "a.example.org", false)
	check("again", "a.example.org", true)
	check("another server", "b.example.org", false)
	status = http.StatusInternalServerError
	check("another status", "a.example.org", false)
	now = now.Add(repeatTime)
	check("later", "a.example.org", false)
	if len(p.failures.first) != 1 {
		t.Errorf("%d failures remembered, want 1", len(p.failures.first))
	}
}

func TestCheckTarget_FailedLookup(t *testing.T) {
	p := New(Config{Lookup: func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", Server: "192.0.2.53:53"}
	}})
	err := p.CheckTarget(t.Context(), model.InstanceMapLayer, model.TileServer{Scheme: "https", Host: "gone.example.org", Port: 443})
	if !errors.Is(err, model.ErrHostResolutionFailed) || strings.Contains(err.Error(), "192.0.2.53") {
		t.Errorf("got %v", err)
	}
}

// Without an entry that can match, the answer needs no lookup.
func TestCheckTarget_UnlistedNameIsNotLookedUp(t *testing.T) {
	allowlist, err := ParseAllowedEndpoints("nas.example.org:80,192.168.1.0/24:8080")
	if err != nil {
		t.Fatal(err)
	}
	looked := false
	p := New(Config{Allowlist: allowlist, Lookup: func(context.Context, string) ([]string, error) {
		looked = true
		return nil, &net.DNSError{Err: "no such host"}
	}})
	for _, tc := range []struct {
		scope  model.MapLayerScope
		server model.TileServer
		lookup bool
	}{
		{model.OwnMapLayer, model.TileServer{Scheme: "https", Host: "tiles.example.org", Port: 443}, false},
		{model.InstanceMapLayer, model.TileServer{Scheme: "http", Host: "tiles.example.org", Port: 80}, false},
		{model.InstanceMapLayer, model.TileServer{Scheme: "https", Host: "tiles.example.org", Port: 443}, true},
		{model.OwnMapLayer, model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}, true},
		{model.OwnMapLayer, model.TileServer{Scheme: "http", Host: "other.example.org", Port: 8080}, true},
	} {
		looked = false
		want := model.ErrProxyTargetNotAllowed
		if tc.lookup {
			want = model.ErrHostResolutionFailed
		}
		if err := p.CheckTarget(t.Context(), tc.scope, tc.server); !errors.Is(err, want) || looked != tc.lookup {
			t.Errorf("%s layer from %s: got %v, looked up %t", tc.scope, tc.server, err, looked)
		}
	}
}

// Every user can choose a path on a listed server, so one that gets no answer
// must not stop the layers of others: only the layer itself is paused.
func TestFetch_LayerWithoutAnswerIsPaused(t *testing.T) {
	tile := pngTile(t)
	var broken atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/broken/") {
			broken.Add(1)
			w.Header().Set("Content-Length", "1000")
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write(tile)
	}))
	defer srv.Close()
	p := testProxy(t, srv, "nas.example.org:80", nil)
	for i := range pauseAfter + 1 {
		_, failure := fetch(t, p, model.OwnMapLayer, "http://nas.example.org/broken/{z}/{x}/{y}.png")
		if failure == nil || failure.Code != CodeTimeout || (failure.RetryAfter > minRetryAfter) != (i >= pauseAfter-1) {
			t.Fatalf("request %d: got %+v", i, failure)
		}
		if _, failure := fetch(t, p, model.InstanceMapLayer, "http://nas.example.org/{z}/{x}/{y}.png"); failure != nil {
			t.Errorf("another layer of the server: %v", failure)
		}
	}
	if got := broken.Load(); got != pauseAfter {
		t.Errorf("%d requests for the broken layer, want %d", got, pauseAfter)
	}
}

// A server that is switched off closes no connections. Requests on those kept
// from before must not end the pause that new ones have started.
func TestServerPool_NoAnswerKeepsThePause(t *testing.T) {
	p := newServerPool()
	server := model.TileServer{Scheme: "http", Host: "nas.example.org", Port: 80}
	releases := make([]func(outcome), pauseAfter+1)
	for i := range releases {
		var err error
		if releases[i], err = p.acquire(t.Context(), server, "layer"); err != nil {
			t.Fatal(err)
		}
	}
	for _, release := range releases[:pauseAfter] {
		release(noConnection)
	}
	releases[pauseAfter](noAnswer)
	if _, err := p.acquire(t.Context(), server, "layer"); err == nil {
		t.Error("the pause has ended")
	}
}

func TestPauses_ForgetsOldFailures(t *testing.T) {
	p := newPauses[string]()
	now := time.Now()
	p.now = func() time.Time { return now }
	for range pauseAfter - 1 {
		p.failed("old")
	}
	now = now.Add(forgetTime)
	p.failed("new")
	if len(p.failing) != 1 {
		t.Errorf("%d remembered, want 1", len(p.failing))
	}
	p.failed("old")
	if rest := p.rest("old"); rest != 0 {
		t.Errorf("paused for %s after failures long ago", rest)
	}
}

// A kept connection that turns out to be closed is no answer: the transport
// opens another one, and whether that works is what counts.
func TestLoad_ClosedConnection(t *testing.T) {
	refused := errors.New("connection refused")
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		trace := httptrace.ContextClientTrace(r.Context())
		trace.GetConn("nas.example.org:80")
		trace.GotConn(httptrace.GotConnInfo{Reused: true})
		trace.GetConn("nas.example.org:80")
		return nil, refused
	})}
	if _, err := load(t.Context(), client, tileRequest{address: "http://nas.example.org/1/0/0.png"}); !errors.Is(err, errNoConnection) || !errors.Is(err, refused) {
		t.Errorf("got %v", err)
	}
}

func TestParseAllowedEndpoints(t *testing.T) {
	for _, raw := range []string{"", "nas.lan:8080, 192.168.1.50:8080,10.0.0.0/24:80,[fd12::5]:443"} {
		if _, err := ParseAllowedEndpoints(raw); err != nil {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"nas.lan", "localhost:80", "postgres:5432", "martin:3000", "127.0.0.1:80", "169.254.169.254:80",
		"169.254.0.0/16:80", "[::1]:80", "[fe80::1]:80", "[64:ff9b::a00:1]:80", "0.0.0.0/0:80", "*.lan:80",
	} {
		if _, err := ParseAllowedEndpoints(raw); err == nil || !strings.Contains(err.Error(), AllowedEndpointsVariable) {
			t.Errorf("%q: got %v", raw, err)
		}
	}
}
