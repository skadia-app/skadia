package offlinemap

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseCellID(t *testing.T) {
	for _, s := range []string{"6/0/0", "6/63/63", "6/9/10", "6/34/21"} {
		c, err := ParseCellID(s)
		if err != nil {
			t.Fatalf("ParseCellID(%q): %v", s, err)
		}
		if c.String() != s {
			t.Fatalf("round trip %q -> %q", s, c.String())
		}
		if !c.Valid() {
			t.Fatalf("%q not valid", s)
		}
	}
	for _, s := range []string{"", "6", "6/", "6/1", "6/1/", "6//1", "6/64/0", "6/0/64", "6/07/1", "6/1/01",
		"6/-1/0", "6/+1/0", "7/1/1", "6/1/1/1", " 6/1/1", "6/1/1 ", "overview", "6/a/0", "6/99999999999999999999/0"} {
		if _, err := ParseCellID(s); !errors.Is(err, ErrInvalidCellID) {
			t.Fatalf("ParseCellID(%q) err = %v, want ErrInvalidCellID", s, err)
		}
	}
	if (CellID{X: 64}).Valid() || (CellID{Y: 64}).Valid() {
		t.Fatal("cell outside the grid reported valid")
	}
}

func TestParseKey(t *testing.T) {
	valid := map[string]Key{
		"overview/20261207-1.pmtiles":          {Overview: true, Build: "20261207", Rev: 1},
		"overview/20261207-0.pmtiles":          {Overview: true, Build: "20261207", Rev: 0},
		"cells/6-34-21/20261207-17.pmtiles":    {Cell: CellID{X: 34, Y: 21}, Build: "20261207", Rev: 17},
		"cells/6-0-63/19991231-123456.pmtiles": {Cell: CellID{X: 0, Y: 63}, Build: "19991231", Rev: 123456},
		"cells/6-0-0/20261207-9223372036854775807.pmtiles": {
			Cell: CellID{}, Build: "20261207", Rev: 1<<63 - 1,
		},
	}
	for s, want := range valid {
		k, err := ParseKey(s)
		if err != nil {
			t.Fatalf("ParseKey(%q): %v", s, err)
		}
		if k != want {
			t.Fatalf("ParseKey(%q) = %+v, want %+v", s, k, want)
		}
		if k.String() != s {
			t.Fatalf("round trip %q -> %q", s, k.String())
		}
		if !k.Valid() {
			t.Fatalf("%q not valid", s)
		}
	}
	for _, s := range []string{
		"", "overview", "overview/", "overview/20261207-1", "overview/20261207-1.mbtiles",
		"overview/2026120-1.pmtiles", "overview/2026-12-07-1.pmtiles", "overview/20261207-01.pmtiles",
		"overview/20261207-.pmtiles", "overview/20261207-+1.pmtiles", "overview/20261207-1.pmtiles/",
		"overview/x/20261207-1.pmtiles", "overview/20261207-1/x.pmtiles", "/overview/20261207-1.pmtiles",
		"Overview/20261207-1.pmtiles", "cells/20261207-1.pmtiles", "cells/6-1/20261207-1.pmtiles",
		"cells/6-64-0/20261207-1.pmtiles", "cells/6-0-64/20261207-1.pmtiles", "cells/6-01-0/20261207-1.pmtiles",
		"cells/7-1-1/20261207-1.pmtiles", "cells/6-1-1-1/20261207-1.pmtiles", "cells/../20261207-1.pmtiles",
		"cells/6-1-1/../20261207-1.pmtiles", "cells/6-1-1/20261207-1.pmtiles/x", "cellsx/6-1-1/20261207-1.pmtiles",
		"cells/6-1-1/20261207-9223372036854775808.pmtiles", `cells\6-1-1\20261207-1.pmtiles`,
	} {
		if _, err := ParseKey(s); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("ParseKey(%q) err = %v, want ErrInvalidKey", s, err)
		}
	}
	k := Key{Cell: CellID{X: 3, Y: 4}, Build: "20261207", Rev: 2}
	if k.CellName() != "6/3/4" || (Key{Overview: true}).CellName() != OverviewID {
		t.Fatalf("CellName: %q", k.CellName())
	}
	for _, bad := range []Key{
		{Overview: true, Build: "2026120", Rev: 1},
		{Overview: true, Build: "20261207", Rev: -1},
		{Cell: CellID{X: 64}, Build: "20261207", Rev: 1},
	} {
		if bad.Valid() {
			t.Fatalf("%+v reported valid", bad)
		}
	}
}

