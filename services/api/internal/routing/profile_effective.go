package routing

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// StoredProfile reads the config of a stored profile. The base profile of the
// row counts, whatever the config names. On an error the readable part of the
// config is returned with it.
func StoredProfile(baseProfile string, config []byte) (ProfileConfig, error) {
	var cfg ProfileConfig
	var err error
	if len(config) > 0 {
		if err = json.Unmarshal(config, &cfg); err != nil {
			err = fmt.Errorf("read routing profile config: %w", err)
		}
	}
	cfg.Profile = baseProfile
	return cfg, err
}

// CompleteProfile fills every value cfg leaves open with that of its base
// profile. Name, sports and modifiers are those of cfg.
func CompleteProfile(cfg ProfileConfig) (ProfileConfig, error) {
	base, err := BuiltinProfile(cfg.Profile)
	if err != nil {
		return ProfileConfig{}, err
	}
	out := MergeProfile(base, cfg)
	out.Name, out.SportTypes, out.Predicates, out.ModifierFilters = cfg.Name, cfg.SportTypes, cfg.Predicates, cfg.ModifierFilters
	return out, nil
}

// CheckedProfile normalizes the sports and modifiers of a profile, enters them
// into its config and runs every check a stored profile has to pass. Without
// predicates it takes the older list of sports.
func CheckedProfile(cfg ProfileConfig, predicates *[]sport.Predicate, filters *sport.ModifierFilters, sportTypes []string) (ProfileConfig, error) {
	var preds []sport.Predicate
	var err error
	if predicates != nil {
		preds, err = sport.NormalizePredicates(*predicates)
	} else {
		preds, err = sport.PredicatesFromSportTypes(sportTypes)
	}
	if err != nil {
		return ProfileConfig{}, err
	}
	if err := sport.ValidatePredicates(preds, false); err != nil {
		return ProfileConfig{}, err
	}
	cfg.Predicates = preds
	cfg.SportTypes = sport.SportTypesFromPredicates(preds)
	cfg.ModifierFilters = sport.ModifierFilters{}
	if filters != nil {
		cfg.ModifierFilters = *filters
	}
	if err := ValidateFullProfile(cfg, cfg.SportTypes); err != nil {
		return ProfileConfig{}, err
	}
	return cfg, nil
}

// SameRouting reports whether two profiles lead to the same costs on every
// way. A value the base profile does not use changes nothing.
func SameRouting(a, b ProfileConfig) (bool, error) {
	first, err := BuildCostConfig(a)
	if err != nil {
		return false, err
	}
	second, err := BuildCostConfig(b)
	if err != nil {
		return false, err
	}
	first.EdgeCost, first.EdgeCostRaw, second.EdgeCost, second.EdgeCostRaw = nil, nil, nil, nil
	if !reflect.DeepEqual(first, second) {
		return false, nil
	}
	ways := func(cfg ProfileConfig) (preparedEdgeCosts, error) {
		complete, err := CompleteProfile(cfg)
		if err != nil {
			return preparedEdgeCosts{}, err
		}
		return comparableEdgeCosts(complete), nil
	}
	firstWays, err := ways(a)
	if err != nil {
		return false, err
	}
	secondWays, err := ways(b)
	return err == nil && firstWays == secondWays, err
}

// comparableEdgeCosts drops the settings that decide nothing: steps and via
// ferratas the profile blocks anyway, and unrated via ferratas without a limit
// that allows any.
func comparableEdgeCosts(p ProfileConfig) preparedEdgeCosts {
	c := newPreparedEdgeCosts(p)
	if c.highway[graph.HighwaySteps] >= costBlocked {
		c.allowSteps = false
	}
	if c.highway[graph.HighwayViaFerrata] >= costBlocked {
		c.maxVF = 0
	}
	if c.maxVF == 0 {
		c.allowUnscaledVF = false
	}
	return *c
}

// EffectiveValues returns the value the router uses for every setting of a
// profile, by JSON key. Nil stands for a kind of way the profile blocks or a
// setting that is off.
func EffectiveValues(cfg ProfileConfig) (map[string]any, error) {
	complete, err := CompleteProfile(cfg)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(describeProfile(complete))
	if err != nil {
		return nil, err
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	delete(values, "profile")
	return values, nil
}

// ProfileDeviations returns the effective values in which a profile differs
// from its base profile.
func ProfileDeviations(cfg ProfileConfig) (map[string]any, error) {
	own, err := EffectiveValues(cfg)
	if err != nil {
		return nil, err
	}
	base, err := EffectiveValues(ProfileConfig{Profile: cfg.Profile})
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for key, value := range own {
		if value != base[key] {
			out[key] = value
		}
	}
	return out, nil
}

// SurfaceTendencyConflicts returns the own values of a profile that a surface
// tendency would replace, sorted.
func SurfaceTendencyConflicts(cfg ProfileConfig, tendency string) ([]string, error) {
	deviations, err := ProfileDeviations(cfg)
	if err != nil {
		return nil, err
	}
	if len(deviations) == 0 {
		return []string{}, nil
	}
	changed := cfg
	ApplySurfaceTendency(&changed, tendency)
	after, err := EffectiveValues(changed)
	if err != nil {
		return nil, err
	}
	conflicts := []string{}
	for key, value := range deviations {
		if after[key] != value {
			conflicts = append(conflicts, key)
		}
	}
	slices.Sort(conflicts)
	return conflicts, nil
}
