package outbound

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"":                     0,
		"0":                    0,
		"-5":                   0,
		"1.5":                  0,
		"soon":                 0,
		" 120 ":                2 * time.Minute,
		"86401":                24 * time.Hour,
		"99999999999999999999": 24 * time.Hour,
		now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second,
		now.Add(-time.Second).Format(http.TimeFormat):     0,
		now.AddDate(1, 0, 0).Format(http.TimeFormat):      24 * time.Hour,
	} {
		if got, ok := RetryAfter(header, now); got != want || ok != (want > 0) {
			t.Errorf("RetryAfter(%q) = %v, %t, want %v", header, got, ok, want)
		}
	}
	// A date names whole seconds: rounding down would ask again too early.
	if got, _ := RetryAfter(now.Add(2*time.Second).Format(http.TimeFormat), now.Add(500*time.Millisecond)); got != 2*time.Second {
		t.Errorf("part of a second: %v, want 2s", got)
	}
}
