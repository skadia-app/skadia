package offlinemap

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

// synthArchive is a synthetic upstream build: every tile of zoom 0–6 plus
// the tiles of some cells up to a max zoom. Some tiles share one content
// (stored once, in runs where consecutive), the rest have their own.
type synthArchive struct {
	data  []byte
	tiles map[uint64][]byte // tile id -> stored (gzipped) bytes
}

type synthOptions struct {
	cells    []CellID
	maxZoom  uint8
	version  string // metadata schema version
	leafSize int    // entries per leaf directory
}

func synthContent(z uint8, x, y uint32) string {
	if (x*7+y*3)%4 == 0 {
		return "water" // shared by many tiles of every zoom
	}
	return fmt.Sprintf("tile %d/%d/%d", z, x, y)
}

var (
	gzipTileMu sync.Mutex
	gzipTileW  *gzip.Writer
)

func gzipTile(t testing.TB, s string) []byte {
	t.Helper()
	rng := rand.New(rand.NewPCG(uint64(len(s)), uint64(s[len(s)-1])))
	pad := make([]byte, 120+len(s)%50)
	for i := range pad {
		pad[i] = byte(rng.Uint32())
	}
	gzipTileMu.Lock()
	defer gzipTileMu.Unlock()
	var b bytes.Buffer
	if gzipTileW == nil {
		gzipTileW = gzip.NewWriter(&b)
	} else {
		gzipTileW.Reset(&b)
	}
	if _, err := gzipTileW.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if _, err := gzipTileW.Write(pad); err != nil {
		t.Fatal(err)
	}
	if err := gzipTileW.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var (
	synthCacheMu sync.Mutex
	synthCache   = map[string]synthArchive{}
)

// buildSynthArchive returns the archive of o, built once per test binary
// (callers must not modify it).
func buildSynthArchive(t testing.TB, o synthOptions) synthArchive {
	t.Helper()
	key := fmt.Sprintf("%v", o)
	synthCacheMu.Lock()
	defer synthCacheMu.Unlock()
	if a, ok := synthCache[key]; ok {
		return a
	}
	a := buildSynthArchiveUncached(t, o)
	synthCache[key] = a
	return a
}

func buildSynthArchiveUncached(t testing.TB, o synthOptions) synthArchive {
	t.Helper()
	if o.version == "" {
		o.version = "4.15.2"
	}
	if o.leafSize == 0 {
		o.leafSize = 50
	}
	var ids []uint64
	for id := range zoomStart(CellZoom + 1) {
		ids = append(ids, id)
	}
	for _, c := range o.cells {
		for z := uint8(MinCellTileZoom); z <= o.maxZoom; z++ {
			lo, hi := CellRange(c, z)
			for id := lo; id < hi; id++ {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)

	a := synthArchive{tiles: map[uint64][]byte{}}
	var data bytes.Buffer
	offsets := map[string]uint64{}
	storedBy := map[string][]byte{}
	var entries []pmtiles.EntryV3
	for _, id := range ids {
		z, x, y := pmtiles.IDToZxy(id)
		key := synthContent(z, x, y)
		off, ok := offsets[key]
		if !ok {
			storedBy[key] = gzipTile(t, key)
			off = uint64(data.Len())
			offsets[key] = off
			data.Write(storedBy[key])
		}
		stored := storedBy[key]
		a.tiles[id] = stored
		if n := len(entries); n > 0 && entries[n-1].Offset == off && entries[n-1].TileID+uint64(entries[n-1].RunLength) == id {
			entries[n-1].RunLength++
			continue
		}
		entries = append(entries, pmtiles.EntryV3{TileID: id, Offset: off, Length: uint32(len(stored)), RunLength: 1})
	}
	var leaves []byte
	var rootEntries []pmtiles.EntryV3
	for i := 0; i < len(entries); i += o.leafSize {
		chunk := entries[i:min(i+o.leafSize, len(entries))]
		b, err := pmtiles.SerializeEntries(chunk, pmtiles.Gzip)
		if err != nil {
			t.Fatal(err)
		}
		rootEntries = append(rootEntries, pmtiles.EntryV3{TileID: chunk[0].TileID, Offset: uint64(len(leaves)), Length: uint32(len(b))})
		leaves = append(leaves, b...)
	}
	root, err := pmtiles.SerializeEntries(rootEntries, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(map[string]any{
		"name": "synthetic", "version": o.version, "attribution": "synthetic test data",
		"vector_layers": []any{map[string]any{"id": "earth"}},
	}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	var addressed uint64
	for _, e := range entries {
		addressed += uint64(e.RunLength)
	}
	h := pmtiles.HeaderV3{
		SpecVersion: 3, Clustered: true,
		InternalCompression: pmtiles.Gzip, TileCompression: pmtiles.Gzip, TileType: pmtiles.Mvt,
		MinZoom: 0, MaxZoom: o.maxZoom,
		AddressedTilesCount: addressed, TileEntriesCount: uint64(len(entries)), TileContentsCount: uint64(len(offsets)),
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(root))
	off += h.RootLength
	h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
	off += h.MetadataLength
	h.LeafDirectoryOffset, h.LeafDirectoryLength = off, uint64(len(leaves))
	off += h.LeafDirectoryLength
	h.TileDataOffset, h.TileDataLength = off, uint64(data.Len())
	var out bytes.Buffer
	out.Write(pmtiles.SerializeHeader(h))
	out.Write(root)
	out.Write(meta)
	out.Write(leaves)
	out.Write(data.Bytes())
	a.data = out.Bytes()
	return a
}

// fakeUpstream is a synthetic build host: HEAD and GET with byte ranges on
// /<YYYYMMDD>.pmtiles. It counts requests, bytes and concurrency.
type fakeUpstream struct {
	t   testing.TB
	srv *httptest.Server

	mu          sync.Mutex
	builds      map[string][]byte
	heads       []string
	gets        int
	bytes       int64
	ranges      [][2]int64 // GET ranges [off, end] in order of arrival
	inflight    int
	maxInflight int
	delay       time.Duration
	// hook may answer a request itself (failure injection); it returns
	// true when it did. It runs without the lock.
	hook func(w http.ResponseWriter, r *http.Request, build string) bool
}

func newFakeUpstream(t testing.TB) *fakeUpstream {
	f := &fakeUpstream{t: t, builds: map[string][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeUpstream) set(build string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if data == nil {
		delete(f.builds, build)
	} else {
		f.builds[build] = data
	}
}

func (f *fakeUpstream) stats() (gets int, n int64, maxInflight int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets, f.bytes, f.maxInflight
}

func (f *fakeUpstream) headLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.heads)
}

func (f *fakeUpstream) serve(w http.ResponseWriter, r *http.Request) {
	build, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".pmtiles")
	if !ok {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	f.inflight++
	f.maxInflight = max(f.maxInflight, f.inflight)
	hook, delay := f.hook, f.delay
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight--
		f.mu.Unlock()
	}()
	if delay > 0 {
		time.Sleep(delay)
	}
	if hook != nil && hook(w, r, build) {
		return
	}
	f.mu.Lock()
	data, exists := f.builds[build]
	if r.Method == http.MethodHead {
		f.heads = append(f.heads, build)
	}
	f.mu.Unlock()
	if !exists {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("ETag", `"`+build+`"`)
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		return
	}
	spec, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	a, b, ok2 := strings.Cut(spec, "-")
	start, err1 := strconv.ParseInt(a, 10, 64)
	end, err2 := strconv.ParseInt(b, 10, 64)
	if !ok || !ok2 || err1 != nil || err2 != nil || start >= int64(len(data)) {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	end = min(end, int64(len(data))-1)
	f.mu.Lock()
	f.gets++
	f.bytes += end - start + 1
	f.ranges = append(f.ranges, [2]int64{start, end})
	f.mu.Unlock()
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(data[start : end+1])
}

// fakeClock is a settable clock.
type upstreamClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *upstreamClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *upstreamClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type sleepLog struct {
	mu     sync.Mutex
	sleeps []time.Duration
}

func (s *sleepLog) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.sleeps = append(s.sleeps, d)
	s.mu.Unlock()
	return ctx.Err()
}

func (s *sleepLog) log() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sleeps)
}

// testUpstream returns a client of f at the given UTC time.
func testUpstream(t testing.TB, f *fakeUpstream, now time.Time) (*Upstream, *upstreamClock, *sleepLog) {
	t.Helper()
	clock := &upstreamClock{now: now}
	sl := &sleepLog{}
	u, err := NewUpstream(UpstreamConfig{BaseURL: f.srv.URL + "/", Client: f.srv.Client(), Now: clock.Now, Sleep: sl.sleep, StallTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return u, clock, sl
}

// day returns the build id of the date d days before 2026-12-09 (a
// Wednesday).
func day(d int) string {
	return time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -d).Format("20060102")
}

var testNow = time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)

func TestUpstreamResolve(t *testing.T) {
	small := []byte("x")
	for _, tc := range []struct {
		name         string
		served       []int // days back
		build, lates string
		err          error
	}{
		{"monday preferred while served", []int{0, 1, 2, 3}, day(2), day(0), nil},
		{"newest when no monday", []int{0, 1, 3, 4}, day(0), day(0), nil},
		{"missing single days", []int{1, 3, 6}, day(1), day(1), nil},
		{"older monday within the window", []int{0, 9}, day(9), day(0), nil},
		{"monday beyond the window ignored", []int{3, 16}, day(3), day(3), nil},
		{"14-day bound", []int{15, 20}, "", "", ErrNoBuild},
		{"last day of the window", []int{14}, day(14), day(14), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeUpstream(t)
			for _, d := range tc.served {
				f.set(day(d), small)
			}
			u, _, _ := testUpstream(t, f, testNow)
			res, err := u.Resolve(context.Background())
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if res.Build != tc.build || res.Latest != tc.lates {
				t.Fatalf("resolution %+v, want build %s latest %s", res, tc.build, tc.lates)
			}
			for _, h := range f.headLog() {
				if h < day(UpstreamSearchDays) {
					t.Fatalf("probed %s beyond the %d-day bound", h, UpstreamSearchDays)
				}
			}
		})
	}
}

func TestUpstreamLatestReuse(t *testing.T) {
	f := newFakeUpstream(t)
	f.set(day(1), []byte("x"))
	u, clock, _ := testUpstream(t, f, testNow)
	ctx := context.Background()
	if b, err := u.Latest(ctx); err != nil || b != day(1) {
		t.Fatalf("latest %s, %v", b, err)
	}
	walk := len(f.headLog())
	if walk != 2 {
		t.Fatalf("first walk sent %d HEADs, want 2: %v", walk, f.headLog())
	}
	// Within the hour: one confirming HEAD, no walk, although a newer
	// build appeared.
	f.set(day(0), []byte("x"))
	clock.add(30 * time.Minute)
	if b, err := u.Latest(ctx); err != nil || b != day(1) {
		t.Fatalf("reuse: %s, %v", b, err)
	}
	if n := len(f.headLog()) - walk; n != 1 {
		t.Fatalf("reuse sent %d HEADs, want 1", n)
	}
	// No reuse across a 404: the reused build vanished.
	f.set(day(0), nil)
	f.set(day(1), nil)
	f.set(day(2), []byte("x"))
	if b, err := u.Latest(ctx); err != nil || b != day(2) {
		t.Fatalf("after 404: %s, %v", b, err)
	}
	// A 404 seen elsewhere (a download) ends the reuse too.
	f.set(day(0), []byte("x"))
	if ok, _ := u.Served(ctx, day(2)); !ok {
		t.Fatal("day 2 served")
	}
	f.set(day(2), nil)
	if ok, err := u.Served(ctx, day(2)); ok || err != nil {
		t.Fatalf("served %v, %v", ok, err)
	}
	if _, _, ok := u.LatestKnown(); ok {
		t.Fatal("a 404 of the latest build kept it")
	}
	if b, err := u.Latest(ctx); err != nil || b != day(0) {
		t.Fatalf("after forget: %s, %v", b, err)
	}
	// After the hour a new walk.
	before := len(f.headLog())
	clock.add(LatestReuse)
	if _, err := u.Latest(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(f.headLog()) - before; n != 1 {
		t.Fatalf("walk after the hour sent %d HEADs, want 1 (today served)", n)
	}
	// Seeded from storage.
	u2, _, _ := testUpstream(t, f, testNow)
	u2.SeedLatest(day(0), testNow.Add(-10*time.Minute))
	before = len(f.headLog())
	if b, err := u2.Latest(ctx); err != nil || b != day(0) || len(f.headLog())-before != 1 {
		t.Fatalf("seeded: %s, %v", b, err)
	}
}

func TestUpstreamBackoff(t *testing.T) {
	f := newFakeUpstream(t)
	f.set(day(0), []byte("x"))
	var calls int
	var mu sync.Mutex
	f.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		mu.Lock()
		defer mu.Unlock()
		calls++
		switch calls {
		case 1:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusBadGateway)
		case 3:
			w.Header().Set("Retry-After", "86400")
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			return false
		}
		return true
	}
	u, _, sl := testUpstream(t, f, testNow)
	if ok, err := u.Served(context.Background(), day(0)); !ok || err != nil {
		t.Fatalf("served %v, %v", ok, err)
	}
	if got, want := sl.log(), []time.Duration{7 * time.Second, 60 * time.Second, 15 * time.Minute}; !slices.Equal(got, want) {
		t.Fatalf("sleeps %v, want %v", got, want)
	}

	// Six failures fail the request.
	f2 := newFakeUpstream(t)
	f2.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	u2, _, sl2 := testUpstream(t, f2, testNow)
	_, err := u2.Served(context.Background(), day(0))
	if !errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got, want := sl2.log(), []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}; !slices.Equal(got, want) {
		t.Fatalf("sleeps %v, want %v", got, want)
	}

	// Other client errors are not retried.
	f3 := newFakeUpstream(t)
	f3.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	u3, _, sl3 := testUpstream(t, f3, testNow)
	if _, err := u3.Served(context.Background(), day(0)); err == nil || len(sl3.log()) != 0 {
		t.Fatalf("err = %v, sleeps %v", err, sl3.log())
	}
	if len(u3.slots) != 0 || len(u2.slots) != 0 || len(u.slots) != 0 {
		t.Fatal("a slot leaked")
	}
}

