package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
)

func TestBRouterSegmentRegions(t *testing.T) {
	want := map[string]int{"alps": 6, "dach": 10, "europe": 80}
	if len(brouterSegmentRegions) != len(want) {
		t.Fatalf("regions = %d, want %d", len(brouterSegmentRegions), len(want))
	}
	for name, n := range want {
		tiles := osm.BRouterTileIDs(brouterSegmentRegions[name])
		if len(tiles) != n || !slices.Contains(tiles, "E5_N45") {
			t.Errorf("%s: %d tiles %v, want %d with E5_N45", name, len(tiles), tiles, n)
		}
	}
}

// The command replaces a segment the router cannot read, leaves cells
// without data alone and fails when a segment of another format comes.
func TestDownloadBRouterSegments(t *testing.T) {
	good, bad := osmtest.SegmentBody(11, 4000, 1), osmtest.SegmentBody(10, 4000, 2)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/E5_N45.rd5":
			_, _ = w.Write(good)
		case "/E10_N45.rd5":
			_, _ = w.Write(bad)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	old := filepath.Join(dir, "E5_N45.rd5")
	if err := os.WriteFile(old, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	opts := osm.SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 11), BaseURL: srv.URL,
		Client: httpfetch.New(httpfetch.Options{AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
			TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig}),
		RetryDelay: time.Millisecond}
	if code := downloadBRouterSegments(context.Background(), []string{"E5_N45", "W10_N35"}, dir, opts); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if v, err := osm.SegmentFileVersion(old); err != nil || v != 11 {
		t.Fatalf("replaced segment: version %d, %v", v, err)
	}
	if code := downloadBRouterSegments(context.Background(), []string{"E10_N45"}, dir, opts); code != 1 {
		t.Fatalf("mismatch: exit code %d, want 1", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "E10_N45.rd5")); !os.IsNotExist(err) {
		t.Fatalf("mismatching segment stored: %v", err)
	}
}
