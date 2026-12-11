package httpfetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newTLS starts a TLS test server and a client that trusts it and allows
// the server's host and port only.
func newTLS(t *testing.T, h http.Handler, opts Options) (*httptest.Server, *Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	opts.TLSConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig
	if opts.AllowedHosts == nil {
		opts.AllowedHosts = []string{HostOf(srv.URL)}
	}
	return srv, New(opts)
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

// chain redirects /r/<n> → /r/<n-1> … /r/0 → "done".
func chainHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if n == 0 {
			_, _ = io.WriteString(w, "done")
			return
		}
		http.Redirect(w, r, "/r/"+strconv.Itoa(n-1), http.StatusFound)
	})
}

func TestFollowsAtMostFiveRedirects(t *testing.T) {
	srv, c := newTLS(t, chainHandler(), Options{})
	resp, err := c.Get(context.Background(), srv.URL+"/r/5")
	if err != nil {
		t.Fatalf("five redirects: %v", err)
	}
	if got := readAll(t, resp); got != "done" {
		t.Fatalf("body = %q", got)
	}
	if _, err := c.Get(context.Background(), srv.URL+"/r/6"); !errors.Is(err, ErrTooManyRedirects) {
		t.Fatalf("six redirects: err = %v, want ErrTooManyRedirects", err)
	}
}

func TestRefusesForeignHostOnEveryHop(t *testing.T) {
	var foreignHits atomic.Int32
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		foreignHits.Add(1)
	}))
	t.Cleanup(foreign.Close)
	fu, _ := url.Parse(foreign.URL)
	foreignURL := "https://localhost:" + fu.Port() + "/x"

	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hop1":
			http.Redirect(w, r, "/hop2", http.StatusMovedPermanently)
		case "/hop2":
			http.Redirect(w, r, foreignURL, http.StatusTemporaryRedirect)
		}
	}), Options{})

	if _, err := c.Get(context.Background(), srv.URL+"/hop1"); !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("redirect to foreign host: err = %v, want ErrHostNotAllowed", err)
	}
	if _, err := c.Get(context.Background(), foreignURL); !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("foreign start URL: err = %v, want ErrHostNotAllowed", err)
	}
	if foreignHits.Load() != 0 {
		t.Fatalf("foreign host was contacted %d times", foreignHits.Load())
	}
	if c.Allowed(foreignURL) {
		t.Fatal("Allowed(foreign) = true")
	}
	if !c.Allowed(srv.URL + "/x") {
		t.Fatal("Allowed(own) = false")
	}
}

func TestUpgradesHTTPLocationOnAllowedHost(t *testing.T) {
	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			// Absolute http:// location on the same host and port, as the
			// download server sends it.
			w.Header().Set("Location", "http://"+r.Host+"/dated-file")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/dated-file":
			if r.TLS == nil {
				t.Error("dated file requested without TLS")
			}
			_, _ = io.WriteString(w, "payload")
		}
	}), Options{})

	resp, err := c.Get(context.Background(), srv.URL+"/latest")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := readAll(t, resp); got != "payload" {
		t.Fatalf("body = %q", got)
	}
	// A start URL with http:// is upgraded as well.
	httpURL := strings.Replace(srv.URL, "https://", "http://", 1) + "/dated-file"
	resp, err = c.Get(context.Background(), httpURL)
	if err != nil {
		t.Fatalf("get http start URL: %v", err)
	}
	if got := readAll(t, resp); got != "payload" {
		t.Fatalf("body = %q", got)
	}
}

// An allowed host name on another port is a different service: a start URL
// or redirect to it is refused, and a bare allow-list entry means port 443.
func TestRefusesAllowedHostOnOtherPort(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
	}))
	t.Cleanup(other.Close)
	otherURL := other.URL + "/x"

	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherURL, http.StatusFound)
	}), Options{})

	if _, err := c.Get(context.Background(), srv.URL+"/hop"); !errors.Is(err, ErrHostNotAllowed) {
		t.Fatalf("redirect to other port: err = %v, want ErrHostNotAllowed", err)
	}
	if c.Allowed(otherURL) {
		t.Fatal("Allowed(same host, other port) = true")
	}
	if otherHits.Load() != 0 {
		t.Fatalf("other port was contacted %d times", otherHits.Load())
	}

	bare := New(Options{AllowedHosts: []string{"example.org"}})
	for rawURL, want := range map[string]bool{
		"https://example.org/f":      true,
		"https://example.org:443/f":  true,
		"http://example.org/f":       true,
		"http://example.org:80/f":    true,
		"https://example.org:8443/f": false,
		"http://example.org:8080/f":  false,
	} {
		if got := bare.Allowed(rawURL); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", rawURL, got, want)
		}
	}
	withPort := New(Options{AllowedHosts: []string{"Example.org:8443"}})
	if !withPort.Allowed("https://example.org:8443/f") || withPort.Allowed("https://example.org/f") {
		t.Error("an entry with a port allows exactly that port")
	}
}

