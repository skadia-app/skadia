package database

import (
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestStoredTotalsCoverEveryMetric(t *testing.T) {
	for _, metric := range workshop.UsageMetrics() {
		if gearTotalColumns[metric] == "" || mountTotalColumns[metric] == "" {
			t.Errorf("no stored column for %s", metric)
		}
	}
	got := projectTotals(func(m workshop.Metric) float64 {
		if m == workshop.MovingTimeS {
			return math.MaxFloat64
		}
		return 1.9
	})
	if got.Moving != math.MaxInt64 || got.Elapsed != 1 || got.Distance != 1.9 {
		t.Errorf("totals = %+v", got)
	}
}
