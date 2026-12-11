package dem

import (
	"sync"
	"sync/atomic"
	"testing"
)

// A cell downloaded after a lookup found no file is seen after ForgetMissing,
// without a restart.
func TestService_ForgetMissing_PicksUpNewCell(t *testing.T) {
	dir := t.TempDir()
	var opens atomic.Int64
	svc := newServiceWithOpener([]string{dir}, func(hgtDirs []string, cellName string) (*HGTGrid, error) {
		opens.Add(1)
		return openGridFor(hgtDirs, cellName)
	})
	defer svc.Close()

	ele, err := svc.ElevationAt(47.5, 8.5)
	if err != nil || ele != NoData {
		t.Fatalf("before download: ele %d err %v, want NoData", ele, err)
	}
	createTestHGT(t, dir, "N47E008.hgt", func(r, c int) int16 { return 500 })

	if ele, _ := svc.ElevationAt(47.5, 8.5); ele != NoData {
		t.Fatalf("missing cell is cached until forgotten, got %d", ele)
	}
	if n := svc.ForgetMissing(); n != 1 {
		t.Fatalf("ForgetMissing = %d, want 1", n)
	}
	if ele, err := svc.ElevationAt(47.5, 8.5); err != nil || ele == NoData {
		t.Fatalf("after ForgetMissing: ele %d err %v", ele, err)
	}
	// An opened grid is kept: no second open, nothing to forget.
	if n := svc.ForgetMissing(); n != 0 {
		t.Fatalf("second ForgetMissing = %d, want 0", n)
	}
	_, _ = svc.ElevationAt(47.5, 8.5)
	if got := opens.Load(); got != 2 {
		t.Fatalf("opens = %d, want 2", got)
	}
}

func TestService_ForgetMissing_ClearsCorruptFlag(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	dir := t.TempDir()
	createTestHGT(t, dir, "N47E008.hgt", func(r, c int) int16 { return 500 })
	svc := newServiceWithOpener([]string{dir}, func(hgtDirs []string, cellName string) (*HGTGrid, error) {
		if fail.Load() {
			return nil, &corruptTestErr{}
		}
		return openGridFor(hgtDirs, cellName)
	})
	defer svc.Close()

	_, _ = svc.ElevationAt(47.5, 8.5)
	if len(svc.Health().CorruptCells) != 1 {
		t.Fatal("corrupt cell not flagged")
	}
	fail.Store(false)
	svc.ForgetMissing()
	if len(svc.Health().CorruptCells) != 0 {
		t.Fatal("corrupt flag kept after ForgetMissing")
	}
	if ele, err := svc.ElevationAt(47.5, 8.5); err != nil || ele == NoData {
		t.Fatalf("after ForgetMissing: ele %d err %v", ele, err)
	}
}

// ForgetMissing runs safely next to concurrent lookups (run with -race).
func TestService_ForgetMissing_Concurrent(t *testing.T) {
	dir := t.TempDir()
	createTestHGT(t, dir, "N47E008.hgt", func(r, c int) int16 { return 500 })
	svc := NewService([]string{dir})
	defer svc.Close()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 200 {
				lat := 40.5 + float64((i+j)%10)
				_, _ = svc.ElevationAt(lat, 8.5)
			}
		})
	}
	wg.Go(func() {
		for range 200 {
			svc.ForgetMissing()
		}
	})
	wg.Wait()
}