func TestHostOf(t *testing.T) {
	for rawURL, want := range map[string]string{
		"https://Example.org/f":      "example.org",
		"https://example.org:443/f":  "example.org",
		"http://example.org:80/f":    "example.org",
		"https://example.org:8443/f": "example.org:8443",
		"http://example.org:8080/f":  "example.org:8080",
		"https://[::1]:9000/f":       "[::1]:9000",
		"::not a url":                "",
	} {
		if got := HostOf(rawURL); got != want {
			t.Errorf("HostOf(%q) = %q, want %q", rawURL, got, want)
		}
	}
}

func TestRefusesOtherSchemes(t *testing.T) {
	c := New(Options{AllowedHosts: []string{"127.0.0.1"}})
	if _, err := c.Get(context.Background(), "ftp://127.0.0.1/x"); !errors.Is(err, ErrScheme) {
		t.Fatalf("err = %v, want ErrScheme", err)
	}
}

func TestStatusErrorAndNotFound(t *testing.T) {
	srv, c := newTLS(t, http.NotFoundHandler(), Options{})
	_, err := c.Get(context.Background(), srv.URL+"/missing")
	if !IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false", err)
	}
	if IsNotFound(&StatusError{StatusCode: 500}) {
		t.Fatal("500 is not a not-found")
	}
}

func TestGetMetadataLimit(t *testing.T) {
	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			_, _ = w.Write(bytes.Repeat([]byte("x"), MetadataLimit+1))
			return
		}
		_, _ = io.WriteString(w, "sequenceNumber=7\n")
	}), Options{})
	body, err := c.GetMetadata(context.Background(), srv.URL+"/state.txt")
	if err != nil || string(body) != "sequenceNumber=7\n" {
		t.Fatalf("small: body %q err %v", body, err)
	}
	if _, err := c.GetMetadata(context.Background(), srv.URL+"/big"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("big: err = %v, want ErrTooLarge", err)
	}
}

func TestIdleTimeoutStopsStalledBody(t *testing.T) {
	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("first bytes"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}), Options{IdleTimeout: 200 * time.Millisecond})

	start := time.Now()
	_, err := c.Download(context.Background(), srv.URL+"/slow", io.Discard, nil)
	if !errors.Is(err, ErrIdleTimeout) {
		t.Fatalf("err = %v, want ErrIdleTimeout", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("idle timeout took %s", time.Since(start))
	}
}

// --- GetRange ---

var rangeContent = bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB

// rangeServer serves content with the given ETag and Range support. It
// records the Range and If-Range headers of the last request.
type rangeServer struct {
	content     []byte
	etag        string
	lastRange   atomic.Value
	lastIfRange atomic.Value
	requests    atomic.Int32
}

func (s *rangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.lastRange.Store(r.Header.Get("Range"))
	s.lastIfRange.Store(r.Header.Get("If-Range"))
	if r.URL.Path == "/latest" {
		w.Header().Set("Location", "http://"+r.Host+"/file-20261201.pbf")
		w.WriteHeader(http.StatusMovedPermanently)
		return
	}
	if s.etag != "" {
		w.Header().Set("ETag", s.etag)
	}
	http.ServeContent(w, r, "file.pbf", time.Time{}, bytes.NewReader(s.content))
}

func writePart(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("part has %d bytes, want %d (content differs: %v)", len(got), len(want), len(got) == len(want))
	}
}

func TestGetRangeContinuesPartWithValidator(t *testing.T) {
	rs := &rangeServer{content: rangeContent, etag: `"v1"`}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")
	writePart(t, part, rangeContent[:1000])

	var called bool
	res, err := c.GetRange(context.Background(), srv.URL+"/latest", part, `"v1"`,
		func(string) error { called = true; return nil }, nil)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if !res.Resumed || !res.Complete || res.Size != int64(len(rangeContent)) || res.Total != int64(len(rangeContent)) {
		t.Fatalf("result = %+v", res)
	}
	if called {
		t.Fatal("onValidator called for a continued part")
	}
	if got := rs.lastRange.Load(); got != "bytes=1000-" {
		t.Fatalf("Range = %q", got)
	}
	if got := rs.lastIfRange.Load(); got != `"v1"` {
		t.Fatalf("If-Range = %q", got)
	}
	assertFile(t, part, rangeContent)
}