func TestCellOfTile(t *testing.T) {
	for z := range uint8(CellZoom + 1) {
		if _, ok := CellOfTile(z, 0, 0); ok {
			t.Fatalf("z%d tile assigned to a cell", z)
		}
	}
	cases := []struct {
		z    uint8
		x, y uint32
		want CellID
	}{
		{7, 0, 0, CellID{0, 0}},
		{7, 127, 127, CellID{63, 63}},
		{7, 69, 43, CellID{34, 21}},
		{15, 1<<15 - 1, 0, CellID{63, 0}},
		{15, 34<<9 + 511, 21 << 9, CellID{34, 21}},
	}
	for _, c := range cases {
		got, ok := CellOfTile(c.z, c.x, c.y)
		if !ok || got != c.want {
			t.Fatalf("CellOfTile(%d,%d,%d) = %v %v, want %v", c.z, c.x, c.y, got, ok, c.want)
		}
	}
}

func TestManifestAccessors(t *testing.T) {
	var nilManifest *Manifest
	if nilManifest.Managed() || nilManifest.MaxZoom() != CellZoom {
		t.Fatal("nil manifest")
	}
	if _, ok := nilManifest.Cell(CellID{}); ok {
		t.Fatal("nil manifest has a cell")
	}
	m := &Manifest{Cells: map[CellID]Entry{}}
	if m.Managed() || m.MaxZoom() != CellZoom {
		t.Fatal("empty manifest")
	}
	m.Overview = &Entry{MaxZoom: 6}
	m.Cells[CellID{1, 2}] = Entry{MaxZoom: 13}
	m.Cells[CellID{1, 3}] = Entry{MaxZoom: 10}
	if !m.Managed() || m.MaxZoom() != 13 {
		t.Fatalf("managed=%v maxzoom=%d", m.Managed(), m.MaxZoom())
	}
	if e, ok := m.Cell(CellID{1, 3}); !ok || e.MaxZoom != 10 {
		t.Fatalf("Cell: %+v %v", e, ok)
	}
}

