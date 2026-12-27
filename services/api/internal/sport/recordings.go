package sport

import (
	"cmp"
	"slices"
)

// RecordingSports contains the common sport or, on a conflict, the suggested
// sport and the choices. A suggestion never authorizes a change.
type RecordingSports struct {
	Sport   Snapshot
	Choices []Snapshot
}

// CompareRecordings compares a primary recording with the other recordings
// in this comparison. The caller excludes multisport containers and legs.
// A broad primary may agree with two mutually contradictory refinements.
func CompareRecordings(primary Snapshot, others []Snapshot) RecordingSports {
	primary = groupSport(primary)
	candidates := []Snapshot{primary}
	conflict := false
	for _, other := range others {
		s := groupSport(other)
		if slices.Contains(candidates, s) {
			continue
		}
		for _, prev := range candidates {
			if prev.Contradicts(s) {
				conflict = true
			}
		}
		candidates = append(candidates, s)
	}

	// Prefer the primary name for equivalent disciplines. Otherwise break
	// ties by name, independently of the order in which files arrived.
	slices.SortFunc(candidates[1:], func(a, b Snapshot) int {
		return cmp.Or(cmp.Compare(a.Sport, b.Sport), cmp.Compare(a.SubType, b.SubType))
	})
	result := RecordingSports{Sport: primary}
	var specific []Snapshot
	for _, s := range candidates {
		if !s.IsSpecific() || slices.ContainsFunc(candidates, s.lessSpecific) ||
			slices.ContainsFunc(specific, s.sameDiscipline) {
			continue
		}
		specific = append(specific, s.withGroupModifiers(candidates))
	}
	// A unique refinement is the best suggestion even when a different
	// sport somewhere else in the group still needs a decision.
	var refinements []Snapshot
	for _, s := range specific {
		if primary.lessSpecific(s) {
			refinements = append(refinements, s)
		}
	}
	if len(refinements) == 1 {
		result.Sport = refinements[0]
	} else {
		result.Sport = primary.withGroupModifiers(candidates)
	}
	if conflict {
		result.Choices = specific
		if !slices.ContainsFunc(specific, primary.sameDiscipline) {
			result.Choices = append(result.Choices, primary.withGroupModifiers(candidates))
		}
	}
	return result
}

// DisagreesWithAll is the condition for asking again after the user chose
// to keep the individual sports.
func (s Snapshot) DisagreesWithAll(previous []Snapshot) bool {
	return len(previous) > 0 && !slices.ContainsFunc(previous, func(other Snapshot) bool {
		return !s.Contradicts(other)
	})
}

func groupSport(s Snapshot) Snapshot {
	s.IsVirtual = false
	s.SubType = CanonicalSubTypeID(s.SubType)
	return s
}

func (s Snapshot) sameDiscipline(other Snapshot) bool {
	a, b := s.discipline(), other.discipline()
	return a.Sport == b.Sport && a.SubType == b.SubType
}

func (s Snapshot) lessSpecific(other Snapshot) bool {
	return other.IsSpecific() && (!s.IsSpecific() || s.broaderThan(other) || s.discipline().broaderThan(other.discipline()))
}

func (s Snapshot) withGroupModifiers(sources []Snapshot) Snapshot {
	for _, source := range sources {
		if !s.Contradicts(source) {
			named := source.namedModifiers(s)
			s.IsIndoor = s.IsIndoor || named.IsIndoor
			s.IsElectric = s.IsElectric || named.IsElectric
		}
	}
	return s
}

// RefinedBy adds what is known about the group without undoing a more
// precise classification or transferring virtual status between tracks.
func (s Snapshot) RefinedBy(group Snapshot) Snapshot {
	if s.Contradicts(group) {
		return s
	}
	if group.IsSpecific() && !group.lessSpecific(s) {
		s.Sport, s.SubType = group.Sport, group.SubType
	}
	return s.withGroupModifiers([]Snapshot{group})
}
