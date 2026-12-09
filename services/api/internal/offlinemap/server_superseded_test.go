package offlinemap

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// closeCountingStore wraps a Store and counts the closes of the objects it
// opened, per key. An Open of a gated key waits until the gate is closed.
type closeCountingStore struct {
	Store
	mu     sync.Mutex
	closes map[string]int
	gates  map[string]chan struct{}
	opened map[string]chan struct{} // closed once the gated key's Open was entered
}

func newCloseCountingStore(s Store) *closeCountingStore {
	return &closeCountingStore{Store: s, closes: map[string]int{}, gates: map[string]chan struct{}{}, opened: map[string]chan struct{}{}}
}

// gate makes the next Opens of key wait; the returned channel is closed
// when one entered Open, release lets them continue.
func (s *closeCountingStore) gate(key string) (entered <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, e := make(chan struct{}), make(chan struct{})
	s.gates[key], s.opened[key] = g, e
	return e, func() { close(g) }
}

func (s *closeCountingStore) Open(ctx context.Context, key string) (Object, error) {
	s.mu.Lock()
	g, e := s.gates[key], s.opened[key]
	delete(s.gates, key)
	s.mu.Unlock()
	if g != nil {
		close(e)
		<-g
	}
	obj, err := s.Store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	return &closeCountingObject{Object: obj, onClose: func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closes[key]++
	}}, nil
}

func (s *closeCountingStore) closeCount(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes[key]
}

type closeCountingObject struct {
	Object
	once    sync.Once
	onClose func()
}

func (o *closeCountingObject) Close() error {
	o.once.Do(o.onClose)
	return o.Object.Close()
}

// openDeletedFiles returns the files of dir that this process still holds
// open although they were deleted (Linux only).
func openDeletedFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	var out []string
	for _, e := range ents {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.HasPrefix(target, dir) && strings.HasSuffix(target, " (deleted)") {
			out = append(out, target)
		}
	}
	return out
}

type supersededFixture struct {
	s     *Server
	local *LocalStore
	store *closeCountingStore
	src   *fakeManifestSource
	clock *fakeClock
	dir   string
}

// newSupersededFixture returns a server over a local store with the
// overview and the cell 6/33/22 published at revision 1. withHook false
// installs the manifest loader without the change notification, the
// behaviour before archives of superseded keys were forgotten.
func newSupersededFixture(t *testing.T, withHook bool) *supersededFixture {
	t.Helper()
	dir := t.TempDir()
	local, err := NewLocalStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &supersededFixture{local: local, store: newCloseCountingStore(local), src: &fakeManifestSource{}, clock: &fakeClock{t: time.Unix(1_800_000_000, 0)}, dir: dir}
	f.publish(t, overviewKey(1), overviewArchive(t))
	f.publish(t, cellKey(testCell, 1), cellArchive(t, "cell"))
	f.src.set(testManifest(1, map[CellID]Key{testCell: cellKey(testCell, 1)}))
	f.s = NewServer(ServerConfig{Store: f.store, Now: f.clock.Now})
	f.src.install(f.s, f.clock)
	if !withHook {
		f.s.manifests.onChange = nil
	}
	t.Cleanup(func() { _ = f.s.Close() })
	return f
}

func (f *supersededFixture) publish(t *testing.T, k Key, data []byte) {
	t.Helper()
	src := writeScratch(t, f.dir, strings.ReplaceAll(k.String(), "/", "_"), data)
	if err := f.local.Put(context.Background(), k.String(), src); err != nil {
		t.Fatalf("publish %s: %v", k, err)
	}
}

// manifestWithOverview is testManifest with the overview published under
// overviewRev.
func manifestWithOverview(rev, overviewRev int64, cells map[CellID]Key) *Manifest {
	m := testManifest(rev, cells)
	m.Overview = &Entry{Key: overviewKey(overviewRev), Build: "20261207", MaxZoom: 6}
	return m
}

// replaceOverview publishes a new overview at revision 2, switches the
// manifest to it, lets the server see the change and deletes the old
// overview from the store, as the store cleanup does after its grace period.
func (f *supersededFixture) replaceOverview(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	f.publish(t, overviewKey(2), overviewArchive(t))
	f.src.set(manifestWithOverview(2, 2, map[CellID]Key{testCell: cellKey(testCell, 1)}))
	f.clock.Advance(ManifestCheckInterval + time.Second)
	if tile, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil || tile.Rev != managedRev(2) {
		t.Fatalf("tile after the change: %+v %v", tile, err)
	}
	if err := f.local.Delete(ctx, overviewKey(1).String()); err != nil {
		t.Fatal(err)
	}
}

