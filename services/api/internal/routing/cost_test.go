package routing

import (
	"math"
	"testing"
)

func TestCostMin(t *testing.T) {
	tests := []struct {
		name string
		ecf  EdgeCostFactors
		want float32
	}{
		{"flat lowest", EdgeCostFactors{Flat: 1.0, Up: 2.0, Down: 3.0}, 1.0},
		{"up lowest", EdgeCostFactors{Flat: 5.0, Up: 1.5, Down: 3.0}, 1.5},
		{"down lowest", EdgeCostFactors{Flat: 5.0, Up: 3.0, Down: 0.8}, 0.8},
		{"up zero uses flat", EdgeCostFactors{Flat: 2.0, Up: 0, Down: 3.0}, 2.0},
		{"down zero uses flat", EdgeCostFactors{Flat: 2.0, Up: 3.0, Down: 0}, 2.0},
		{"both zero", EdgeCostFactors{Flat: 1.5, Up: 0, Down: 0}, 1.5},
		{"blocked", EdgeCostFactors{Flat: costBlocked, Up: 0, Down: 0}, costBlocked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.ecf.CostMin()
			if got != tt.want {
				t.Errorf("CostMin() = %f, want %f", got, tt.want)
			}
		})
	}
}

func TestSlopeWeightedCostFactor(t *testing.T) {
	tests := []struct {
		name           string
		ecf            EdgeCostFactors
		up, down, want float32
	}{
		{"flat", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, 0, 0, 2},
		{"uphill", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, 1, 0, 6},
		{"downhill", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, 0, 1, 4},
		{"mixed", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, .25, .5, 4},
		{"missing uphill", EdgeCostFactors{Flat: 2, Down: 4}, .25, .5, 3},
		{"missing downhill", EdgeCostFactors{Flat: 2, Up: 6}, .25, .5, 3},
		{"both missing", EdgeCostFactors{Flat: 2}, .25, .5, 2},
		{"overlapping weights", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, .75, .75, 7.5},
		{"negative weight", EdgeCostFactors{Flat: 2, Up: 6, Down: 4}, -.25, .5, 2},
		{"blocked factor", EdgeCostFactors{Flat: costBlocked}, .25, .5, costBlocked},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.ecf.slopeWeighted(tt.up, tt.down); math.Float32bits(got) != math.Float32bits(tt.want) {
				t.Fatalf("slopeWeighted(%v, %v) = %v, want %v", tt.up, tt.down, got, tt.want)
			}
		})
	}
}

func TestSlopeWeightedCostFactorNonFinite(t *testing.T) {
	for _, tc := range []struct {
		ecf      EdgeCostFactors
		up, down float32
	}{
		{EdgeCostFactors{Flat: 2}, float32(math.NaN()), .5},
		{EdgeCostFactors{Flat: float32(math.NaN())}, .25, .5},
		{EdgeCostFactors{Flat: 2, Up: float32(math.Inf(1))}, 0, 0},
	} {
		if got := tc.ecf.slopeWeighted(tc.up, tc.down); !math.IsNaN(float64(got)) {
			t.Fatalf("non-finite factors must propagate NaN, got %v", got)
		}
	}
}
