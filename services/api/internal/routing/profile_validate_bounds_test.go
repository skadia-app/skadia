package routing

import (
	"fmt"
	"testing"
)

func TestProfileValidationBoundsAndOrder(t *testing.T) {
	fields := []struct {
		name      string
		set       func(*ProfileConfig, float32)
		clear     func(*ProfileConfig)
		low, high float32
		message   string
	}{
		{"UphillCost", func(p *ProfileConfig, v float32) { p.UphillCost = new(float32(v)) }, func(p *ProfileConfig) { p.UphillCost = nil }, 0, 200, "uphill_cost %.2f out of range [0, 200]"},
		{"DownhillCost", func(p *ProfileConfig, v float32) { p.DownhillCost = new(float32(v)) }, func(p *ProfileConfig) { p.DownhillCost = nil }, 0, 200, "downhill_cost %.2f out of range [0, 200]"},
		{"UphillCutoffPct", func(p *ProfileConfig, v float32) { p.UphillCutoffPct = new(float32(v)) }, func(p *ProfileConfig) { p.UphillCutoffPct = nil }, 0, 30, "uphill_cutoff_pct %.2f out of range [0, 30]"},
		{"DownhillCutoffPct", func(p *ProfileConfig, v float32) { p.DownhillCutoffPct = new(float32(v)) }, func(p *ProfileConfig) { p.DownhillCutoffPct = nil }, 0, 30, "downhill_cutoff_pct %.2f out of range [0, 30]"},
		{"ElevPenaltyBuffer", func(p *ProfileConfig, v float32) { p.ElevPenaltyBuffer = new(float32(v)) }, func(p *ProfileConfig) { p.ElevPenaltyBuffer = nil }, 0, 50, "elev_penalty_buffer_m %.2f out of range [0, 50]"},
		{"ElevMaxBuffer", func(p *ProfileConfig, v float32) { p.ElevMaxBuffer = new(float32(v)) }, func(p *ProfileConfig) { p.ElevMaxBuffer = nil }, 0, 100, "elev_max_buffer_m %.2f out of range [0, 100]"},
		{"ElevBufferReduce", func(p *ProfileConfig, v float32) { p.ElevBufferReduce = new(float32(v)) }, func(p *ProfileConfig) { p.ElevBufferReduce = nil }, 0, 1, "elev_buffer_reduce %.4f out of range [0, 1]"},
		{"MaxSacScale", func(p *ProfileConfig, v float32) { p.MaxSacScale = new(int(v)) }, func(p *ProfileConfig) { p.MaxSacScale = nil }, 0, 6, "max_sac_scale %d out of range [0, 6]"},
		{"SacPreferred", func(p *ProfileConfig, v float32) { p.SacPreferred = new(int(v)) }, func(p *ProfileConfig) { p.SacPreferred = nil }, 0, 6, "sac_preferred %d out of range [0, 6]"},
		{"MaxMtbScale", func(p *ProfileConfig, v float32) { p.MaxMtbScale = new(int(v)) }, func(p *ProfileConfig) { p.MaxMtbScale = nil }, 0, 5, "max_mtb_scale %d out of range [0, 5]"},
		{"MaxViaFerrata", func(p *ProfileConfig, v float32) { p.MaxViaFerrata = new(int(v)) }, func(p *ProfileConfig) { p.MaxViaFerrata = nil }, 0, 6, "max_via_ferrata %d out of range [0, 6]"},
		{"ForestBonus", func(p *ProfileConfig, v float32) { p.ForestBonus = new(float32(v)) }, func(p *ProfileConfig) { p.ForestBonus = nil }, 0, 1, "forest_bonus %.4f out of range [0, 1]"},
		{"NoisePenalty", func(p *ProfileConfig, v float32) { p.NoisePenalty = new(float32(v)) }, func(p *ProfileConfig) { p.NoisePenalty = nil }, 0, 1, "noise_penalty %.4f out of range [0, 1]"},
		{"TrafficPenalty", func(p *ProfileConfig, v float32) { p.TrafficPenalty = new(float32(v)) }, func(p *ProfileConfig) { p.TrafficPenalty = nil }, 0, 1, "traffic_penalty %.4f out of range [0, 1]"},
		{"ProtectedBonus", func(p *ProfileConfig, v float32) { p.ProtectedBonus = new(float32(v)) }, func(p *ProfileConfig) { p.ProtectedBonus = nil }, 0, 1, "protected_bonus %.4f out of range [0, 1]"},
		{"CyclerouteBoost", func(p *ProfileConfig, v float32) { p.CyclerouteBoost = new(float32(v)) }, func(p *ProfileConfig) { p.CyclerouteBoost = nil }, 0, 1, "cycleroute_boost %.4f out of range [0, 1]"},
		{"HikerouteBoost", func(p *ProfileConfig, v float32) { p.HikerouteBoost = new(float32(v)) }, func(p *ProfileConfig) { p.HikerouteBoost = nil }, 0, 1, "hikeroute_boost %.4f out of range [0, 1]"},
		{"PathPreference", func(p *ProfileConfig, v float32) { p.PathPreference = new(float32(v)) }, func(p *ProfileConfig) { p.PathPreference = nil }, 0, 30, "path_preference %.2f out of range [0, 30]"},
		{"TurnCost", func(p *ProfileConfig, v float32) { p.TurnCost = new(float32(v)) }, func(p *ProfileConfig) { p.TurnCost = nil }, 0, 150, "turn_cost %.2f out of range [0, 150]"},
		{"Pass0Coefficient", func(p *ProfileConfig, v float32) { p.Pass0Coefficient = new(float32(v)) }, func(p *ProfileConfig) { p.Pass0Coefficient = nil }, 1.0, 5.0, "pass0_coefficient %.4f out of range [1.0, 5.0]"},
		{"SnapThresholdM", func(p *ProfileConfig, v float32) { p.SnapThresholdM = new(float32(v)) }, func(p *ProfileConfig) { p.SnapThresholdM = nil }, 10, 500, "snap_threshold_m %.2f out of range [10, 500]"},
		{"PathCost", func(p *ProfileConfig, v float32) { p.PathCost = new(v) }, func(p *ProfileConfig) { p.PathCost = nil }, 0.5, 50, "path_cost %.4f out of range [0.5, 50]"},
		{"TrackCost", func(p *ProfileConfig, v float32) { p.TrackCost = new(v) }, func(p *ProfileConfig) { p.TrackCost = nil }, 0.5, 50, "track_cost %.4f out of range [0.5, 50]"},
		{"TrackGrade1Cost", func(p *ProfileConfig, v float32) { p.TrackGrade1Cost = new(v) }, func(p *ProfileConfig) { p.TrackGrade1Cost = nil }, 0.5, 50, "track_grade1_cost %.4f out of range [0.5, 50]"},
		{"TrackGrade2Cost", func(p *ProfileConfig, v float32) { p.TrackGrade2Cost = new(v) }, func(p *ProfileConfig) { p.TrackGrade2Cost = nil }, 0.5, 50, "track_grade2_cost %.4f out of range [0.5, 50]"},
		{"TrackGrade3Cost", func(p *ProfileConfig, v float32) { p.TrackGrade3Cost = new(v) }, func(p *ProfileConfig) { p.TrackGrade3Cost = nil }, 0.5, 50, "track_grade3_cost %.4f out of range [0.5, 50]"},
		{"TrackGrade4Cost", func(p *ProfileConfig, v float32) { p.TrackGrade4Cost = new(v) }, func(p *ProfileConfig) { p.TrackGrade4Cost = nil }, 0.5, 50, "track_grade4_cost %.4f out of range [0.5, 50]"},
		{"TrackGrade5Cost", func(p *ProfileConfig, v float32) { p.TrackGrade5Cost = new(v) }, func(p *ProfileConfig) { p.TrackGrade5Cost = nil }, 0.5, 50, "track_grade5_cost %.4f out of range [0.5, 50]"},
		{"FootwayCost", func(p *ProfileConfig, v float32) { p.FootwayCost = new(v) }, func(p *ProfileConfig) { p.FootwayCost = nil }, 0.5, 50, "footway_cost %.4f out of range [0.5, 50]"},
		{"CyclewayCost", func(p *ProfileConfig, v float32) { p.CyclewayCost = new(v) }, func(p *ProfileConfig) { p.CyclewayCost = nil }, 0.5, 50, "cycleway_cost %.4f out of range [0.5, 50]"},
		{"BridlewayCost", func(p *ProfileConfig, v float32) { p.BridlewayCost = new(v) }, func(p *ProfileConfig) { p.BridlewayCost = nil }, 0.5, 50, "bridleway_cost %.4f out of range [0.5, 50]"},
		{"PedestrianCost", func(p *ProfileConfig, v float32) { p.PedestrianCost = new(v) }, func(p *ProfileConfig) { p.PedestrianCost = nil }, 0.5, 50, "pedestrian_cost %.4f out of range [0.5, 50]"},
		{"ResidentialCost", func(p *ProfileConfig, v float32) { p.ResidentialCost = new(v) }, func(p *ProfileConfig) { p.ResidentialCost = nil }, 0.5, 50, "residential_cost %.4f out of range [0.5, 50]"},
		{"ServiceCost", func(p *ProfileConfig, v float32) { p.ServiceCost = new(v) }, func(p *ProfileConfig) { p.ServiceCost = nil }, 0.5, 50, "service_cost %.4f out of range [0.5, 50]"},
		{"UnclassifiedCost", func(p *ProfileConfig, v float32) { p.UnclassifiedCost = new(v) }, func(p *ProfileConfig) { p.UnclassifiedCost = nil }, 0.5, 50, "unclassified_cost %.4f out of range [0.5, 50]"},
		{"TertiaryCost", func(p *ProfileConfig, v float32) { p.TertiaryCost = new(v) }, func(p *ProfileConfig) { p.TertiaryCost = nil }, 0.5, 50, "tertiary_cost %.4f out of range [0.5, 50]"},
		{"SecondaryCost", func(p *ProfileConfig, v float32) { p.SecondaryCost = new(v) }, func(p *ProfileConfig) { p.SecondaryCost = nil }, 0.5, 50, "secondary_cost %.4f out of range [0.5, 50]"},
		{"PrimaryCost", func(p *ProfileConfig, v float32) { p.PrimaryCost = new(v) }, func(p *ProfileConfig) { p.PrimaryCost = nil }, 0.5, 50, "primary_cost %.4f out of range [0.5, 50]"},
	}
	var allInvalid ProfileConfig
	for _, field := range fields {
		field.set(&allInvalid, field.high+1)
	}
	for _, field := range fields {
		t.Run(field.name, func(t *testing.T) {
			for _, value := range []float32{field.low, field.high} {
				var p ProfileConfig
				field.set(&p, value)
				if err := ValidateProfileConfig(p); err != nil {
					t.Fatalf("boundary %v: %v", value, err)
				}
			}
			below := field.low - 1
			if field.name == "MaxSacScale" || field.name == "MaxMtbScale" {
				var unlimited ProfileConfig
				field.set(&unlimited, -1)
				if err := ValidateProfileConfig(unlimited); err != nil {
					t.Fatal(err)
				}
				below = -2
			}
			for _, value := range []float32{below, field.high + 1} {
				var p ProfileConfig
				field.set(&p, value)
				var formatted any = value
				if field.name == "MaxSacScale" || field.name == "SacPreferred" || field.name == "MaxMtbScale" || field.name == "MaxViaFerrata" {
					formatted = int(value)
				}
				want := fmt.Sprintf(field.message, formatted)
				if err := ValidateProfileConfig(p); err == nil || err.Error() != want {
					t.Fatalf("value %v: error %v, want %q", value, err, want)
				}
			}
			only := ProfileConfig{}
			field.set(&only, field.high+1)
			want := ValidateProfileConfig(only)
			if got := ValidateProfileConfig(allInvalid); got == nil || got.Error() != want.Error() {
				t.Fatalf("first-error order: got %v, want %v", got, want)
			}
		})
		field.clear(&allInvalid)
	}
	if err := ValidateProfileConfig(allInvalid); err != nil {
		t.Fatalf("nil fields: %v", err)
	}
}
