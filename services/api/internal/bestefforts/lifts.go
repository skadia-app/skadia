package bestefforts

import (
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TimeRange is a stretch of an activity.
type TimeRange struct {
	Start, End time.Time
}

// Climb is a detected climb by its position along the effective distance.
type Climb struct {
	StartDistanceM float64 `json:"start"`
	EndDistanceM   float64 `json:"end"`
	GainM          float64 `json:"gain"`
}

// assistedSteps marks each point of the stream whose way from the previous
// point was covered in a lift, at least in part. It is nil without lifts.
func assistedSteps[T model.BestEffortPoint](stream []T, lifts []TimeRange) []bool {
	if len(lifts) == 0 {
		return nil
	}
	assisted := make([]bool, len(stream))
	for i := 1; i < len(stream); i++ {
		from, to := stream[i-1].BETime(), stream[i].BETime()
		assisted[i] = slices.ContainsFunc(lifts, func(lift TimeRange) bool {
			return from.Before(lift.End) && to.After(lift.Start)
		})
	}
	return assisted
}

// biggestClimb returns the largest gain of a climb. Of a climb that contains a
// lift, only the share of the ascent outside the lift counts.
func biggestClimb[T model.BestEffortPoint](stream []T, climbs []Climb, assisted []bool) float64 {
	var biggest float64
	for _, climb := range climbs {
		biggest = max(biggest, climb.GainM*ownAscentShare(stream, climb, assisted))
	}
	return biggest
}

// ownAscentShare returns the share of the ascent between the ends of the climb
// that was gained outside lifts.
func ownAscentShare[T model.BestEffortPoint](stream []T, climb Climb, assisted []bool) float64 {
	if assisted == nil {
		return 1
	}
	var own, total float64
	for i := 1; i < len(stream); i++ {
		distance := stream[i].BEDistanceM()
		previous, current := stream[i-1].BEAltitudeM(), stream[i].BEAltitudeM()
		if distance == nil || *distance <= climb.StartDistanceM || *distance > climb.EndDistanceM ||
			previous == nil || current == nil || *current <= *previous {
			continue
		}
		total += *current - *previous
		if !assisted[i] {
			own += *current - *previous
		}
	}
	if total == 0 {
		return 1
	}
	return own / total
}
