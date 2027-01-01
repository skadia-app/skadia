package climbs

import (
	"strconv"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// OutsideLifts returns what the athlete climbed without a lift. assisted marks
// each point of the stream whose way from the previous point was covered in one
// (bestefforts.AssistedSteps).
//
// A climb without a lift stays as it was detected. Of a climb that contains
// one, only the stretches before, between and after the lifts remain, if they
// are climbs of their own.
func OutsideLifts(found []model.Climb, stream []Point, assisted []bool, limits Thresholds, sportGroup string) []model.Climb {
	own := make([]model.Climb, 0, len(found))
	for _, climb := range found {
		stretches, inLift := stretchesOutsideLifts(climb, stream, assisted)
		if !inLift {
			own = append(own, climb)
			continue
		}
		part := 0
		for _, stretch := range stretches {
			for _, c := range Detect(stretch, limits, sportGroup) {
				c.ID = climb.ID
				if part++; part > 1 {
					c.ID += "-" + strconv.Itoa(part)
				}
				own = append(own, c)
			}
		}
	}
	for i := range own {
		own[i].ClimbNumber = i + 1
	}
	return own
}

// stretchesOutsideLifts cuts the part of the stream between the ends of the
// climb at each way covered in a lift, and tells whether there is one.
func stretchesOutsideLifts(climb model.Climb, stream []Point, assisted []bool) (stretches [][]Point, inLift bool) {
	var stretch []Point
	var previous *Point
	lifted := false // since the previous measured point
	for i := range stream {
		p := &stream[i]
		lifted = lifted || i < len(assisted) && assisted[i]
		if p.DistanceM == nil || p.AltitudeM == nil {
			continue
		}
		// Waiting at the station is part of the lift, but no way.
		moved := previous != nil && (*p.DistanceM != *previous.DistanceM || *p.AltitudeM != *previous.AltitudeM)
		cut := lifted && moved
		from := climb.StartDistanceM
		if previous != nil {
			from = *previous.DistanceM
		}
		previous, lifted = p, false
		if *p.DistanceM < climb.StartDistanceM || *p.DistanceM > climb.EndDistanceM {
			continue
		}
		// The way of a lift that ends at the foot of the climb lies before it.
		if cut && (*p.DistanceM > climb.StartDistanceM || from >= climb.StartDistanceM) {
			inLift = true
			if len(stretch) > 0 {
				stretches = append(stretches, stretch)
			}
			stretch = nil
		}
		stretch = append(stretch, *p)
	}
	if len(stretch) > 0 {
		stretches = append(stretches, stretch)
	}
	return stretches, inLift
}
