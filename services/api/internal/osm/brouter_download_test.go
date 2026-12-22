package osm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtest"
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

// oldSegment is the body of a present segment of the current version that
// names its tile.
func oldSegment(id string) []byte {
	body := osmtest.SegmentBody(testLookupVersion, 300, 0)
	copy(body[200:], "old-"+id)
	return body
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
	small := osmtest.SegmentBody(testLookupVersion, 4600, 's') // a valid sparse segment of a few kB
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
	if err := os.WriteFile(filepath.Join(dir, "E0_N45.rd5"), osmtest.SegmentBody(testLookupVersion, 300, 'x'), 0o644); err != nil {
		t.Fatal(err)
	}

	tiles := []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45", "E20_N45", "E25_N45"}
	var progressCalls atomic.Int32
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL + "/segments4", Client: client, RetryDelay: time.Millisecond,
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
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion, 300, 't'))
		w.(http.Flusher).Flush()
	})
	outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, t.TempDir(), SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL, Client: client, Attempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Outcome != CellFailed || !strings.Contains(outcomes[0].Err.Error(), "download too small") {
		t.Fatalf("outcome = %+v, want size failure", outcomes[0])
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
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL, Client: client, RetryDelay: time.Minute, Workers: 1,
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
	fresh := osmtest.SegmentBody(testLookupVersion, 4800, 'n')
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
		if err := os.WriteFile(filepath.Join(dir, id+".rd5"), oldSegment(id), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tiles := []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45", "E20_N45"}
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL, Client: client, RetryDelay: time.Millisecond,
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
	for id, wantBody := range map[string]string{"E5_N45": string(oldSegment("E5_N45")), "E10_N45": string(fresh),
		"E15_N45": string(oldSegment("E15_N45")), "E20_N45": string(oldSegment("E20_N45"))} {
		b, err := os.ReadFile(filepath.Join(dir, id+".rd5"))
		if err != nil || string(b) != wantBody {
			t.Errorf("%s content = %.20q, %v", id, b, err)
		}
	}
}

// Replace downloads present tiles again without a condition.
func TestDownloadSegmentsReplace(t *testing.T) {
	fresh := osmtest.SegmentBody(testLookupVersion, 2000, 'r')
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
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL, Client: client, Replace: true, Check: map[string]httpfetch.Validator{"E5_N45": {ETag: `"x"`}},
	})
	if err != nil || outcomes[0].Outcome != CellDownloaded || conditional.Load() {
		t.Fatalf("outcome %+v, err %v, conditional %v", outcomes[0], err, conditional.Load())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "E5_N45.rd5")); string(b) != string(fresh) {
		t.Fatal("file not replaced")
	}
}

// A file whose format version differs from lookups.dat is refused after its
// header, without another attempt: an absent tile stays absent, a present
// one keeps its file. A matching file next to them is still downloaded.
func TestDownloadSegmentsRefusesOtherFormatVersion(t *testing.T) {
	other := osmtest.SegmentBody(testLookupVersion+1, 4600, 'o')
	match := osmtest.SegmentBody(testLookupVersion, 4600, 'm')
	var mu sync.Mutex
	requests := map[string]int{}
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		mu.Lock()
		requests[name]++
		mu.Unlock()
		if name == "E15_N45.rd5" {
			_, _ = w.Write(match)
			return
		}
		w.Header().Set("ETag", `"new"`)
		_, _ = w.Write(other)
	})
	dir := t.TempDir()
	present := osmtest.SegmentBody(testLookupVersion, 3000, 'p')
	if err := os.WriteFile(filepath.Join(dir, "E10_N45.rd5"), present, 0o644); err != nil {
		t.Fatal(err)
	}
	tiles := []string{"E5_N45", "E10_N45", "E15_N45"}
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion),
		BaseURL:     srv.URL, Client: client, RetryDelay: time.Millisecond,
		Check: map[string]httpfetch.Validator{"E10_N45": {ETag: `"old"`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outcomes[:2] {
		var verr *SegmentVersionError
		if o.Outcome != CellFailed || !errors.As(o.Err, &verr) || verr.Got != testLookupVersion+1 || verr.Want != testLookupVersion {
			t.Errorf("%s: outcome %s, err %v; want failed with a version error", o.Tile, o.Outcome, o.Err)
		}
		mu.Lock()
		n := requests[o.Tile+".rd5"]
		mu.Unlock()
		if n != 1 {
			t.Errorf("%s requested %d times, want 1", o.Tile, n)
		}
	}
	if outcomes[2].Outcome != CellDownloaded {
		t.Errorf("E15_N45: outcome %s (err %v), want downloaded", outcomes[2].Outcome, outcomes[2].Err)
	}
	for _, name := range []string{"E5_N45.rd5", "E5_N45.rd5.tmp", "E10_N45.rd5.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists", name)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "E10_N45.rd5")); err != nil || string(b) != string(present) {
		t.Errorf("present E10_N45 replaced or lost: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "E15_N45.rd5")); err != nil || string(b) != string(match) {
		t.Errorf("E15_N45 content wrong: %v", err)
	}
}

