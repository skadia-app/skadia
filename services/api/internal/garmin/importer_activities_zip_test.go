package garmin

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadFileFromZipCachedExactNamesAndArchives(t *testing.T) {
	dir := t.TempDir()
	src := NewDirSource(dir)
	const first, second = "first.zip", "second.zip"
	writeActivityTestZip(t, filepath.Join(dir, first), [][2]string{{"nested/track.gpx", "first nested"}, {"track.gpx", "root"}, {"nested/track.gpx", "duplicate"}})
	writeActivityTestZip(t, filepath.Join(dir, second), [][2]string{{"nested/track.gpx", "second nested"}})
	cache := make(map[string]activityZIP)
	defer func() {
		for _, r := range cache {
			r.reader.Close()
		}
	}()
	for _, tc := range []struct{ path, name, want string }{
		{first, "nested/track.gpx", "first nested"},
		{first, "track.gpx", "root"},
		{second, "nested/track.gpx", "second nested"},
		{first, "nested/track.gpx", "first nested"},
	} {
		got, err := readFileFromZipCached(cache, src, tc.path, tc.name)
		if err != nil || string(got) != tc.want {
			t.Fatalf("read %s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if len(cache) != 2 {
		t.Fatalf("cached archives = %d, want 2", len(cache))
	}
	if _, err := readFileFromZipCached(cache, src, first, "NESTED/track.gpx"); err == nil || !strings.Contains(err.Error(), "not found in zip") {
		t.Fatalf("missing member: %v", err)
	}
	// An already-open archive remains usable without reopening its pathname.
	if err := os.Remove(filepath.Join(dir, first)); err != nil {
		t.Fatal(err)
	}
	got, err := readFileFromZipCached(cache, src, first, "track.gpx")
	if err != nil || string(got) != "root" {
		t.Fatalf("cached reader after unlink: %q, %v", got, err)
	}
}

func TestReadFileFromZipCachedRetriesOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "late.zip")
	cache := make(map[string]activityZIP)
	defer func() {
		for _, r := range cache {
			r.reader.Close()
		}
	}()
	for _, invalid := range []string{"missing", "invalid"} {
		if invalid == "invalid" {
			if err := os.WriteFile(path, []byte("not a zip"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := readFileFromZipCached(cache, NewDirSource(filepath.Dir(path)), filepath.Base(path), "track.gpx"); err == nil {
			t.Fatal("expected archive open failure")
		}
		if len(cache) != 0 {
			t.Fatal("failed open was cached")
		}
	}
	writeActivityTestZip(t, path, [][2]string{{"track.gpx", "ready"}})
	got, err := readFileFromZipCached(cache, NewDirSource(filepath.Dir(path)), filepath.Base(path), "track.gpx")
	if err != nil || string(got) != "ready" {
		t.Fatalf("retry: %q, %v", got, err)
	}
}

func TestReadFileFromZipCachedChecksCRC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "damaged.zip")
	writeActivityTestZip(t, path, [][2]string{{"track.gpx", "synthetic payload"}})
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	offset, err := zr.File[0].DataOffset()
	zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte("X"), offset)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	cache := make(map[string]activityZIP)
	defer func() {
		for _, r := range cache {
			r.reader.Close()
		}
	}()
	if _, err := readFileFromZipCached(cache, NewDirSource(filepath.Dir(path)), filepath.Base(path), "track.gpx"); !errors.Is(err, zip.ErrChecksum) {
		t.Fatalf("damaged member error = %v, want checksum error", err)
	}
}

func writeActivityTestZip(t *testing.T, path string, entries [][2]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for _, entry := range entries {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: entry[0], Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}
