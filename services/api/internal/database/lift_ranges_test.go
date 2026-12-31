package database

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
)

func TestCountedLiftRangeRecomputeDecision(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	original := []bestefforts.TimeRange{{Start: start, End: start.Add(time.Minute)}}
	moved := []bestefforts.TimeRange{{Start: start.Add(time.Minute), End: start.Add(2 * time.Minute)}}
	zone := time.FixedZone("test", 3600)
	same := []bestefforts.TimeRange{{Start: original[0].Start.In(zone), End: original[0].End.In(zone)}}
	for _, tc := range []struct {
		name          string
		before, after []bestefforts.TimeRange
		aggregates    bool
		follows       bool
		want          bool
	}{
		{"no lifts", nil, nil, false, false, false},
		{"unchanged instants", original, same, false, false, false},
		{"shifted equal duration", original, moved, false, false, true},
		{"removed", original, nil, false, false, true},
		{"aggregates only", original, same, true, false, true},
		{"caller recomputes", original, moved, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := recomputeOpts{derivedFollows: tc.follows}
			if countedLiftRangesChanged(tc.before, tc.after) && !tc.follows {
				WithQueuedLiftRangeChange()(&cfg)
			}
			if got := cfg.needsDerivedRecompute(tc.aggregates); got != tc.want {
				t.Errorf("needs recompute = %v; want %v", got, tc.want)
			}
		})
	}
}
