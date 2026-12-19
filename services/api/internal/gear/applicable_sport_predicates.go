package gear

import (
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// lookupBaseDefaults returns the default predicates for typeKey using an
// exact-match-first strategy with parent-prefix fallback. It walks the key
// from right to left by stripping segments after the last dot until a key is
// found in the map or no more dots remain.
//
// Walk stops as soon as a key is present in the map, even if its value is an
// empty slice — an empty slice is an intentional "no defaults" override.
func lookupBaseDefaults(typeKey string) []GearDefaultPredicate {
	if typeKey == "" {
		return nil
	}
	key := typeKey
	for {
		if preds, ok := applicableSportPredicatesDefaults[key]; ok {
			return preds
		}
		dot := strings.LastIndex(key, ".")
		if dot < 0 {
			return nil
		}
		key = key[:dot]
	}
}

// ComputeApplicableSportPredicates returns the default applicable-sport
// predicates for the given gear type key. Modifier overlay: each gear-
// applicable modifier key (GearApplicableModifierKeys) present with a bool
// value in the modifiers map is attached as a ModifierPatch to every
// returned predicate.
//
// Returns an empty slice when typeKey has no taxonomy default.
// Never returns nil; always returns an initialised slice.
func ComputeApplicableSportPredicates(typeKey string, modifiers map[string]any) ([]GearDefaultPredicate, error) {
	base := lookupBaseDefaults(typeKey)
	if len(base) == 0 {
		return []GearDefaultPredicate{}, nil
	}

	// Build a modifier patch restricted to gear-applicable modifier keys.
	var patch *sport.ModifierPatch
	for _, key := range GearApplicableModifierKeys {
		val, ok := modifiers[key]
		if !ok {
			continue
		}
		b, ok := val.(bool)
		if !ok {
			continue
		}
		if patch == nil {
			p := sport.ModifierPatch{}
			patch = &p
		}
		sport.SetModifierPatchValue(patch, key, new(b))
	}

	out := make([]GearDefaultPredicate, len(base))
	for i, pred := range base {
		out[i] = pred
		if patch != nil {
			cloned := *patch
			out[i].Modifiers = &cloned
		}
	}
	return out, nil
}

// EffectiveSportPredicates returns the sports gear is meant for: the stored
// predicates, or the gear type's taxonomy defaults (with modifiers applied)
// when none are stored. Gear stored without predicates still counts as made
// for its type's sports; an empty result means the type has no defaults
// either. Never returns nil.
//
// Limit: the column is NOT NULL and stores "[]" both when the user cleared
// the sports on purpose and when none were ever set (imports without export
// defaults, for example), so the two cases cannot be told apart here. Both
// fall back to the type's defaults.
func EffectiveSportPredicates(stored []GearDefaultPredicate, typeKey string, modifiers map[string]any) []GearDefaultPredicate {
	if len(stored) > 0 {
		return stored
	}
	computed, err := ComputeApplicableSportPredicates(typeKey, modifiers)
	if err != nil || computed == nil {
		return []GearDefaultPredicate{}
	}
	return computed
}