// Without a readable lookup version nothing is downloaded.
func TestDownloadSegmentsNeedsLookupVersion(t *testing.T) {
	var requested atomic.Bool
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		requested.Store(true)
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion, 2000, 'x'))
	})
	for name, profiles := range map[string]string{"unset": "", "missing file": t.TempDir()} {
		outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, t.TempDir(), SegmentDownloadOptions{
			ProfilesDir: profiles, BaseURL: srv.URL, Client: client,
		})
		if err == nil || outcomes != nil {
			t.Errorf("%s: outcomes %+v, err %v; want an error and no outcomes", name, outcomes, err)
		}
	}
	if requested.Load() {
		t.Error("a segment was requested without a lookup version")
	}
}

// Replace refuses a file of another version too; the present file stays.
func TestDownloadSegmentsReplaceRefusesOtherFormatVersion(t *testing.T) {
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion+1, 2000, 'r'))
	})
	dir := t.TempDir()
	present := osmtest.SegmentBody(testLookupVersion, 2000, 'p')
	if err := os.WriteFile(filepath.Join(dir, "E5_N45.rd5"), present, 0o644); err != nil {
		t.Fatal(err)
	}
	outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, dir, SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client, Replace: true,
	})
	var verr *SegmentVersionError
	if err != nil || outcomes[0].Outcome != CellFailed || !errors.As(outcomes[0].Err, &verr) {
		t.Fatalf("outcome %+v, err %v", outcomes[0], err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "E5_N45.rd5")); string(b) != string(present) {
		t.Fatal("present file replaced")
	}
}

// A body without a segment header (too short, or an error page) is no
// version error: it is retried and the cell fails with a plain error.
func TestDownloadSegmentsRetriesBodyWithoutSegmentHeader(t *testing.T) {
	for name, body := range map[string][]byte{
		"short":      {0, byte(testLookupVersion), 0},
		"error page": []byte("<!DOCTYPE html><html><body>maintenance</body></html>" + string(make([]byte, 2000))),
	} {
		var requests atomic.Int32
		srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = w.Write(body)
		})
		dir := t.TempDir()
		outcomes, err := DownloadSegments(context.Background(), []string{"E5_N45"}, dir, SegmentDownloadOptions{
			ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client, RetryDelay: time.Millisecond,
		})
		var verr *SegmentVersionError
		if err != nil || outcomes[0].Outcome != CellFailed || errors.As(outcomes[0].Err, &verr) {
			t.Errorf("%s: outcome %+v, err %v", name, outcomes[0], err)
		}
		if n := requests.Load(); n != 2 {
			t.Errorf("%s: %d requests, want 2", name, n)
		}
		if _, err := os.Stat(filepath.Join(dir, "E5_N45.rd5")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: file written", name)
		}
	}
}

