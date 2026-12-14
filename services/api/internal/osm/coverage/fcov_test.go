package coverage

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFCOVRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.bin")

	header := FCOVHeader{
		Magic:   [4]byte{'F', 'C', 'O', 'V'},
		Version: 1,
		ResM:    50,
		Rows:    100,
		Cols:    80,
		MinLat:  47.0,
		MinLon:  8.0,
		MaxLat:  48.0,
		MaxLon:  9.0,
	}
	data := make([]uint8, 100*80)
	data[0] = 1
	data[99*80+79] = 255

	if err := WriteFCOV(path, header, data); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 32+100*80 {
		t.Errorf("expected %d bytes, got %d", 32+100*80, info.Size())
	}

	h2, d2, err := ReadFCOV(path)
	if err != nil {
		t.Fatal(err)
	}
	if h2 != header {
		t.Errorf("header mismatch: got %+v", h2)
	}
	if d2[0] != 1 || d2[99*80+79] != 255 {
		t.Error("data mismatch")
	}
}

func TestFCOVValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.bin")

	if err := os.WriteFile(path, []byte("not a coverage file"), 0644); err != nil {
		t.Fatal(err)
	}
	_, _, err := ReadFCOV(path)
	if err == nil {
		t.Error("expected error for invalid magic")
	}
}

func TestFCOVMmap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mmap.bin")

	header := FCOVHeader{
		Magic:   [4]byte{'F', 'C', 'O', 'V'},
		Version: 1,
		ResM:    100,
		Rows:    50,
		Cols:    40,
		MinLat:  47.0,
		MinLon:  8.0,
		MaxLat:  48.0,
		MaxLon:  9.0,
	}
	data := make([]uint8, 50*40)
	data[25*40+20] = 42

	if err := WriteFCOV(path, header, data); err != nil {
		t.Fatal(err)
	}

	h, mapped, cleanup, err := MmapFCOV(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	if h.Rows != 50 || h.Cols != 40 {
		t.Errorf("header mismatch: %+v", h)
	}
	if mapped[25*40+20] != 42 {
		t.Error("mmap data mismatch")
	}
}

// openFDs returns the number of open descriptors of this process, -1 when
// it cannot be read.
func openFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(entries)
}

// A mapping holds no file descriptor: readers keep many mappings, and
// retired ones for a while, so descriptors would pile up.
func TestFCOVMmapHoldsNoDescriptor(t *testing.T) {
	if openFDs(t) < 0 {
		t.Skip("/proc/self/fd not readable")
	}
	dir := t.TempDir()
	header := FCOVHeader{Magic: [4]byte{'F', 'C', 'O', 'V'}, Version: 1, ResM: 100, Rows: 4, Cols: 4,
		MinLat: 47, MinLon: 8, MaxLat: 48, MaxLon: 9}
	data := make([]uint8, 16)
	data[5] = 7
	const n = 20
	paths := make([]string, n)
	for i := range paths {
		paths[i] = filepath.Join(dir, "g"+string(rune('a'+i))+".bin")
		if err := WriteFCOV(paths[i], header, data); err != nil {
			t.Fatal(err)
		}
	}
	before := openFDs(t)
	var cleanups []func()
	for _, p := range paths {
		_, mapped, cleanup, err := MmapFCOV(p)
		if err != nil {
			t.Fatal(err)
		}
		cleanups = append(cleanups, cleanup)
		if mapped[5] != 7 {
			t.Fatal("mapping not readable after the file was closed")
		}
	}
	if after := openFDs(t); after-before >= n {
		t.Fatalf("descriptors grew from %d to %d with %d mappings", before, after, n)
	}
	for _, c := range cleanups {
		c()
	}
}
