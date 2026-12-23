package gear

import (
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// sportFit states how well gear fits an activity's sport. Higher fits better.
// frontend/src/lib/gearSportFit.ts applies the same rule to the gear picker;
// both are tested against testdata/sport_fit.json.
type sportFit int

const (
	fitOther        sportFit = iota // made for other sports
	fitUnrestricted                 // names no sport at all
	fitMatching                     // made for this sport
)

// activitySport is a normalized activity sport. form belongs to the sport
// type, traits to its sub-type when there is one.
type activitySport struct {
	tuple  sport.Tuple
	patch  sport.ModifierPatch
	form   string
	traits sport.SportTraits
}

func resolveActivitySport(sportType, subType string) (activitySport, bool) {
	tuple, patch, err := sport.NormalizeSportTupleForImport(sportType, subType)
	if err != nil {
		return activitySport{}, false
	}
	base, ok := sport.EffectiveTraitsForTuple(tuple.SportType, "")
	if !ok {
		return activitySport{}, false
	}
	traits, _ := sport.EffectiveTraitsForTuple(tuple.SportType, tuple.SubType)
	return activitySport{tuple: tuple, patch: patch, form: base.ActivityForm, traits: traits}, true
}

// groupsGear is false for sports that stand for several disciplines or none
// (multisport, transitions, generic). No gear fits them better than other gear.
func (a activitySport) groupsGear() bool {
	return !slices.Contains([]string{"composite", "transition", "system"}, a.form)
}

func (a activitySport) gearFit(predicates []GearDefaultPredicate) sportFit {
	if len(predicates) == 0 {
		return fitUnrestricted
	}
	if slices.ContainsFunc(predicates, a.fitsPredicate) {
		return fitMatching
	}
	return fitOther
}

// MadeForSport reports whether gear with these effective predicates is made
// for an activity with this sport. Sports that stand for several disciplines
// have no gear of their own.
func MadeForSport(predicates []GearDefaultPredicate, sportType, subType string) bool {
	activity, known := resolveActivitySport(sportType, subType)
	return known && activity.groupsGear() && activity.gearFit(predicates) == fitMatching
}

// fitsPredicate ignores sub-types. Broad fallback sports have no gear of their
// own, so gear sharing their movement and equipment fits them. The sport type
// decides whether it is a fallback, its sub-type (an indoor bike among fitness
// equipment, for example) names the families.
func (a activitySport) fitsPredicate(predicate GearDefaultPredicate) bool {
	if predicate.SportType == a.tuple.SportType {
		return true
	}
	if a.form != "fallback" {
		return false
	}
	gearTraits, ok := sport.EffectiveTraitsForTuple(predicate.SportType, "")
	return ok &&
		sharesFamily(a.traits.MovementFamilies, gearTraits.MovementFamilies, "generic") &&
		sharesFamily(a.traits.EquipmentFamilies, gearTraits.EquipmentFamilies, "generic", "machine")
}

// sharesFamily skips neutral families, which say nothing about the gear.
func sharesFamily(a, b []string, neutral ...string) bool {
	return slices.ContainsFunc(a, func(family string) bool {
		return !slices.Contains(neutral, family) && slices.Contains(b, family)
	})
}

// PrimaryCandidate is one of several items recorded for the same activity.
type PrimaryCandidate struct {
	ID              string
	Type            string
	SportPredicates []GearDefaultPredicate // effective predicates
}

// SelectPrimary returns the index of the item that becomes the primary gear of
// an activity with this sport: the best sport fit, then gear whose type is
// usually primary, then an exact match including sub-type and modifiers, then
// the input order. Sports that do not group gear use only the usual role and
// the order. items must not be empty.
func SelectPrimary(items []PrimaryCandidate, sportType, subType string, modifiers sport.ModifierValues) int {
	activity, known := resolveActivitySport(sportType, subType)
	modifiers = sport.ApplyModifierPatch(modifiers, activity.patch)

	rank := func(item PrimaryCandidate) [3]int {
		var r [3]int
		if known && activity.groupsGear() {
			r[0] = int(activity.gearFit(item.SportPredicates))
			if slices.ContainsFunc(item.SportPredicates, func(p GearDefaultPredicate) bool {
				return GearDefaultPredicateMatchesActivity(p, activity.tuple.SportType, activity.tuple.SubType, modifiers)
			}) {
				r[2] = 1
			}
		}
		gt, ok := LookupGearType(item.Type)
		if !ok || gt.DefaultAssignmentRoleKey == "" || gt.DefaultAssignmentRoleKey == "primary" {
			r[1] = 1
		}
		return r
	}

	best, bestRank := 0, rank(items[0])
	for i, item := range items[1:] {
		if r := rank(item); slices.Compare(r[:], bestRank[:]) > 0 {
			best, bestRank = i+1, r
		}
	}
	return best
}
