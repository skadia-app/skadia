package osm

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

func TestFormatBRouterTileID(t *testing.T) {
	tests := []struct {
		lon, lat int
		want     string
	}{
		{5, 45, "E5_N45"},
		{0, 0, "E0_N0"},
		{-20, 25, "W20_N25"},
		{10, -5, "E10_S5"},
		{-15, -10, "W15_S10"},
	}
	for _, tt := range tests {
		got := formatBRouterTileID(tt.lon, tt.lat)
		if got != tt.want {
			t.Errorf("formatBRouterTileID(%d, %d) = %q, want %q", tt.lon, tt.lat, got, tt.want)
		}
	}
}

func TestBRouterTileIDs(t *testing.T) {
	tiles := BRouterTileIDs([]Region{{MinLon: 5.96, MinLat: 45.82, MaxLon: 10.49, MaxLat: 47.81}})
	if len(tiles) != 2 {
		t.Fatalf("expected 2 tiles for Switzerland, got %d: %v", len(tiles), tiles)
	}
	has := func(id string) bool {
		return slices.Contains(tiles, id)
	}
	if !has("E5_N45") {
		t.Error("missing E5_N45")
	}
	if !has("E10_N45") {
		t.Error("missing E10_N45")
	}
}

func TestBRouterTileIDs_Deduplication(t *testing.T) {
	tiles := BRouterTileIDs([]Region{
		{MinLon: 5.96, MinLat: 45.82, MaxLon: 10.49, MaxLat: 47.81},
		{MinLon: 9.53, MinLat: 46.61, MaxLon: 17.16, MaxLat: 49.02},
	})
	seen := map[string]int{}
	for _, tile := range tiles {
		seen[tile]++
	}
	for id, count := range seen {
		if count > 1 {
			t.Errorf("duplicate tile ID: %s (count=%d)", id, count)
		}
	}
}

func segmentTestServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *httpfetch.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv, httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(srv.URL)},
		TLSConfig:    srv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
}

func TestDownloadSegmentsPerCellOutcomes(t *testing.T) {
	small := bytes.Repeat([]byte("s"), 4600) // a valid sparse segment of a few kB
	var flaky atomic.Int32
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "E5_N45.rd5":
			_, _ = w.Write(small)
		case "E10_N45.rd5":
			http.NotFound(w, r)
		case "E15_N45.rd5":
			http.Error(w, "busy", http.StatusServiceUnavailable)
		case "E20_N45.rd5":
			// Fails once, then succeeds.
			if flaky.Add(1) == 1 {
				http.Error(w, "busy", http.StatusBadGateway)
				return
			}
			_, _ = w.Write(small)
		case "E25_N45.rd5":
			// Announces more than it sends: truncated.
			w.Header().Set("Content-Length", "10000")
			_, _ = w.Write(small[:100])
		}
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "E0_N45.rd5"), []byte("present"), 0o644); err != nil {
		t.Fatal(err)
	}

	tiles := []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45", "E20_N45", "E25_N45"}
	var progressCalls atomic.Int32
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		BaseURL: srv.URL + "/segments4", Client: client, RetryDelay: time.Millisecond,
		Progress: func(int, int) { progressCalls.Add(1) },
	})
	if err != nil {
		t.Fatalf("DownloadSegments: %v", err)
	}
	want := map[string]CellOutcome{
		"E0_N45": CellSkipped, "E5_N45": CellDownloaded, "E10_N45": CellNoData,
		"E15_N45": CellFailed, "E20_N45": CellDownloaded, "E25_N45": CellFailed,
	}
	for i, o := range outcomes {
		if o.Tile != tiles[i] {
			t.Fatalf("outcome %d is for %s, want %s", i, o.Tile, tiles[i])
		}
		if o.Outcome != want[o.Tile] {
			t.Errorf("%s: outcome %s (err %v), want %s", o.Tile, o.Outcome, o.Err, want[o.Tile])
		}
		if (o.Outcome == CellFailed) != (o.Err != nil) {
			t.Errorf("%s: outcome %s with err %v", o.Tile, o.Outcome, o.Err)
		}
	}
	if outcomes[1].Bytes != int64(len(small)) {
		t.Errorf("E5_N45 bytes = %d", outcomes[1].Bytes)
	}
	if progressCalls.Load() != int32(len(tiles)) {
		t.Errorf("progress calls = %d", progressCalls.Load())
	}
	for _, name := range []string{"E10_N45.rd5", "E15_N45.rd5", "E25_N45.rd5", "E25_N45.rd5.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists", name)
		}
	}
}

