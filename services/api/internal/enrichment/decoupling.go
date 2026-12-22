package enrichment

import (
	"maps"
	"math"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// Aerobic decoupling compares power per heartbeat in the first and the second
// half of an activity. The comparison says something only when the effort was
// steady; otherwise the value follows the change in power between the halves.
//
// Times count the seconds with both power and heart rate, so pauses and gaps
// are left out.
const (
	// The heart rate still climbs during the warm-up.
	decouplingWarmupS = 10 * 60
	// Shortest time after the warm-up.
	decouplingMinS = 40 * 60
	// Highest ratio of normalized to average power of a steady effort.
	decouplingMaxVariability = 1.15
	// Largest change in average power from the first to the second half.
	decouplingMaxPowerChange = 0.10
)

// AerobicDecoupling returns by how many percent power per heartbeat fell from
// the first to the second half; a negative value is a rise. It is nil for an
// activity without power or heart rate and for one that was too short or not
// steady. points are the time-ordered points inside the window of the activity
// with filled power (activityutil.FillPower). Freewheeling counts.
func AerobicDecoupling(points []model.StreamPoint) *float64 {
	bpmAt := maps.Collect(activityutil.NewTimeline(points, heartRate).Seconds())
	var watts, bpm []float64
	for i, w := range activityutil.NewTimeline(points, activityutil.StreamPointPower).Seconds() {
		if b, ok := bpmAt[i]; ok {
			watts, bpm = append(watts, w), append(bpm, b)
		}
	}
	if len(watts) < decouplingWarmupS+decouplingMinS {
		return nil
	}
	watts, bpm = watts[decouplingWarmupS:], bpm[decouplingWarmupS:]
	half := len(watts) / 2
	watts1, watts2 := meanSlice(watts[:half]), meanSlice(watts[half:])
	// A short 0 W is freewheeling here, not a dropout: CalcNP would bridge it
	// and no longer match the average.
	if watts1 <= 0 || pmc.CalcNormalized(watts) > decouplingMaxVariability*meanSlice(watts) ||
		math.Abs(watts2/watts1-1) > decouplingMaxPowerChange {
		return nil
	}
	before, after := watts1/meanSlice(bpm[:half]), watts2/meanSlice(bpm[half:])
	return new((before - after) / before * 100)
}

// heartRate returns time and heart rate of a point, nil for the invalid 0.
func heartRate(p *model.StreamPoint) (time.Time, *int16) {
	if p.HeartRate == nil || *p.HeartRate == 0 {
		return p.Time, nil
	}
	return p.Time, p.HeartRate
}