// A present file the router cannot read is downloaded again without a
// condition, also when it would be skipped: a matching file replaces it,
// another version leaves it in place and fails the cell. A present matching
// file is skipped.
func TestDownloadSegmentsReplacesUnreadablePresentFiles(t *testing.T) {
	var mu sync.Mutex
	conditional := map[string]bool{}
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		mu.Lock()
		conditional[name] = r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != ""
		mu.Unlock()
		if name == "E5_N45.rd5" {
			_, _ = w.Write(osmtest.SegmentBody(testLookupVersion+1, 2000, 'u'))
			return
		}
		_, _ = w.Write(osmtest.SegmentBody(testLookupVersion, 2000, 'u'))
	})
	dir := t.TempDir()
	files := map[string][]byte{
		"E0_N45":  osmtest.SegmentBody(testLookupVersion, 2000, 'a'),   // matches: skipped
		"E5_N45":  osmtest.SegmentBody(testLookupVersion+1, 2000, 'b'), // other version, upstream too
		"E10_N45": osmtest.SegmentBody(testLookupVersion+1, 2000, 'c'), // other version, checked
		"E15_N45": []byte("<!DOCTYPE html><html>stale error page</html>"),
	}
	for id, b := range files {
		if err := os.WriteFile(filepath.Join(dir, id+".rd5"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tiles := []string{"E0_N45", "E5_N45", "E10_N45", "E15_N45"}
	outcomes, err := DownloadSegments(context.Background(), tiles, dir, SegmentDownloadOptions{
		ProfilesDir: osmtest.ProfilesDir(t, testLookupVersion), BaseURL: srv.URL, Client: client,
		Check: map[string]httpfetch.Validator{"E10_N45": {ETag: `"same"`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]CellOutcome{"E0_N45": CellSkipped, "E5_N45": CellFailed, "E10_N45": CellDownloaded, "E15_N45": CellDownloaded}
	for _, o := range outcomes {
		if o.Outcome != want[o.Tile] {
			t.Errorf("%s: %+v", o.Tile, o)
		}
	}
	if _, ok := errors.AsType[*SegmentVersionError](outcomes[1].Err); !ok {
		t.Errorf("E5_N45: err %v, want a version error", outcomes[1].Err)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, asked := conditional["E0_N45.rd5"]; asked {
		t.Error("matching present file was requested")
	}
	for _, name := range []string{"E5_N45.rd5", "E10_N45.rd5", "E15_N45.rd5"} {
		if asked, ok := conditional[name]; !ok || asked {
			t.Errorf("%s: requested %v, conditional %v; want an unconditional request", name, ok, asked)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "E5_N45.rd5")); string(b) != string(files["E5_N45"]) {
		t.Error("E5_N45 replaced by a file of another version")
	}
	for _, id := range []string{"E10_N45", "E15_N45"} {
		if v, err := SegmentFileVersion(filepath.Join(dir, id+".rd5")); err != nil || v != testLookupVersion {
			t.Errorf("%s not repaired: version %d, %v", id, v, err)
		}
	}
}

func TestDownloadSegmentsShortIndexKeepsValidFile(t *testing.T) {
	for _, size := range []int{8, 64, 100, 199} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			body := osmtest.SegmentBody(10, 200, 0)[:size]
			var requests atomic.Int32
			srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); _, _ = w.Write(body) })
			dir := t.TempDir()
			path := filepath.Join(dir, "E0_N0.rd5")
			old := osmtest.SegmentBody(10, 300, 'x')
			if err := os.WriteFile(path, old, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Replace: true, RetryDelay: time.Millisecond})
			if err != nil || out[0].Outcome != CellFailed || requests.Load() != 2 {
				t.Fatalf("%+v %v requests=%d", out, err, requests.Load())
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, old) {
				t.Fatal("valid file replaced", err)
			}
			if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("temporary file left", err)
			}
		})
	}
}

func TestDownloadSegmentsGoneRetainsLocalState(t *testing.T) {
	for _, status := range []int{404, 410} {
		for _, replace := range []bool{false, true} {
			for _, kind := range []string{"wrong", "short", "empty", "valid", "missing"} {
				t.Run(fmt.Sprintf("%d/%t/%s", status, replace, kind), func(t *testing.T) {
					var body []byte
					switch kind {
					case "wrong":
						body = osmtest.SegmentBody(11, 300, 0)
					case "short":
						body = osmtest.SegmentBody(10, 200, 0)[:100]
					case "empty":
						body = []byte{}
					case "valid":
						body = osmtest.SegmentBody(10, 300, 0)
					}
					dir := t.TempDir()
					path := filepath.Join(dir, "E0_N0.rd5")
					if kind != "missing" {
						if err := os.WriteFile(path, body, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
					out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Replace: replace, Check: map[string]httpfetch.Validator{"E0_N0": {}}})
					if err != nil {
						t.Fatal(err)
					}
					invalid := kind != "valid" && kind != "missing"
					want := CellNoData
					if invalid {
						want = CellFailed
					}
					if out[0].Outcome != want || out[0].ExistingInvalid != invalid {
						t.Fatalf("%+v", out[0])
					}
					if invalid && out[0].Err == nil {
						t.Fatal("missing local validation cause")
					}
					if kind != "missing" {
						after, err := os.ReadFile(path)
						if err != nil || !bytes.Equal(after, body) || out[0].Bytes != int64(len(body)) {
							t.Fatalf("retained bytes %d, outcome %+v, error %v", len(after), out[0], err)
						}
					}
					if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("temporary file left", err)
					}
				})
			}
		}
	}
}

func TestDownloadSegmentsIndexCannotExceedBody(t *testing.T) {
	body := osmtest.SegmentBody(10, 300, 0)[:250]
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	dir := t.TempDir()
	out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Attempts: 1})
	if err != nil || out[0].Outcome != CellFailed {
		t.Fatalf("%+v %v", out, err)
	}
	for _, name := range []string{"E0_N0.rd5", "E0_N0.rd5.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("file left", name, err)
		}
	}
}

