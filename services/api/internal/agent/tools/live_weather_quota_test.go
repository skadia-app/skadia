package tools

import (
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestLiveWeatherQuotaLimiterPrunesPastHours(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	for i := range 50 {
		if _, ok := limiter.take("user-"+strconv.Itoa(i), hour, 3); !ok {
			t.Fatalf("user-%d rate limited on first lookup", i)
		}
	}
	if got := limiter.len(); got != 50 {
		t.Fatalf("buckets = %d, want 50", got)
	}

	next := hour.Add(time.Hour)
	if count, ok := limiter.take("user-0", next, 3); !ok || count != 1 {
		t.Fatalf("next hour take = %d, %v; want 1, true", count, ok)
	}
	if got := limiter.len(); got != 1 {
		t.Fatalf("buckets after new hour = %d, want 1", got)
	}
}

func TestLiveWeatherQuotaLimiterRefusesPastHours(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	if _, ok := limiter.take("user-a", hour, 3); !ok {
		t.Fatal("first lookup refused")
	}
	if _, ok := limiter.take("user-b", hour.Add(time.Hour), 3); !ok {
		t.Fatal("next hour lookup refused")
	}
	// The 08:00 bucket is pruned now; a late 08:00 lookup must not start a
	// fresh quota for that hour.
	if count, ok := limiter.take("user-a", hour, 3); ok || count != 3 {
		t.Fatalf("past hour take = %d, %v; want 3, false", count, ok)
	}
	if got := limiter.len(); got != 1 {
		t.Fatalf("buckets = %d, want 1 (past hour not re-created)", got)
	}
}

func TestLiveWeatherQuotaLimiterKeepsUsersApart(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	for range 2 {
		if _, ok := limiter.take("user-a", hour, 2); !ok {
			t.Fatal("user-a limited before reaching the limit")
		}
	}
	if count, ok := limiter.take("user-a", hour, 2); ok || count != 2 {
		t.Fatalf("user-a third take = %d, %v; want 2, false", count, ok)
	}
	if count, ok := limiter.take("user-b", hour, 2); !ok || count != 1 {
		t.Fatalf("user-b take = %d, %v; want 1, true", count, ok)
	}
}

func TestLiveWeatherQuotaLimiterConcurrentTakesRespectLimit(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		granted int
	)
	for range 16 {
		wg.Go(func() {
			for range 10 {
				if _, ok := limiter.take("user-a", hour, 25); ok {
					mu.Lock()
					granted++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if granted != 25 {
		t.Fatalf("granted = %d, want 25", granted)
	}
}
