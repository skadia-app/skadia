package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/outbound/outboundtest"
)

func TestImportURLBlockedAddresses(t *testing.T) {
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
	errDialed := errors.New("test: dial reached")
	outboundtest.Check(t, want, func(t *testing.T, ip string) bool {
		client := newImportURLClient(
			func(context.Context, string) ([]string, error) { return []string{ip}, nil },
			func(context.Context, string, string) (net.Conn, error) { return nil, errDialed })
		resp, err := client.Get("http://files.example/a.fit")
		if err == nil {
			resp.Body.Close()
		}
		if !errors.Is(err, errDialed) && !errors.Is(err, errImportURLInternal) {
			t.Fatalf("%s: unexpected error %v", ip, err)
		}
		return errors.Is(err, errImportURLInternal)
	})
}

// importURLTestClient resolves every name with lookup and connects to srv in
// place of the checked address, which it records.
func importURLTestClient(t *testing.T, srv *httptest.Server, lookup func(host string) []string) (*http.Client, *[]string) {
	t.Helper()
	var dialed []string
	client := newImportURLClient(
		func(_ context.Context, host string) ([]string, error) { return lookup(host), nil },
		func(ctx context.Context, network, address string) (net.Conn, error) {
			dialed = append(dialed, address)
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		})
	t.Cleanup(client.CloseIdleConnections)
	return client, &dialed
}

func TestImportURLClient_ConnectsToCheckedAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client, dialed := importURLTestClient(t, srv, func(string) []string { return []string{"45.33.0.10", "45.33.0.11"} })
	resp, err := client.Get("http://files.example/a.fit")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(*dialed) != 1 || (*dialed)[0] != "45.33.0.10:80" {
		t.Errorf("dialed %v, want the first checked address", *dialed)
	}
}

func requireInternal(t *testing.T, client *http.Client, address string) {
	t.Helper()
	resp, err := client.Get(address)
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, errImportURLInternal) {
		t.Errorf("%s: err = %v, want errImportURLInternal", address, err)
	}
}

// The name is public for the first connection and private for the one after
// the redirect to the same host.
func TestImportURLClient_RejectsNameThatTurnsPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close") // the second request needs a new connection
		http.Redirect(w, r, "/b.fit", http.StatusFound)
	}))
	defer srv.Close()
	answers := [][]string{{"45.33.0.10"}, {"45.33.0.10", "10.0.0.5"}}
	client, dialed := importURLTestClient(t, srv, func(string) []string {
		next := answers[0]
		answers = answers[1:]
		return next
	})
	requireInternal(t, client, "http://files.example/a.fit")
	if len(*dialed) != 1 {
		t.Errorf("dialed %v, want only the first answer", *dialed)
	}
}

func TestImportURLClient_RejectsInternalRedirect(t *testing.T) {
	srv := httptest.NewServer(http.RedirectHandler("http://nas.example/a.fit", http.StatusFound))
	defer srv.Close()
	client, dialed := importURLTestClient(t, srv, func(host string) []string {
		if host == "nas.example" {
			return []string{"192.168.1.50"}
		}
		return []string{"45.33.0.10"}
	})
	requireInternal(t, client, "http://files.example/a.fit")
	if len(*dialed) != 1 {
		t.Errorf("dialed %v, want only the first host", *dialed)
	}
}

func TestImportURLClient_RejectsLocalhostAndLiterals(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client, dialed := importURLTestClient(t, srv, func(string) []string { return []string{"45.33.0.10"} })
	for _, address := range []string{
		"http://localhost/a.fit",
		"http://LocalHost.:8080/a.fit",
		"http://10.0.0.5/a.fit",
		"http://[::ffff:a9fe:a9fe]/a.fit",
		"http://[fe80::1%25eth0]/a.fit",
	} {
		requireInternal(t, client, address)
	}
	if len(*dialed) != 0 {
		t.Errorf("dialed %v", *dialed)
	}
}

func TestImportFromURL_RejectsAddress(t *testing.T) {
	for address, wantDetail := range map[string]string{
		"http://127.0.0.1:1/a.fit": "permission denied",
		"http://localhost/a.fit":   "permission denied",
		"http:///a.fit":            "invalid format",
		"ftp://files.example/a":    "invalid format",
	} {
		body, err := json.Marshal(map[string]string{"url": address})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/import/from-url", bytes.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-000000000001"))
		rec := httptest.NewRecorder()
		new(Handler).ImportFromURL(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), wantDetail) {
			t.Errorf("%s: %d %s, want 400 with %q", address, rec.Code, rec.Body.String(), wantDetail)
		}
	}
}

// The parameters of an address often are what gives access to the file.
func TestImportFromURL_LogsNoAddress(t *testing.T) {
	var logs bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	req := httptest.NewRequest(http.MethodPost, "/api/v1/import/from-url", strings.NewReader(`{"url":"http://files.invalid/a.fit?token=secret"}`))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "00000000-0000-0000-0000-000000000001"))
	rec := httptest.NewRecorder()
	new(Handler).ImportFromURL(rec, req)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(logs.String(), "download failed") || strings.Contains(logs.String(), "secret") {
		t.Errorf("log: %s", logs.String())
	}
}