func TestDownloadSegmentsAcceptsSignedVersionRange(t *testing.T) {
	for _, version := range []int{256, 32767} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			body := osmtest.SegmentBody(version, 200, 0)
			srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
			out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, t.TempDir(), SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, version), BaseURL: srv.URL, Client: client})
			if err != nil || out[0].Outcome != CellDownloaded || out[0].Bytes != 200 {
				t.Fatalf("%+v %v", out, err)
			}
		})
	}
}

func TestDownloadSegmentsUnknownLengthChecksFinalIndex(t *testing.T) {
	body := osmtest.SegmentBody(10, 1500, 0)[:1200]
	srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.(http.Flusher).Flush(); _, _ = w.Write(body) })
	dir := t.TempDir()
	out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Attempts: 1})
	if err != nil || out[0].Outcome != CellFailed || !strings.Contains(out[0].Err.Error(), "index exceeds file length") {
		t.Fatalf("%+v %v", out, err)
	}
	for _, name := range []string{"E0_N0.rd5", "E0_N0.rd5.tmp"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("file left", name, err)
		}
	}
}

func TestDownloadSegmentsFooterBounds(t *testing.T) {
	for _, remaining := range []int{0, 1, 111, 112, 113} {
		t.Run(fmt.Sprint(remaining), func(t *testing.T) {
			body := append(osmtest.SegmentBody(10, 200, 0), make([]byte, remaining)...)
			var requests atomic.Int32
			srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); _, _ = w.Write(body) })
			dir := t.TempDir()
			path := filepath.Join(dir, "E0_N0.rd5")
			old := osmtest.SegmentBody(10, 300, 'x')
			if err := os.WriteFile(path, old, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Replace: true, RetryDelay: time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			valid := remaining == 0 || remaining >= 112
			want := CellFailed
			wantBody := old
			attempts := int32(2)
			if valid {
				want = CellDownloaded
				wantBody = body
				attempts = 1
			}
			if out[0].Outcome != want || requests.Load() != attempts {
				t.Fatalf("%+v requests=%d", out, requests.Load())
			}
			if !valid {
				if _, ok := errors.AsType[*SegmentVersionError](out[0].Err); ok {
					t.Fatal("partial footer misclassified as version mismatch")
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, wantBody) {
				t.Fatal("unexpected destination content", err)
			}
			if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("temporary file left", err)
			}
			// The same bounds apply to already installed files.
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := CheckSegmentFile(path, 10); (err == nil) != valid {
				t.Fatalf("installed file error=%v valid=%t", err, valid)
			}
		})
	}
}

func TestDownloadSegmentsKnownMissingOnReplacementFailure(t *testing.T) {
	for _, status := range []int{200, 500} {
		for _, present := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/%t", status, present), func(t *testing.T) {
				dir := t.TempDir()
				if present {
					if err := os.WriteFile(filepath.Join(dir, "E0_N0.rd5"), osmtest.SegmentBody(10, 200, 0), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				srv, client := segmentTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
					_, _ = w.Write(osmtest.SegmentBody(11, 200, 0))
				})
				out, err := DownloadSegments(context.Background(), []string{"E0_N0"}, dir, SegmentDownloadOptions{ProfilesDir: osmtest.ProfilesDir(t, 10), BaseURL: srv.URL, Client: client, Replace: true, Attempts: 1})
				if err != nil || out[0].Outcome != CellFailed || out[0].KnownMissing == present || out[0].ExistingInvalid {
					t.Fatalf("%+v %v", out, err)
				}
			})
		}
	}
}

func TestDownloadSegmentCellStatFailureDoesNotInventFileState(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := downloadSegmentCell(context.Background(), SegmentDownloadOptions{}, 10, "E0_N0", blocker)
	if out.Outcome != CellFailed || out.Err == nil || errors.Is(out.Err, os.ErrNotExist) || out.ExistingInvalid || out.KnownMissing || out.Bytes != 0 {
		t.Fatalf("unknown local state: %+v", out)
	}
}

func TestParseBRouterTileID(t *testing.T) {
	for id, want := range map[string][2]int{"E5_N45": {5, 45}, "W75_S5": {-75, -5}, "E0_N0": {0, 0}, "W180_S90": {-180, -90}, "E175_N85": {175, 85}} {
		if lon, lat, ok := ParseBRouterTileID(id); !ok || [2]int{lon, lat} != want {
			t.Errorf("%s: %d, %d, %v", id, lon, lat, ok)
		}
	}
	for _, id := range []string{"", "E5_N45.backup", "E05_N45", "W0_N45", "E7_N45", "E180_N0", "E5_N90", "e5_n45", "E005N45"} {
		if _, _, ok := ParseBRouterTileID(id); ok {
			t.Errorf("%q accepted", id)
		}
	}
}