func TestGetRangeRestartsWhenFileChanged(t *testing.T) {
	newContent := bytes.Repeat([]byte("Z"), 5000)
	rs := &rangeServer{content: newContent, etag: `"v2"`}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")
	writePart(t, part, rangeContent[:1000])

	var stored []string
	res, err := c.GetRange(context.Background(), srv.URL+"/latest", part, `"v1"`,
		func(v string) error { stored = append(stored, v); return nil }, nil)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if res.Resumed || !res.Complete || res.Validator != `"v2"` {
		t.Fatalf("result = %+v", res)
	}
	if len(stored) != 1 || stored[0] != `"v2"` {
		t.Fatalf("onValidator calls = %v", stored)
	}
	assertFile(t, part, newContent)
}

func TestGetRangeStartsOverWithoutValidator(t *testing.T) {
	rs := &rangeServer{content: rangeContent, etag: `"v1"`}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")
	writePart(t, part, []byte("stale bytes of unknown origin"))

	res, err := c.GetRange(context.Background(), srv.URL+"/latest", part, "", nil, nil)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if res.Resumed || !res.Complete {
		t.Fatalf("result = %+v", res)
	}
	if got := rs.lastRange.Load(); got != "" {
		t.Fatalf("Range sent without validator: %q", got)
	}
	assertFile(t, part, rangeContent)
}

func TestGetRangeServerWithoutValidator(t *testing.T) {
	// No ETag and no Last-Modified: the validator is empty, so the caller
	// stores none and a later call starts over.
	rs := &rangeServer{content: rangeContent}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")

	var stored []string
	res, err := c.GetRange(context.Background(), srv.URL+"/latest", part, "",
		func(v string) error { stored = append(stored, v); return nil }, nil)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if res.Validator != "" || len(stored) != 1 || stored[0] != "" {
		t.Fatalf("result %+v, stored %v", res, stored)
	}
}

func TestGetRangeCompletePartIsNotDownloadedAgain(t *testing.T) {
	rs := &rangeServer{content: rangeContent, etag: `"v1"`}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")
	writePart(t, part, rangeContent)

	res, err := c.GetRange(context.Background(), srv.URL+"/latest", part, `"v1"`, nil, nil)
	if err != nil {
		t.Fatalf("GetRange: %v", err)
	}
	if !res.Complete || res.Size != int64(len(rangeContent)) {
		t.Fatalf("result = %+v", res)
	}
	assertFile(t, part, rangeContent)
}

func TestGetRangeShortBodyKeepsPart(t *testing.T) {
	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(rangeContent)))
		_, _ = w.Write(rangeContent[:3000])
		// Returning early with a declared length makes the server close the
		// connection: the client sees an unexpected EOF.
	}), Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")

	res, err := c.GetRange(context.Background(), srv.URL+"/f", part, "", nil, nil)
	if err == nil {
		t.Fatal("want error for a short body")
	}
	if res.Complete || res.Size != 3000 {
		t.Fatalf("result = %+v", res)
	}
	assertFile(t, part, rangeContent[:3000])
}

func TestGetRangeValidatorErrorAborts(t *testing.T) {
	rs := &rangeServer{content: rangeContent, etag: `"v1"`}
	srv, c := newTLS(t, rs, Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")
	boom := errors.New("db down")
	_, err := c.GetRange(context.Background(), srv.URL+"/latest", part, "",
		func(string) error { return boom }, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the validator error", err)
	}
	if _, statErr := os.Stat(part); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("part written although the validator was not stored: %v", statErr)
	}
}

// A 416 to a request without a range is an error, not a restart: a server
// that answers every request with 416 must not loop.
func TestGetRange416WithoutRangeIsStatusError(t *testing.T) {
	var hits atomic.Int32
	srv, c := newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	}), Options{})
	part := filepath.Join(t.TempDir(), "file.pbf.part")

	_, err := c.GetRange(context.Background(), srv.URL+"/f", part, "", nil, nil)
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("err = %v, want StatusError 416", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("server hit %d times, want 1", hits.Load())
	}

	// With a part and a validator the first 416 starts over once without a
	// range, and the second 416 ends it.
	hits.Store(0)
	writePart(t, part, []byte("partial"))
	_, err = c.GetRange(context.Background(), srv.URL+"/f", part, `"v1"`, nil, nil)
	if se, ok := errors.AsType[*StatusError](err); !ok || se.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("err = %v, want StatusError 416", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("server hit %d times, want 2", hits.Load())
	}
}

