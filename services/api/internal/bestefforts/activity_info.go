package bestefforts

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ActivityInfo holds the activity metadata needed to compute best efforts.
// It is populated from the activities table by the database layer.
type ActivityInfo struct {
	ID             string
	UserID         string
	SportType      string
	SubType        string
	IsIndoor       bool
	IsVirtual      bool
	IsElectric     bool
	StartedAt      time.Time
	DistanceM      float64
	ElevationGainM float64
	ElapsedTimeS   int
	// BiggestClimbM is the elevation gain of the largest single detected climb
	// (MAX(elevation_gain_m) from activity_climbs). Zero when no climbs are detected.
	BiggestClimbM float64
	// Effective describes which per-point values the activity's effective
	// stream derives (loaded once per recalculation run). The zero value
	// means stored values; single-activity paths leave it unset.
	Effective model.EffectiveStreamSources
}
