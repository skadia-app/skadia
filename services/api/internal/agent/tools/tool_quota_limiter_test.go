package tools

import (
	"strconv"
	"testing"
	"time"
)

func TestToolQuotaLimiterPrunesWindowsPastReset(t *testing.T) {
	limiter := NewToolQuotaLimiter()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	limiter.now = func() time.Time { return now }

	for i := range 20 {
		if !limiter.Allow("user-"+strconv.Itoa(i), "synthetic_tool", 2).Allowed {
			t.Fatalf("user-%d refused on first call", i)
		}
	}
	if got := len(limiter.windows); got != 20 {
		t.Fatalf("windows = %d, want 20", got)
	}

	// Within the hour the windows stay and keep counting.
	now = now.Add(30 * time.Minute)
	if st := limiter.Allow("user-0", "synthetic_tool", 2); !st.Allowed || st.Remaining != 0 {
		t.Fatalf("second call = %+v, want allowed with 0 remaining", st)
	}
	if st := limiter.Allow("user-0", "synthetic_tool", 2); st.Allowed {
		t.Fatalf("third call = %+v, want refused", st)
	}
	if got := len(limiter.windows); got != 20 {
		t.Fatalf("windows before reset = %d, want 20", got)
	}

	// After every window's reset one call sweeps them all and starts fresh.
	now = now.Add(31 * time.Minute)
	if st := limiter.Allow("user-0", "synthetic_tool", 2); !st.Allowed || st.Remaining != 1 {
		t.Fatalf("call after reset = %+v, want allowed with 1 remaining", st)
	}
	if got := len(limiter.windows); got != 1 {
		t.Fatalf("windows after reset = %d, want 1", got)
	}
}

func TestToolQuotaLimiterZeroValueIsUsable(t *testing.T) {
	limiter := &ToolQuotaLimiter{windows: map[string]toolQuotaWindow{}}
	if !limiter.Allow("user-a", "synthetic_tool", 1).Allowed {
		t.Fatal("first call refused")
	}
	if limiter.Allow("user-a", "synthetic_tool", 1).Allowed {
		t.Fatal("second call allowed above the limit")
	}
}
