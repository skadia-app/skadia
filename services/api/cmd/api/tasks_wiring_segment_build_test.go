package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

// fakeSegmentBuildRecorder records the calls and fails the first fails
// recordings.
type fakeSegmentBuildRecorder struct {
	mu       sync.Mutex
	fails    int
	recorded []bool
	forgot   int
}

func (f *fakeSegmentBuildRecorder) calls() ([]bool, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded), f.forgot
}

func (f *fakeSegmentBuildRecorder) recorder() segmentBuildRecorder {
	return segmentBuildRecorder{
		record: func(_ context.Context, available bool) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.recorded = append(f.recorded, available)
			if len(f.recorded) <= f.fails {
				return errors.New("db down")
			}
			return nil
		},
		forget: func(ctx context.Context) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.forgot++
			return nil
		},
	}
}

func TestRecordGeodataSegmentBuild(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured func(string) bool
		want       bool
	}{
		{"with the capability", func(string) bool { return true }, true},
		{"without it", func(c string) bool { return c != capabilities.KeyBRouterSegmentBuild }, false},
	} {
		f := &fakeSegmentBuildRecorder{fails: 2}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			recordGeodataSegmentBuild(ctx, f.recorder(), tc.configured, time.Millisecond)
			close(done)
		}()
		// It records, then waits for the shutdown to sign off.
		deadline := time.Now().Add(5 * time.Second)
		for {
			select {
			case <-done:
				t.Fatalf("%s: returned before the shutdown", tc.name)
			default:
			}
			if rec, _ := f.calls(); len(rec) == 3 || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Millisecond)
		}
		cancel()
		<-done
		if rec, forgot := f.calls(); len(rec) != 3 || rec[2] != tc.want || forgot != 1 {
			t.Errorf("%s: recorded %v, forgot %d", tc.name, rec, forgot)
		}
	}

	// A stopped context ends the retries; nothing was recorded, so nothing
	// is dropped.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeSegmentBuildRecorder{fails: 100}
	recordGeodataSegmentBuild(ctx, f.recorder(), func(string) bool { return true }, time.Hour)
	if len(f.recorded) != 1 || f.forgot != 0 {
		t.Errorf("after stop: recorded %v, forgot %d", f.recorded, f.forgot)
	}
}
