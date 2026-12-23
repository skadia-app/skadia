package catalog

import (
	"fmt"
	"math"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
)

// DefaultWarningPercent is the share of a limit at which a reminder starts
// when neither the task nor its default names one.
const DefaultWarningPercent = 90.

// WarningPercent resolves an unset warning. Zero turns warnings off.
func WarningPercent(percent *float64) float64 {
	if percent == nil {
		return DefaultWarningPercent
	}
	return *percent
}

func ValidWarningPercent(percent *float64) bool {
	return percent == nil || *percent >= 0 && *percent < 100
}

// ValidateCondition is the common rule for the limit and lead of catalog
// defaults and recorded tasks. The lead is stated in the unit of the limit, so
// 5 hours before a limit of 50 are 18000 of 180000 seconds. A zero lead leaves
// the warning to the percentage.
func ValidateCondition(metric string, limit float64, lead int) error {
	m := gearmetrics.Metric(metric)
	if !m.Is(gearmetrics.Interval) {
		return fmt.Errorf("unknown metric %q", metric)
	}
	if !finite(limit) || limit <= 0 || m.Whole() && math.Trunc(limit) != limit {
		return fmt.Errorf("invalid limit for %s", metric)
	}
	if lead < 0 || float64(lead) >= limit {
		return fmt.Errorf("invalid lead for %s", metric)
	}
	return nil
}