func TestUpstreamOpenSchemaAndErrors(t *testing.T) {
	f := newFakeUpstream(t)
	cells := []CellID{{33, 22}}
	f.set(day(0), buildSynthArchive(t, synthOptions{cells: cells, maxZoom: 8}).data)
	f.set(day(1), buildSynthArchive(t, synthOptions{cells: cells, maxZoom: 8, version: "5.0.1"}).data)
	u, _, _ := testUpstream(t, f, testNow)
	ctx := context.Background()
	src, err := u.Open(ctx, day(0))
	if err != nil {
		t.Fatal(err)
	}
	if src.Build() != day(0) || !src.Upstream() || src.Schema().Major != 4 || src.Size() == 0 {
		t.Fatalf("source %s %v %+v %d", src.Build(), src.Upstream(), src.Schema(), src.Size())
	}
	var me *SchemaMismatchError
	if _, err := u.Open(ctx, day(1)); !errors.Is(err, ErrSchemaMismatch) || !errors.As(err, &me) || me.Version.Major != 5 {
		t.Fatalf("schema 5: err = %v", err)
	}
	if _, err := u.Open(ctx, day(2)); !errors.Is(err, ErrBuildGone) {
		t.Fatalf("missing build: err = %v", err)
	}
	if _, err := u.Open(ctx, "2026-12-01"); err == nil {
		t.Fatal("invalid build id accepted")
	}
	// A host that ignores the range is never read.
	f.hook = func(w http.ResponseWriter, r *http.Request, build string) bool {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 1<<20))
		return true
	}
	if _, err := u.Open(ctx, day(0)); !errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatalf("range ignored: err = %v", err)
	}
	if len(u.slots) != 0 {
		t.Fatal("a slot leaked")
	}
	if _, err := NewUpstream(UpstreamConfig{BaseURL: "ftp://example.invalid"}); err == nil {
		t.Fatal("non-http base accepted")
	}
}

