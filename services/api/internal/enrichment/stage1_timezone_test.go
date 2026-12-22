package enrichment

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestStage1FallbackTimezone(t *testing.T) {
	startedAt := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	activityUTC := startedAt.Add(65 * time.Minute)
	tests := []struct {
		name     string
		utc      time.Time
		local    time.Time
		quarters int8
		want     string
	}{
		{name: "negative fraction of an hour", utc: activityUTC, local: activityUTC.Add(-30 * time.Minute), quarters: 8, want: "-00:30"},
		{name: "negative full and fractional hours", utc: activityUTC, local: activityUTC.Add(-210 * time.Minute), want: "-03:30"},
		{name: "positive offset and minute truncation", utc: activityUTC, local: activityUTC.Add(5*time.Hour + 45*time.Minute + 25*time.Second), want: "+05:45"},
		{name: "negative sub-minute difference truncates to zero", utc: activityUTC, local: activityUTC.Add(-30 * time.Second), want: "+00:00"},
		{name: "known zero offset wins over device fallback", utc: activityUTC, local: activityUTC, quarters: 8, want: "+00:00"},
		{name: "negative bound is inclusive", utc: activityUTC, local: activityUTC.Add(-14 * time.Hour), quarters: 8, want: "-14:00"},
		{name: "positive bound is inclusive", utc: activityUTC, local: activityUTC.Add(14 * time.Hour), quarters: -2, want: "+14:00"},
		{name: "offset beyond bound falls back to device", utc: activityUTC, local: activityUTC.Add(14*time.Hour + time.Second), quarters: -2, want: "-00:30"},
		{name: "missing paired UTC clock falls back to device", local: activityUTC, quarters: 23, want: "+05:45"},
		{name: "device offset beyond bound", quarters: 57, want: ""},
		{name: "no recorded offset", utc: activityUTC, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := model.ActivityData{
				StartedAt:              startedAt,
				LocalTimestampUTC:      tt.utc,
				LocalTimestamp:         tt.local,
				DeviceTzOffsetQuarters: tt.quarters,
			}
			if got := stage1FallbackTimezone(&data); got != tt.want {
				t.Errorf("stage1FallbackTimezone() = %q, want %q", got, tt.want)
			}
		})
	}
}