func TestDownloadSegmentsTooSmallWithoutLength(t *testing.T) {
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		// Chunked response: no Content-Length.
		_, _ = w.Write([]byte("tiny"))
		w.(http.Flusher).Flush()
	})
	outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, t.TempDir(), SegmentDownloadOptions{
		BaseURL: srv.URL, Client: client, Attempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Outcome != CellFailed {
		t.Fatalf("outcome = %+v, want failed", outcomes[0])
	}
}

func TestDownloadSegmentsCancelDuringRetryWait(t *testing.T) {
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
	})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	outcomes, err := DownloadSegments(ctx, []string{"E5_N45", "E10_N45"}, t.TempDir(), SegmentDownloadOptions{
		BaseURL: srv.URL, Client: client, RetryDelay: time.Minute, Workers: 1,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancel did not end the retry wait: %s", time.Since(start))
	}
	for _, o := range outcomes {
		if o.Outcome != CellFailed {
			t.Fatalf("%s: outcome %s after cancel, want failed", o.Tile, o.Outcome)
		}
	}
}

// Present tiles named in Check are asked about conditionally: 304 keeps the
// file, 200 replaces it atomically and returns the new validator; a zero
// validator sends the file's time. Tiles not named are skipped.
func TestDownloadSegmentsConditionalCheck(t *testing.T) {
	fresh := bytes.Repeat([]byte("n"), 4800)
	var mu sync.Mutex
	seen := map[string]http.Header{}
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		mu.Lock()
		seen[name] = r.Header.Clone()
		mu.Unlock()
		switch name {
		case "E5_N45.rd5": // unchanged
			if r.Header.Get("If-None-Match") == `"a1"` {
				w.Header().Set("ETag", `"a1"`)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		case "E10_N45.rd5": // changed upstream
			w.Header().Set("ETag", `"b2"`)
			_, _ = w.Write(fresh)
			return
		case "E15_N45.rd5": // no stored validator: answered by date
			if r.Header.Get("If-Modified-Since") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		case "E20_N45.rd5": // gone upstream
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(fresh)
	})
	dir := t.TempDir()
	for _, id := range []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45", "E20_N45"} {
		if err := os.WriteFile(filepath.Join(dir, id+".rd5"), []byte("old-"+id), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tiles := []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45", "E20_N45"}
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		BaseURL: srv.URL, Client: client, RetryDelay: time.Millisecond,
		Check: map[string]httpfetch.Validator{
			"E5_N45": {ETag: `"a1"`}, "E10_N45": {ETag: `"b1"`}, "E15_N45": {}, "E20_N45": {ETag: `"d1"`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]CellOutcome{"E0_N45": CellSkipped, "E5_N45": CellNotModified, "E10_N45": CellDownloaded,
		"E15_N45": CellNotModified, "E20_N45": CellNoData}
	for _, o := range outcomes {
		if o.Outcome != want[o.Tile] {
			t.Errorf("%s: outcome %s (err %v), want %s", o.Tile, o.Outcome, o.Err, want[o.Tile])
		}
	}
	if _, ok := seen["E0_N45.rd5"]; ok {
		t.Error("unchecked present tile was requested")
	}
	if outcomes[1].Validator.ETag != `"a1"` || outcomes[2].Validator.ETag != `"b2"` || outcomes[2].Bytes != int64(len(fresh)) {
		t.Errorf("validators/bytes: %+v %+v", outcomes[1], outcomes[2])
	}
	if seen["E15_N45.rd5"].Get("If-Modified-Since") == "" {
		t.Error("zero validator did not send the file time")
	}
	for id, wantBody := range map[string]string{"E5_N45": "old-E5_N45", "E10_N45": string(fresh),
		"E15_N45": "old-E15_N45", "E20_N45": "old-E20_N45"} {
		b, err := os.ReadFile(filepath.Join(dir, id+".rd5"))
		if err != nil || string(b) != wantBody {
			t.Errorf("%s content = %.20q, %v", id, b, err)
		}
	}
}

// Replace downloads present tiles again without a condition.
func TestDownloadSegmentsReplace(t *testing.T) {
	fresh := bytes.Repeat([]byte("r"), 2000)
	var conditional atomic.Bool
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			conditional.Store(true)
		}
		_, _ = w.Write(fresh)
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "E5_N45.rd5"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, dir, SegmentDownloadOptions{
		BaseURL: srv.URL, Client: client, Replace: true, Check: map[string]httpfetch.Validator{"E5_N45": {ETag: `"x"`}},
	})
	if err != nil || outcomes[0].Outcome != CellDownloaded || conditional.Load() {
		t.Fatalf("outcome %+v, err %v, conditional %v", outcomes[0], err, conditional.Load())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "E5_N45.rd5")); string(b) != string(fresh) {
		t.Fatal("file not replaced")
	}
}
