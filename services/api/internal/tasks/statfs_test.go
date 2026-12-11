package tasks

import (
	"syscall"
	"testing"
)

// TestStatFS_UsesFragmentSize checks that the probe counts blocks in units of
// f_frsize (the unit of f_blocks and f_bavail on Linux), not f_bsize.
func TestStatFS_UsesFragmentSize(t *testing.T) {
	dir := t.TempDir()
	got, err := StatFS(dir)
	if err != nil {
		t.Fatalf("StatFS: %v", err)
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		t.Fatalf("statfs: %v", err)
	}
	//nolint:unconvert // field widths differ per platform
	unit := uint64(fs.Frsize)
	if unit == 0 {
		//nolint:unconvert // field widths differ per platform
		unit = uint64(fs.Bsize)
	}
	//nolint:unconvert // field widths differ per platform
	if want := int64(uint64(fs.Blocks) * unit); got.Total != want {
		t.Fatalf("Total = %d, want %d", got.Total, want)
	}
	if got.Total <= 0 || got.Free < 0 || got.Free > got.Total {
		t.Fatalf("Free %d / Total %d out of range", got.Free, got.Total)
	}
	if got.Counters[5] != unit {
		t.Fatalf("unit counter = %d, want %d", got.Counters[5], unit)
	}
}
