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

// AssistedSteps marks each point of the stream whose way from the previous
// point was covered in a lift, at least in part. It is nil without lifts.
func AssistedSteps[T model.BestEffortPoint](stream []T, lifts []TimeRange) []bool {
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

// biggestClimb returns the largest gain of a climb and the seconds it took, or
// 0 s if the stream does not show them. Of a climb that contains a lift, only
// the share of the ascent outside the lift counts.
func biggestClimb[T model.BestEffortPoint](stream []T, climbs []Climb, assisted []bool) (gainM float64, seconds int) {
	var biggest Climb
	for _, climb := range climbs {
		if gain := climb.GainM * ownAscentShare(stream, climb, assisted); gain > gainM {
			gainM, biggest = gain, climb
		}
	}
	if gainM == 0 {
		return 0, 0
	}
	return gainM, climbSeconds(stream, biggest)
}

// climbSeconds leaves out a rest at either end: it measures from the last point
// at the start of the climb to the first one at its end.
func climbSeconds[T model.BestEffortPoint](stream []T, climb Climb) int {
	var start, end time.Time
	var reached float64
	for _, p := range stream {
		d := p.BEDistanceM()
		if d == nil {
			continue
		}
		if start.IsZero() || *d <= climb.StartDistanceM {
			start, end, reached = p.BETime(), p.BETime(), *d
		} else if *d > reached {
			end, reached = p.BETime(), *d
		}
		if reached >= climb.EndDistanceM {
			break
		}
	}
	return int(end.Sub(start).Seconds())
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
