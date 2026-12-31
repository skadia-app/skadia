package bestefforts

import (
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ActivityInfo holds the activity metadata needed to compute best efforts.
// It is populated from the activities table by the database layer.
type ActivityInfo struct {
	ID         string
	UserID     string
	SportType  string
	SubType    string
	IsIndoor   bool
	IsVirtual  bool
	IsElectric bool
	StartedAt  time.Time
	// DistanceM and ElevationGainM are net of the lifts, unless the activity
	// counts them.
	DistanceM      float64
	ElevationGainM float64
	ElapsedTimeS   int
	// Climbs are the detected climbs, lifts included.
	Climbs []Climb
	// Lifts are the lifts whose distance and ascent are not the person's own.
	// Empty if the activity counts them.
	Lifts []TimeRange
	// Effective describes which per-point values the activity's effective
	// stream derives (loaded once per recalculation run). The zero value
	// means stored values; single-activity paths leave it unset.
	Effective model.EffectiveStreamSources
}
