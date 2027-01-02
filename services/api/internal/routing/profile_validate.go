package routing

import (
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ValidProfileNames lists all accepted base profile names (exported for handler validation).
var ValidProfileNames = []string{"hiking", "mtb", "gravel", "trekking", "road"}

// validProfiles is the lookup set for ValidProfileNames.
var validProfiles = map[string]bool{
	"hiking":   true,
	"mtb":      true,
	"gravel":   true,
	"trekking": true,
	"road":     true,
}

// ValidateProfileConfig validates all non-nil fields of a ProfileConfig.
// Returns a descriptive error for the first out-of-range field found.
func ValidateProfileConfig(p ProfileConfig) error {
	if p.Profile != "" {
		if !validProfiles[p.Profile] {
			return fmt.Errorf("profile %q is not valid: must be one of hiking, mtb, gravel, trekking, road", p.Profile)
		}
	}
	if len(p.Predicates) > 0 {
		if err := sport.ValidatePredicates(p.Predicates, false); err != nil {
			return err
		}
	}

	if err := validateProfileElevation(p); err != nil {
		return err
	}
	if err := validateProfileDifficulty(p); err != nil {
		return err
	}
	if err := validateProfilePreferences(p); err != nil {
		return err
	}
	return validateProfileHighwayCosts(p)
}

type profileFloatBound struct {
	value    *float32
	min, max float32
	message  string
}

func validateProfileFloatBounds(bounds []profileFloatBound) error {
	for _, b := range bounds {
		if b.value != nil && (*b.value < b.min || *b.value > b.max) {
			return fmt.Errorf(b.message, *b.value)
		}
	}
	return nil
}

type profileIntBound struct {
	value    *int
	min, max int
	message  string
}

func validateProfileIntBounds(bounds []profileIntBound) error {
	for _, b := range bounds {
		if b.value != nil && (*b.value < b.min || *b.value > b.max) {
			return fmt.Errorf(b.message, *b.value)
		}
	}
	return nil
}

func validateProfileElevation(p ProfileConfig) error {
	return validateProfileFloatBounds([]profileFloatBound{
		{p.UphillCost, 0, 200, "uphill_cost %.2f out of range [0, 200]"},
		{p.DownhillCost, 0, 200, "downhill_cost %.2f out of range [0, 200]"},
		{p.UphillCutoffPct, 0, 30, "uphill_cutoff_pct %.2f out of range [0, 30]"},
		{p.DownhillCutoffPct, 0, 30, "downhill_cutoff_pct %.2f out of range [0, 30]"},
		{p.ElevPenaltyBuffer, 0, 50, "elev_penalty_buffer_m %.2f out of range [0, 50]"},
		{p.ElevMaxBuffer, 0, 100, "elev_max_buffer_m %.2f out of range [0, 100]"},
		{p.ElevBufferReduce, 0, 1, "elev_buffer_reduce %.4f out of range [0, 1]"},
	})
}

func validateProfileDifficulty(p ProfileConfig) error {
	// -1 explicitly clears an inherited limit. It is not a grade.
	if p.MaxSacScale != nil && *p.MaxSacScale == -1 {
		p.MaxSacScale = nil
	}
	if p.MaxMtbScale != nil && *p.MaxMtbScale == -1 {
		p.MaxMtbScale = nil
	}
	return validateProfileIntBounds([]profileIntBound{
		{p.MaxSacScale, 0, 6, "max_sac_scale %d out of range [0, 6]"},
		{p.SacPreferred, 0, 6, "sac_preferred %d out of range [0, 6]"},
		{p.MaxMtbScale, 0, 5, "max_mtb_scale %d out of range [0, 5]"},
		{p.MaxViaFerrata, 0, 6, "max_via_ferrata %d out of range [0, 6]"},
	})
}

func validateProfilePreferences(p ProfileConfig) error {
	if !ValidSurfaceTendency(p.SurfaceTendency) {
		return fmt.Errorf("unknown surface_tendency %q", p.SurfaceTendency)
	}
	return validateProfileFloatBounds([]profileFloatBound{
		{p.ForestBonus, 0, 1, "forest_bonus %.4f out of range [0, 1]"},
		{p.NoisePenalty, 0, 1, "noise_penalty %.4f out of range [0, 1]"},
		{p.TrafficPenalty, 0, 1, "traffic_penalty %.4f out of range [0, 1]"},
		{p.ProtectedBonus, 0, 1, "protected_bonus %.4f out of range [0, 1]"},
		{p.CyclerouteBoost, 0, 1, "cycleroute_boost %.4f out of range [0, 1]"},
		{p.HikerouteBoost, 0, 1, "hikeroute_boost %.4f out of range [0, 1]"},
		{p.PathPreference, 0, 30, "path_preference %.2f out of range [0, 30]"},
		{p.TurnCost, 0, 150, "turn_cost %.2f out of range [0, 150]"},
		{p.Pass0Coefficient, 1.0, 5.0, "pass0_coefficient %.4f out of range [1.0, 5.0]"},
		{p.SnapThresholdM, 10, 500, "snap_threshold_m %.2f out of range [10, 500]"},
	})
}

func validateProfileHighwayCosts(p ProfileConfig) error {
	fields := [...]struct {
		name  string
		value *float32
	}{
		{"path_cost", p.PathCost},
		{"track_cost", p.TrackCost},
		{"track_grade1_cost", p.TrackGrade1Cost},
		{"track_grade2_cost", p.TrackGrade2Cost},
		{"track_grade3_cost", p.TrackGrade3Cost},
		{"track_grade4_cost", p.TrackGrade4Cost},
		{"track_grade5_cost", p.TrackGrade5Cost},
		{"footway_cost", p.FootwayCost},
		{"cycleway_cost", p.CyclewayCost},
		{"bridleway_cost", p.BridlewayCost},
		{"pedestrian_cost", p.PedestrianCost},
		{"residential_cost", p.ResidentialCost},
		{"service_cost", p.ServiceCost},
		{"unclassified_cost", p.UnclassifiedCost},
		{"tertiary_cost", p.TertiaryCost},
		{"secondary_cost", p.SecondaryCost},
		{"primary_cost", p.PrimaryCost},
	}
	for _, field := range fields {
		if field.value != nil && (*field.value < 0.5 || *field.value > maxHighwayCost) {
			return fmt.Errorf("%s %.4f out of range [0.5, 50]", field.name, *field.value)
		}
	}
	return nil
}

// ValidateFullProfile runs all validations on a complete profile config:
// field ranges (ValidateProfileConfig), builtin completeness, and sport types.
func ValidateFullProfile(cfg ProfileConfig, sportTypes []string) error {
	if err := ValidateProfileConfig(cfg); err != nil {
		return err
	}
	if err := ValidateBuiltinCompleteness(cfg); err != nil {
		return fmt.Errorf("profile config incomplete: %w", err)
	}
	preds := cfg.Predicates
	if len(preds) == 0 {
		var err error
		preds, err = sport.PredicatesFromSportTypes(sportTypes)
		if err != nil {
			return err
		}
	}
	return sport.ValidatePredicates(preds, false)
}

// ValidateSportTypes checks that each entry in types is a known sport type key
// as registered in the sport taxonomy.
func ValidateSportTypes(types []string) error {
	for _, t := range types {
		if _, ok := sport.GetSportDef(t); !ok {
			return fmt.Errorf("unknown sport type %q", t)
		}
	}
	return nil
}