func TestManifestAdd(t *testing.T) {
	s := func(v string) *string { return &v }
	z := func(v int16) *int16 { return &v }
	size := int64(42)
	m := &Manifest{Cells: map[CellID]Entry{}}
	if err := m.add("overview", s("overview/20261207-1.pmtiles"), s("20261207"), z(6), &size); err != nil {
		t.Fatalf("overview: %v", err)
	}
	if err := m.add("6/2/3", s("cells/6-2-3/20261207-2.pmtiles"), s("20261207"), z(13), nil); err != nil {
		t.Fatalf("cell: %v", err)
	}
	if m.Overview == nil || m.Overview.SizeBytes != 42 || m.Cells[CellID{2, 3}].MaxZoom != 13 {
		t.Fatalf("manifest = %+v", m)
	}
	for name, err := range map[string]error{
		"foreign key":      m.add("6/2/4", s("cells/6-2-3/20261207-2.pmtiles"), s("20261207"), z(13), nil),
		"cell z6":          m.add("6/2/4", s("cells/6-2-4/20261207-2.pmtiles"), s("20261207"), z(6), nil),
		"cell z16":         m.add("6/2/4", s("cells/6-2-4/20261207-2.pmtiles"), s("20261207"), z(16), nil),
		"overview z7":      m.add("overview", s("overview/20261207-1.pmtiles"), s("20261207"), z(7), nil),
		"missing zoom":     m.add("6/2/4", s("cells/6-2-4/20261207-2.pmtiles"), s("20261207"), nil, nil),
		"missing build":    m.add("6/2/4", s("cells/6-2-4/20261207-2.pmtiles"), nil, z(10), nil),
		"unparsable key":   m.add("6/2/4", s("cells/6-2-4/../x.pmtiles"), s("20261207"), z(10), nil),
		"overview in cell": m.add("6/2/4", s("overview/20261207-1.pmtiles"), s("20261207"), z(6), nil),
		"other build":      m.add("6/2/4", s("cells/6-2-4/20261207-2.pmtiles"), s("20261208"), z(10), nil),
		"overview build":   m.add("overview", s("overview/20261207-3.pmtiles"), s("20261130"), z(6), nil),
	} {
		if err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if len(m.Cells) != 1 {
		t.Fatalf("invalid rows changed the manifest: %d cells", len(m.Cells))
	}
}

// fakeClock is a settable clock safe for concurrent use.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// fakeManifestDB counts revision and full loads and can block or fail them.
type fakeManifestDB struct {
	rev      atomic.Int64
	revCalls atomic.Int32
	allCalls atomic.Int32
	fail     atomic.Bool
	gate     chan struct{} // when set, every load waits for a receive from it
}

var errFakeDB = errors.New("fake db down")

func (f *fakeManifestDB) wait(ctx context.Context) error {
	if f.gate == nil {
		return nil
	}
	select {
	case <-f.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeManifestDB) loader(clock *fakeClock) *ManifestLoader {
	l := NewManifestLoader(nil, ManifestLoaderOptions{Now: clock.Now})
	l.loadRev = func(ctx context.Context) (int64, error) {
		f.revCalls.Add(1)
		if err := f.wait(ctx); err != nil {
			return 0, err
		}
		if f.fail.Load() {
			return 0, errFakeDB
		}
		return f.rev.Load(), nil
	}
	l.loadAll = func(ctx context.Context) (*Manifest, error) {
		f.allCalls.Add(1)
		if err := f.wait(ctx); err != nil {
			return nil, err
		}
		if f.fail.Load() {
			return nil, errFakeDB
		}
		return &Manifest{Rev: f.rev.Load(), Cells: map[CellID]Entry{}}, nil
	}
	return l
}

func TestManifestLoader_ChecksRevisionAtMostEveryInterval(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{}
	db.rev.Store(3)
	l := db.loader(clock)

	m1, err := l.Get(ctx)
	if err != nil || m1.Rev != 3 {
		t.Fatalf("first Get: %+v %v", m1, err)
	}
	if db.allCalls.Load() != 1 || db.revCalls.Load() != 0 {
		t.Fatalf("first load: all=%d rev=%d", db.allCalls.Load(), db.revCalls.Load())
	}

	clock.Advance(ManifestCheckInterval - time.Second)
	if m, _ := l.Get(ctx); m != m1 || db.revCalls.Load() != 0 {
		t.Fatalf("checked before the interval: rev calls %d", db.revCalls.Load())
	}

	clock.Advance(2 * time.Second)
	if m, _ := l.Get(ctx); m != m1 {
		t.Fatal("unchanged revision replaced the manifest")
	}
	if db.revCalls.Load() != 1 || db.allCalls.Load() != 1 {
		t.Fatalf("unchanged check: all=%d rev=%d", db.allCalls.Load(), db.revCalls.Load())
	}

	db.rev.Store(4)
	clock.Advance(ManifestCheckInterval + time.Second)
	m2, err := l.Get(ctx)
	if err != nil || m2.Rev != 4 || m2 == m1 {
		t.Fatalf("changed revision: %+v %v", m2, err)
	}
	if db.revCalls.Load() != 2 || db.allCalls.Load() != 2 {
		t.Fatalf("changed check: all=%d rev=%d", db.allCalls.Load(), db.revCalls.Load())
	}
}

func TestManifestLoader_ReloadChecksImmediately(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{}
	db.rev.Store(1)
	l := db.loader(clock)
	if _, err := l.Get(ctx); err != nil {
		t.Fatal(err)
	}
	db.rev.Store(2)
	clock.Advance(time.Millisecond)
	m, err := l.Reload(ctx)
	if err != nil || m.Rev != 2 {
		t.Fatalf("Reload: %+v %v", m, err)
	}
	// The reload counts as a check: Get within the interval does not ask.
	calls := db.revCalls.Load()
	if m, _ := l.Get(ctx); m.Rev != 2 || db.revCalls.Load() != calls {
		t.Fatal("Get after Reload asked again")
	}
}

func TestManifestLoader_SharesOneCheck(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{gate: make(chan struct{})}
	db.rev.Store(7)
	l := db.loader(clock)

	const callers = 16
	var wg sync.WaitGroup
	results := make(chan *Manifest, callers)
	for range callers {
		wg.Go(func() {
			m, err := l.Get(ctx)
			if err != nil {
				t.Errorf("Get: %v", err)
			}
			results <- m
		})
	}
	// Let every caller reach the wait, then release the single load.
	waitFor(t, func() bool { return db.allCalls.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	db.gate <- struct{}{}
	wg.Wait()
	close(results)
	var first *Manifest
	for m := range results {
		if first == nil {
			first = m
		}
		if m == nil || m != first {
			t.Fatal("callers got different manifests")
		}
	}
	if db.allCalls.Load() != 1 {
		t.Fatalf("loads = %d, want 1", db.allCalls.Load())
	}
}

func TestManifestLoader_StaleManifestDuringCheck(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{}
	db.rev.Store(1)
	l := db.loader(clock)
	m1, err := l.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}

	db.gate = make(chan struct{})
	db.rev.Store(2)
	clock.Advance(ManifestCheckInterval + time.Second)
	reloaded := make(chan *Manifest, 1)
	go func() {
		m, _ := l.Reload(ctx)
		reloaded <- m
	}()
	waitFor(t, func() bool { return db.revCalls.Load() == 1 })
	// A check is running: Get does not wait for it.
	if m, err := l.Get(ctx); err != nil || m != m1 {
		t.Fatalf("Get during check: %+v %v", m, err)
	}
	db.gate <- struct{}{} // revision
	db.gate <- struct{}{} // rows
	if m := <-reloaded; m == nil || m.Rev != 2 {
		t.Fatalf("Reload: %+v", m)
	}
}

func TestManifestLoader_ReloadWaitsForAFreshCheck(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{}
	db.rev.Store(1)
	l := db.loader(clock)
	if _, err := l.Get(ctx); err != nil {
		t.Fatal(err)
	}

	// A check starts before the key went missing ...
	db.gate = make(chan struct{})
	clock.Advance(ManifestCheckInterval + time.Second)
	go func() { _, _ = l.Get(ctx) }()
	waitFor(t, func() bool { return db.revCalls.Load() == 1 })

	// ... and the reload after it must not take that check's result.
	clock.Advance(time.Second)
	reloaded := make(chan *Manifest, 1)
	go func() {
		m, _ := l.Reload(ctx)
		reloaded <- m
	}()
	time.Sleep(20 * time.Millisecond)
	db.gate <- struct{}{} // old check: revision 1, unchanged
	// The fresh check starts only after the old one read its revision.
	waitFor(t, func() bool { return db.revCalls.Load() == 2 })
	db.rev.Store(2)
	db.gate <- struct{}{} // fresh check: revision 2
	db.gate <- struct{}{} // fresh check: rows
	if m := <-reloaded; m == nil || m.Rev != 2 {
		t.Fatalf("Reload took the earlier check: %+v", m)
	}
}

func TestManifestLoader_Errors(t *testing.T) {
	ctx := context.Background()
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{}
	db.fail.Store(true)
	l := db.loader(clock)

	if _, err := l.Get(ctx); !errors.Is(err, errFakeDB) {
		t.Fatalf("first Get err = %v", err)
	}
	// The failure is not retried before the interval.
	if _, err := l.Get(ctx); !errors.Is(err, errFakeDB) || db.allCalls.Load() != 1 {
		t.Fatalf("retried within the interval: calls=%d err=%v", db.allCalls.Load(), err)
	}
	db.fail.Store(false)
	clock.Advance(ManifestCheckInterval + time.Second)
	m1, err := l.Get(ctx)
	if err != nil || m1 == nil {
		t.Fatalf("Get after recovery: %v", err)
	}

	// With a manifest, a failed check keeps serving it; Reload reports it.
	db.fail.Store(true)
	clock.Advance(ManifestCheckInterval + time.Second)
	if m, err := l.Get(ctx); err != nil || m != m1 {
		t.Fatalf("Get with failed check: %+v %v", m, err)
	}
	clock.Advance(time.Millisecond)
	if _, err := l.Reload(ctx); !errors.Is(err, errFakeDB) {
		t.Fatalf("Reload err = %v", err)
	}
}

func TestManifestLoader_CallerContext(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_000_000, 0)}
	db := &fakeManifestDB{gate: make(chan struct{})}
	l := db.loader(clock)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := l.Get(ctx)
		done <- err
	}()
	waitFor(t, func() bool { return db.allCalls.Load() == 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Get err = %v", err)
	}
	// The shared check was not cancelled with the caller.
	db.gate <- struct{}{}
	m, err := l.Get(context.Background())
	if err != nil || m == nil {
		t.Fatalf("Get after the cancelled caller: %+v %v", m, err)
	}
	if db.allCalls.Load() != 1 {
		t.Fatalf("loads = %d, want 1", db.allCalls.Load())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}
