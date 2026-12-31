package database

import (
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMapPassageWorkingSet(t *testing.T) {
	const edges = 100_000
	centers := make([]float64, 20)
	for i := range centers {
		centers[i] = float64(i * 80)
	}
	course := testMapPassageCourse(t, mapPassageControls(centers...))
	for _, dense := range []bool{false, true} {
		var reader checkpointReader
		for i := 0; i <= edges; i++ {
			// Every alternating edge crosses all 20 circles. The dense
			// recording covers exactly the same route once, in small steps.
			x := -40 + 1600*float64(i%2)
			if dense {
				x = -40 + 1600*float64(i)/edges
			}
			reader.add(checkpointSecond(i), new(0.0), new(checkpointX(x)), nil)
		}
		rec := reader.finish()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		base, peak := stats.HeapAlloc, stats.HeapAlloc
		visited := 0
		sample := func() {
			runtime.ReadMemStats(&stats)
			peak = max(peak, stats.HeapAlloc)
		}
		start := time.Now()
		f, r, err := course.measure(t.Context(), rec, func(_, _ CheckpointPosition) bool {
			visited++
			if visited%512 == 0 {
				sample()
			}
			return true
		})
		sample()
		t.Logf("dense=%t: %d edge checks, %v, sampled heap increase %d KiB", dense, visited, time.Since(start), (peak-base)/1024)
		if !dense {
			if !errors.Is(err, ErrMapPassageLimit) || f != nil || r != nil || visited == 0 || visited >= edges {
				t.Fatalf("limit: %d / %d, %d edge checks, %v", len(f), len(r), visited, err)
			}
			continue
		}
		if err != nil || len(f) != 1 || len(r) != 0 {
			t.Fatalf("dense track: %d / %d, %v", len(f), len(r), err)
		}
		checkPassage(t, f[0], 4375, 95625, 1460, -1)
	}
}

type passageLimitRows struct {
	pgx.Rows
	scanned int
}

func (r *passageLimitRows) Next() bool { return r.scanned < 1024 }

func (r *passageLimitRows) Scan(dest ...any) error {
	*dest[0].(*time.Time) = checkpointSecond(r.scanned)
	*dest[1].(**float64) = new(0.0)
	*dest[2].(**float64) = new(12.0)
	r.scanned++
	return nil
}

func TestMapPassageReadLimit(t *testing.T) {
	rows := &passageLimitRows{}
	err := (mapPassageInput{}).read(t.Context(), rows, 1024, func(mapPassageSource) error {
		t.Fatal("visited partial recording")
		return nil
	})
	if !errors.Is(err, ErrMapPassageLimit) || rows.scanned == 0 || rows.scanned >= 1024 {
		t.Fatalf("scanned %d rows: %v", rows.scanned, err)
	}
}
