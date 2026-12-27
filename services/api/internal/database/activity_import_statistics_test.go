package database

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestActivityStatisticsBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s activityStatistics
		var starts []time.Time
		start := time.Now()
		refresh := func(context.Context) error {
			starts = append(starts, time.Now())
			return nil
		}
		var last time.Time
		for range 1000 {
			last = time.Now()
			s.mark(refresh, true)
			time.Sleep(1080 * time.Millisecond)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(starts) != 37 || starts[0].Sub(start) != time.Second || !starts[len(starts)-1].After(last) || starts[len(starts)-2].After(last) {
			t.Fatalf("unexpected refresh times: %v", starts)
		}
		for i := 1; i < len(starts); i++ {
			if starts[i].Sub(starts[i-1]) < 30*time.Second {
				t.Fatal("refreshes too close together")
			}
		}
		t.Logf("1000 independent notifications: %d refreshes, first after %v, last after %v", len(starts), starts[0].Sub(start), starts[len(starts)-1].Sub(last))
	})
}

func TestActivityStatisticsDuringRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s activityStatistics
		var calls int
		refresh := func(context.Context) error {
			calls++
			time.Sleep(2 * time.Second)
			return nil
		}
		s.mark(refresh, true)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		s.mark(refresh, true)
		s.close(refresh)
		time.Sleep(time.Minute)
		if calls != 2 {
			t.Fatalf("got %d refreshes including shutdown, want 2", calls)
		}
	})
}
