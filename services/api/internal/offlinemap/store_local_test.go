package offlinemap

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

func writeScratch(t *testing.T, dir string, name string, data []byte) string {
	t.Helper()
	scratch := ScratchDir(dir)
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(scratch, name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewLocalStore_NeedsAbsoluteDir(t *testing.T) {
	for _, d := range []string{"", "relative/dir"} {
		if _, err := NewLocalStore(d); err == nil {
			t.Fatalf("NewLocalStore(%q) succeeded", d)
		}
	}
}

func TestLocalStore_PutOpenListDelete(t *testing.T) {
	dir := t.TempDir()
	s, err := NewLocalStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key := "cells/6-33-22/20261207-5.pmtiles"
	archive := buildTestArchive(t, zoomTiles(8, 6, 33, 22), testArchiveOptions{})

	if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open before put: %v", err)
	}
	if objs, err := s.List(ctx, ""); err != nil || len(objs) != 0 {
		t.Fatalf("list of a missing store dir = %v, %v", objs, err)
	}

	src := writeScratch(t, dir, "build-1.tmp", archive)
	if err := s.Put(ctx, key, src); err != nil {
		t.Fatalf("put: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("scratch file still present after publish: %v", err)
	}
	obj, err := s.Open(ctx, key)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if obj.Size() != int64(len(archive)) {
		t.Fatalf("size = %d", obj.Size())
	}
	a, err := OpenArchive(ctx, key, obj)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := a.Tile(ctx, pmtiles.ZxyToID(8, 33*4+1, 22*4+2), nil); err != nil || !ok || len(got) == 0 {
		t.Fatalf("tile via local store: %v %v", ok, err)
	}
	_ = a.Close()

	// A key is never written twice.
	src2 := writeScratch(t, dir, "build-2.tmp", []byte("other"))
	if err := s.Put(ctx, key, src2); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second put: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(StoreDir(dir), "cells", "6-33-22", "20261207-5.pmtiles")); !bytes.Equal(b, archive) {
		t.Fatal("published object was replaced")
	}

	src3 := writeScratch(t, dir, "build-3.tmp", []byte("overview"))
	if err := s.Put(ctx, "overview/20261207-6.pmtiles", src3); err != nil {
		t.Fatal(err)
	}
	// Foreign files in the store directory are not listed.
	if err := os.WriteFile(filepath.Join(StoreDir(dir), "overview", "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	all, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(all))
	for _, o := range all {
		keys = append(keys, o.Key)
		if o.ModTime.IsZero() || o.Size <= 0 {
			t.Fatalf("info %+v", o)
		}
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{key, "overview/20261207-6.pmtiles"}) {
		t.Fatalf("list = %v", keys)
	}
	cells, _ := s.List(ctx, "cells/")
	if len(cells) != 1 || cells[0].Key != key {
		t.Fatalf("list cells/ = %v", cells)
	}

	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatalf("delete is not idempotent: %v", err)
	}
	if _, err := s.Open(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open after delete: %v", err)
	}
}

// TestLinkNoReplace covers the publish fallback for file systems without an
// atomic rename that refuses to replace.
func TestLinkNoReplace(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	if err := os.WriteFile(src, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := linkNoReplace(src, dst); err != nil {
		t.Fatalf("linkNoReplace: %v", err)
	}
	if b, err := os.ReadFile(dst); err != nil || string(b) != "new" {
		t.Fatalf("dst = %q, %v", b, err)
	}
	if _, err := os.Lstat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("src still present: %v", err)
	}

	// An existing destination is kept, and so is the source.
	if err := os.WriteFile(src, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := linkNoReplace(src, dst); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("linkNoReplace onto an existing file: %v, want fs.ErrExist", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "new" {
		t.Fatalf("dst replaced: %q", b)
	}
	if _, err := os.Lstat(src); err != nil {
		t.Fatalf("src removed after a refused move: %v", err)
	}
}

func TestLocalStore_RejectsNonCanonicalKeys(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewLocalStore(dir)
	ctx := context.Background()
	src := writeScratch(t, dir, "x.tmp", []byte("x"))
	for _, key := range []string{
		"../escape/20261207-1.pmtiles",
		"cells/6-33-22/../../20261207-1.pmtiles",
		"cells/6-064-22/20261207-1.pmtiles",
		"/overview/20261207-1.pmtiles",
		"overview/2026120-1.pmtiles",
	} {
		if err := s.Put(ctx, key, src); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("put %q: %v", key, err)
		}
		if _, err := s.Open(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("open %q: %v", key, err)
		}
		if err := s.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("delete %q: %v", key, err)
		}
	}
}

func TestLocalStore_PutRejectsNonRegularSource(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewLocalStore(dir)
	if err := s.Put(context.Background(), "overview/20261207-1.pmtiles", t.TempDir()); err == nil {
		t.Fatal("publishing a directory succeeded")
	}
	if err := s.Put(context.Background(), "overview/20261207-1.pmtiles", filepath.Join(dir, "missing")); err == nil {
		t.Fatal("publishing a missing file succeeded")
	}
}

func TestLocalStore_Probe(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "offline-map")
	s, _ := NewLocalStore(dir)
	if err := s.Probe(context.Background()); err != nil {
		t.Fatalf("probe: %v", err)
	}
	for _, d := range []string{StoreDir(dir), ScratchDir(dir)} {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("probe left %v in %s", entries, d)
		}
	}
	if os.Getuid() == 0 {
		return // root ignores permissions
	}
	ro := filepath.Join(t.TempDir(), "ro")
	if err := os.MkdirAll(StoreDir(ro), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
	s2, _ := NewLocalStore(ro)
	if err := s2.Probe(context.Background()); err == nil {
		t.Fatal("probe of a read-only directory succeeded")
	}
}

func TestOpenFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := OpenFile(filepath.Join(dir, "basemap.pmtiles")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := OpenFile(dir); err == nil {
		t.Fatal("directory opened as an object")
	}
	p := filepath.Join(dir, "basemap.pmtiles")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	obj, err := OpenFile(p)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	b := make([]byte, 5)
	n, err := obj.ReadAtContext(context.Background(), b, 1)
	if n != 2 || err == nil {
		t.Fatalf("short read: %d %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := obj.ReadAtContext(ctx, b, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
}

func TestNewStore(t *testing.T) {
	local, err := NewStore(StoreConfig{Kind: StoreKindLocal, Dir: "/data/offline-map"})
	if err != nil || local.Kind() != StoreKindLocal {
		t.Fatalf("local: %v %v", local, err)
	}
	s3, err := NewStore(StoreConfig{Kind: StoreKindS3, S3: S3Config{
		Endpoint:  "http://127.0.0.1:1",
		AccessKey: "a",
		SecretKey: "b",
		Bucket:    "skadia-offline-map",
	}})
	if err != nil || s3.Kind() != StoreKindS3 || s3.(*S3Store).Bucket() != "skadia-offline-map" {
		t.Fatalf("s3: %v %v", s3, err)
	}
	if _, err := NewStore(StoreConfig{Kind: StoreKindS3}); err == nil {
		t.Fatal("s3 without endpoint succeeded")
	}
	if _, err := NewStore(StoreConfig{Kind: "auto"}); err == nil {
		t.Fatal("unresolved kind succeeded")
	}
}
