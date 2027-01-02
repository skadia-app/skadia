package phototour

import (
	"cmp"
	"slices"
	"time"
)

const (
	// assignWithin is how long before or after a tour a photo still belongs to it.
	assignWithin = 5 * time.Minute
	// SuggestWithin is how long before or after a tour it is suggested.
	SuggestWithin = 30 * time.Minute
	// PlaceWithin is how far in time a track point may be from the photo to say
	// something about the place.
	PlaceWithin = 10 * time.Minute

	nearM          = 500
	farM           = 10_000
	maxSuggestions = 10
)

// Candidate is a tour that a photo can belong to.
type Candidate struct {
	Tour
	// At is when the photo was taken. It differs between tours in different time
	// zones if the photo does not state its offset from UTC.
	At time.Time
	// AwayM is how far the photo was taken from the track, or nil if nothing
	// is known about that.
	AwayM *float64
}

func (c Candidate) gap() time.Duration { return c.Gap(c.At) }
func (c Candidate) near() bool         { return c.AwayM != nil && *c.AwayM <= nearM }
func (c Candidate) far() bool          { return c.AwayM != nil && *c.AwayM > farM }

// InTime returns the tours that the time of the photo leads to: those that were
// on then or, if there is none, those at most five minutes away, each with the
// tours that are nearly equal to one of them. These take the time of the photo
// from the closest one that led to them: their own time zone can be a guess.
func InTime(candidates []Candidate) []Candidate {
	for _, within := range []time.Duration{0, assignWithin} {
		found := filter(candidates, func(c Candidate) bool { return c.gap() <= within })
		if len(found) == 0 {
			continue
		}
		var inTime []Candidate
		for _, c := range candidates {
			if c.gap() > within {
				equal := filter(found, func(other Candidate) bool { return nearlyEqual(c.Tour, other.Tour) })
				if len(equal) == 0 {
					continue
				}
				c.At = slices.MinFunc(equal, func(a, b Candidate) int { return cmp.Or(cmp.Compare(a.gap(), b.gap()), a.At.Compare(b.At)) }).At
			}
			inTime = append(inTime, c)
		}
		return inTime
	}
	return nil
}

// Choose returns the tour of a photo with the time the photo was taken, or nil
// if only the user can tell.
func Choose(candidates []Candidate) *Candidate {
	inTime := InTime(candidates)
	left := filter(inTime, func(c Candidate) bool { return !c.far() })
	if len(left) < len(inTime) && !slices.ContainsFunc(left, func(c Candidate) bool { return c.AwayM != nil }) {
		return nil // The photo is not from where the user seems to have been.
	}
	if near := filter(left, Candidate.near); len(near) > 0 {
		left = near
	}
	switch {
	case len(left) == 0:
		return nil
	case len(left) == 1:
		return &left[0]
	case !allNearlyEqual(left):
		return nil
	}
	if withPhotos := filter(left, func(c Candidate) bool { return c.hasPhotos() }); len(withPhotos) == 1 {
		return &withPhotos[0]
	}
	best := slices.MinFunc(left, func(a, b Candidate) int { return compareCompleteness(a.completeness(), b.completeness()) })
	return &best
}

// Suggest returns the tours to offer to the user, the most likely one first.
func Suggest(candidates []Candidate) []Candidate {
	offered := filter(candidates, func(c Candidate) bool { return c.gap() <= SuggestWithin })
	slices.SortFunc(offered, func(a, b Candidate) int {
		if a.near() != b.near() {
			if a.near() {
				return -1
			}
			return 1
		}
		aStart, _ := a.Span()
		bStart, _ := b.Span()
		return cmp.Or(cmp.Compare(a.gap(), b.gap()), aStart.Compare(bStart), cmp.Compare(a.Main.ID, b.Main.ID))
	})
	return offered[:min(len(offered), maxSuggestions)]
}

func allNearlyEqual(candidates []Candidate) bool {
	for i, a := range candidates {
		for _, b := range candidates[i+1:] {
			if !nearlyEqual(a.Tour, b.Tour) {
				return false
			}
		}
	}
	return true
}

func filter(candidates []Candidate, keep func(Candidate) bool) []Candidate {
	var kept []Candidate
	for _, c := range candidates {
		if keep(c) {
			kept = append(kept, c)
		}
	}
	return kept
}