func TestServer_ManifestChangeClosesSupersededArchives(t *testing.T) {
	f := newSupersededFixture(t, true)
	ctx := context.Background()
	old, cell := overviewKey(1).String(), cellKey(testCell, 1).String()
	// Open both archives.
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil {
		t.Fatal(err)
	}

	f.replaceOverview(t)

	if n := f.store.closeCount(old); n != 1 {
		t.Fatalf("superseded overview closed %d times, want 1", n)
	}
	if n := f.store.closeCount(cell); n != 0 {
		t.Fatalf("unchanged cell archive closed %d times, want 0", n)
	}
	if n := f.store.closeCount(overviewKey(2).String()); n != 0 {
		t.Fatalf("new overview closed %d times, want 0", n)
	}
	if runtime.GOOS == "linux" {
		if open := openDeletedFiles(t, f.dir); len(open) != 0 {
			t.Fatalf("deleted archives still open: %v", open)
		}
	}
	// The unchanged cell is still served from its cached archive.
	before := f.store.closeCount(cell)
	if tile, err := f.s.Tile(ctx, 8, 132, 88, true); err != nil || tileSrc(t, tile) != "cell-z8" || f.store.closeCount(cell) != before {
		t.Fatalf("cell after the change: %v", err)
	}
}

// TestServer_ManifestChangeWithoutForgetKeepsDeletedFileOpen is the
// negative control: without the change notification the superseded
// archive stays open after its file was deleted.
func TestServer_ManifestChangeWithoutForgetKeepsDeletedFileOpen(t *testing.T) {
	f := newSupersededFixture(t, false)
	if _, err := f.s.Tile(context.Background(), 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}

	f.replaceOverview(t)

	if n := f.store.closeCount(overviewKey(1).String()); n != 0 {
		t.Fatalf("superseded overview closed %d times without the notification", n)
	}
	if runtime.GOOS == "linux" {
		if open := openDeletedFiles(t, f.dir); len(open) != 1 {
			t.Fatalf("open deleted archives = %v, want the superseded overview", open)
		}
	}
}

// TestServer_SupersededArchiveOpenedDuringChange covers a request that
// opens an archive of the old manifest while the manifest changes: its open
// finishes after the change forgot the key, so the request itself must drop
// the archive again.
func TestServer_SupersededArchiveOpenedDuringChange(t *testing.T) {
	f := newSupersededFixture(t, true)
	ctx := context.Background()
	cell := cellKey(testCell, 1).String()
	// Revision 1 is loaded; the cell archive is not open yet.
	if _, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil {
		t.Fatal(err)
	}
	entered, release := f.store.gate(cell)
	slow := make(chan error, 1)
	go func() {
		_, err := f.s.Tile(ctx, 8, 132, 88, true)
		slow <- err
	}()
	<-entered

	// Revision 2 replaces the cell while that open runs.
	f.publish(t, cellKey(testCell, 2), cellArchive(t, "cell2"))
	f.src.set(testManifest(2, map[CellID]Key{testCell: cellKey(testCell, 2)}))
	f.clock.Advance(ManifestCheckInterval + time.Second)
	if tile, err := f.s.Tile(ctx, 0, 0, 0, true); err != nil || tile.Rev != managedRev(2) {
		t.Fatalf("tile after the change: %+v %v", tile, err)
	}
	release()
	if err := <-slow; err != nil {
		t.Fatalf("request under the old manifest: %v", err)
	}

	if n := f.store.closeCount(cell); n != 1 {
		t.Fatalf("superseded cell archive closed %d times, want 1", n)
	}
	if n, _ := f.s.archives.Stats(); n != 1 {
		t.Fatalf("%d archives cached, want only the overview", n)
	}
}

func TestSupersededKeys(t *testing.T) {
	other := CellID{X: 40, Y: 22}
	old := testManifest(1, map[CellID]Key{testCell: cellKey(testCell, 1), other: cellKey(other, 1)})
	same := testManifest(2, map[CellID]Key{testCell: cellKey(testCell, 1), other: cellKey(other, 1)})
	if got := supersededKeys(old, same); len(got) != 0 {
		t.Fatalf("unchanged keys superseded: %v", got)
	}
	next := manifestWithOverview(3, 3, map[CellID]Key{testCell: cellKey(testCell, 3)})
	got := supersededKeys(old, next)
	want := map[string]bool{overviewKey(1).String(): true, cellKey(testCell, 1).String(): true, cellKey(other, 1).String(): true}
	if len(got) != len(want) {
		t.Fatalf("superseded = %v, want %v", got, want)
	}
	for _, k := range got {
		if !want[k] {
			t.Fatalf("superseded = %v, want %v", got, want)
		}
	}
	noOverview := &Manifest{Rev: 4, Cells: map[CellID]Entry{}}
	if got := supersededKeys(next, noOverview); len(got) != 2 {
		t.Fatalf("removing everything superseded %v", got)
	}
	if got := supersededKeys(nil, next); got != nil {
		t.Fatalf("first manifest superseded %v", got)
	}
}
