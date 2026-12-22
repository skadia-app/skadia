package sport

import "testing"

func TestHasIndoorForm(t *testing.T) {
	for sportType, want := range map[string]bool{"running": true, "cycling": true, "rowing": true, "hiking": false, "invented": false} {
		if got := HasIndoorForm(sportType); got != want {
			t.Errorf("HasIndoorForm(%s) = %v, want %v", sportType, got, want)
		}
	}
}

func TestIsRefinement(t *testing.T) {
	for _, tc := range []struct {
		broad, specific string
		want            bool
	}{
		{"paddling", "kayaking", true},
		{"kayaking", "paddling", false},
		{"training", "strength_training", true},
		{"training", "tennis", true},
		{"training", "fitness_equipment", true},
		{"fitness_equipment", "training", false},
		{"training", "running", false},
		{"training", "training", false},
		{"paddling", "cycling", false},
		{"swimming", "diving", false},
		{"unknown", "cycling", false},
		{"training", "unknown", false},
	} {
		if got := IsRefinement(tc.broad, tc.specific); got != tc.want {
			t.Errorf("IsRefinement(%s, %s) = %v, want %v", tc.broad, tc.specific, got, tc.want)
		}
	}
}