func TestParseRetryAfterAndContentRange(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if d := parseRetryAfter("12", now); d != 12*time.Second {
		t.Fatal(d)
	}
	if d := parseRetryAfter(now.Add(90*time.Second).Format(http.TimeFormat), now); d != 90*time.Second {
		t.Fatal(d)
	}
	for _, v := range []string{"", "-3", "soon"} {
		if d := parseRetryAfter(v, now); d != 0 {
			t.Fatal(v, d)
		}
	}
	if s, e, tot, ok := parseContentRange("bytes 10-19/100"); !ok || s != 10 || e != 19 || tot != 100 {
		t.Fatal(s, e, tot, ok)
	}
	for _, v := range []string{"", "bytes 10-19/*", "bytes 19-10/100", "bytes 10-100/100", "items 1-2/3"} {
		if _, _, _, ok := parseContentRange(v); ok {
			t.Fatal(v)
		}
	}
}

// metadataOf returns the decoded metadata of an archive (test helper).
func metadataOf(t testing.TB, data []byte) map[string]any {
	t.Helper()
	h, err := pmtiles.DeserializeHeader(data)
	if err != nil {
		t.Fatal(err)
	}
	b, err := pmtiles.DeserializeMetadataBytes(bytes.NewReader(data[h.MetadataOffset:h.MetadataOffset+h.MetadataLength]), h.InternalCompression)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