func TestParseContentRange(t *testing.T) {
	for _, tc := range []struct {
		in           string
		start, total int64
		ok           bool
	}{
		{"bytes 100-199/1000", 100, 1000, true},
		{"bytes */1000", 0, 1000, true},
		{"bytes 0-9/*", 0, -1, true},
		{"items 0-9/10", 0, 0, false},
		{"bytes x-9/10", 0, 0, false},
		{"", 0, 0, false},
	} {
		s, tot, ok := parseContentRange(tc.in)
		if ok != tc.ok || (ok && (s != tc.start || tot != tc.total)) {
			t.Errorf("parseContentRange(%q) = %d,%d,%v", tc.in, s, tot, ok)
		}
	}
}

// conditionalHandler serves body with ETag etag; a matching If-None-Match
// gets 304. withHeaders=false leaves the validator headers off the 304.
func conditionalHandler(etag, body string, withHeaders bool, seen *http.Header) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = r.Header.Clone()
		}
		if inm := r.Header.Get("If-None-Match"); inm != "" && inm == etag {
			if withHeaders {
				w.Header().Set("ETag", etag)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 10:00:00 GMT")
		_, _ = io.WriteString(w, body)
	})
}

func TestGetIfChangedNotModifiedIsNoError(t *testing.T) {
	var seen http.Header
	srv, c := newTLS(t, conditionalHandler(`"v2"`, "data", true, &seen), Options{})
	sent := Validator{ETag: `"v2"`, LastModified: "Sun, 06 Dec 2026 10:00:00 GMT"}
	got, err := c.GetIfChanged(context.Background(), srv.URL+"/f", sent)
	if err != nil {
		t.Fatalf("GetIfChanged: %v", err)
	}
	if !got.NotModified || got.Response != nil || got.Validator.ETag != `"v2"` {
		t.Fatalf("result %+v", got)
	}
	if seen.Get("If-None-Match") != `"v2"` || seen.Get("If-Modified-Since") != sent.LastModified {
		t.Fatalf("request headers %v", seen)
	}
}

func TestGetIfChangedNotModifiedWithoutHeadersKeepsSentValidator(t *testing.T) {
	srv, c := newTLS(t, conditionalHandler(`"v2"`, "data", false, nil), Options{})
	sent := Validator{ETag: `"v2"`}
	got, err := c.GetIfChanged(context.Background(), srv.URL+"/f", sent)
	if err != nil || !got.NotModified || got.Validator != sent {
		t.Fatalf("result %+v, %v", got, err)
	}
}

func TestGetIfChangedReturnsChangedResource(t *testing.T) {
	srv, c := newTLS(t, conditionalHandler(`"v3"`, "new data", true, nil), Options{})
	got, err := c.GetIfChanged(context.Background(), srv.URL+"/f", Validator{ETag: `"v2"`})
	if err != nil || got.NotModified || got.Response == nil {
		t.Fatalf("result %+v, %v", got, err)
	}
	if body := readAll(t, got.Response); body != "new data" {
		t.Fatalf("body %q", body)
	}
	want := Validator{ETag: `"v3"`, LastModified: "Mon, 07 Dec 2026 10:00:00 GMT"}
	if got.Validator != want {
		t.Fatalf("validator %+v, want %+v", got.Validator, want)
	}
}

func TestGetIfChangedWithoutValidatorIsPlainGet(t *testing.T) {
	var seen http.Header
	srv, c := newTLS(t, conditionalHandler(`"v1"`, "data", true, &seen), Options{})
	got, err := c.GetIfChanged(context.Background(), srv.URL+"/f", Validator{})
	if err != nil || got.Response == nil {
		t.Fatalf("result %+v, %v", got, err)
	}
	got.Response.Body.Close()
	if seen.Get("If-None-Match") != "" || seen.Get("If-Modified-Since") != "" {
		t.Fatalf("conditional headers sent: %v", seen)
	}
}

func TestGetIfChangedErrorStatus(t *testing.T) {
	srv, c := newTLS(t, http.NotFoundHandler(), Options{})
	_, err := c.GetIfChanged(context.Background(), srv.URL+"/f", Validator{ETag: `"x"`})
	if !IsNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}
