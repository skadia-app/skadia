package activityutil

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// cleanParsedPower prepares the power of a parsed file for the consolidation of
// its rows. A recording that contains nothing but zeros had no working power
// measurement and loses them, so it is not taken for a recording with power.
// Where rows share a timestamp, a zero gives way to a positive sample: some
// devices fill the additional row with 0.
func cleanParsedPower(points []model.StreamPoint) {
	positiveAt := make(map[time.Time]struct{})
	for i := range points {
		if w := points[i].PowerW; w != nil && *w > 0 {
			positiveAt[canonicalTimeKey(points[i].Time)] = struct{}{}
		}
	}
	for i := range points {
		if w := points[i].PowerW; w == nil || *w > 0 {
			continue
		}
		if _, superseded := positiveAt[canonicalTimeKey(points[i].Time)]; superseded || len(positiveAt) == 0 {
			points[i].PowerW = nil
		}
	}
}
