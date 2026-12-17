package enrichment

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestStage1FallbackTimezone(t *testing.T) {
	startedAt := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		start    time.Time
		local    time.Time
		quarters int8
		want     string
	}{
		{name: "negative fraction of an hour", start: startedAt, local: startedAt.Add(-30 * time.Minute), quarters: 8, want: "-00:30"},
		{name: "negative full and fractional hours", start: startedAt, local: startedAt.Add(-210 * time.Minute), want: "-03:30"},
		{name: "positive offset and minute truncation", start: startedAt, local: startedAt.Add(5*time.Hour + 45*time.Minute + 25*time.Second), want: "+05:45"},
		{name: "negative sub-minute difference truncates to zero", start: startedAt, local: startedAt.Add(-30 * time.Second), want: "+00:00"},
		{name: "known zero offset wins over device fallback", start: startedAt, local: startedAt, quarters: 8, want: "+00:00"},
		{name: "negative bound is inclusive", start: startedAt, local: startedAt.Add(-14 * time.Hour), quarters: 8, want: "-14:00"},
		{name: "positive bound is inclusive", start: startedAt, local: startedAt.Add(14 * time.Hour), quarters: -2, want: "+14:00"},
		{name: "offset beyond bound falls back to device", start: startedAt, local: startedAt.Add(14*time.Hour + time.Second), quarters: -2, want: "-00:30"},
		{name: "missing start time falls back to device", local: startedAt, quarters: 23, want: "+05:45"},
		{name: "no recorded offset", start: startedAt, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := model.ActivityData{
				StartedAt:              tt.start,
				LocalTimestamp:         tt.local,
				DeviceTzOffsetQuarters: tt.quarters,
			}
			if got := stage1FallbackTimezone(&data); got != tt.want {
				t.Errorf("stage1FallbackTimezone() = %q, want %q", got, tt.want)
			}
		})
	}
}
