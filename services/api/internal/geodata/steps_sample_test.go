package geodata

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The import samples the database often enough to see a short peak.
func TestDatabaseSampleInterval(t *testing.T) {
	if dbSampleInterval > 10*time.Second {
		t.Fatalf("database sampled every %v; short peaks of an import are missed", dbSampleInterval)
	}
}

// samplePeak keeps the largest value seen, also when the size falls again
// before the sampling stops.
func TestSamplePeakKeepsTheLargestValue(t *testing.T) {
	var calls atomic.Int64
	sizes := []int64{100, 400, 250, 200}
	stop := samplePeak(context.Background(), time.Millisecond, func(context.Context) int64 {
		n := calls.Add(1)
		return sizes[min(int(n)-1, len(sizes)-1)]
	})
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < int64(len(sizes)) {
		if time.Now().After(deadline) {
			t.Fatal("sampler did not run")
		}
		time.Sleep(time.Millisecond)
	}
	if peak := stop(); peak != 400 {
		t.Fatalf("peak = %d, want 400", peak)
	}
	// Without samples the peak is 0.
	if peak := samplePeak(context.Background(), time.Hour, func(context.Context) int64 { return 5 })(); peak != 0 {
		t.Fatalf("peak without samples = %d", peak)
	}
}
