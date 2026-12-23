package database

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func TestConversionBindingFollowsTheJournal(t *testing.T) {
	bike := workshopGear("bike")
	codes := func(p workshop.Projection) []string {
		return workshopIssueCodes((&workshopSnapshot{}).conversionBinding(p, bike))
	}
	recorded := &workshop.Takeover{Evidence: workshop.LegacyEvidence{Rotations: []workshop.LegacyRotation{{ID: "g", GearID: "bike"}}}}
	taken := *recorded
	taken.Rotations = &workshop.RotationBaseline{Groups: []workshop.RotationGroup{{ID: "g", GearID: "bike"}}}
	group := []workshop.RotationGroup{{ID: "g", GearID: "bike"}}
	for name, tc := range map[string]struct {
		p    workshop.Projection
		want int
	}{
		"not taken over":     {workshop.Projection{Legacy: recorded}, 1},
		"taken over":         {workshop.Projection{Legacy: &taken, Rotations: group}, 1},
		"dissolved since":    {workshop.Projection{Legacy: &taken}, 0},
		"set up since":       {workshop.Projection{Legacy: recorded, Rotations: group, Operations: []workshop.Operation{{Kind: "rotation", Target: bike}}}, 1},
		"rotation elsewhere": {workshop.Projection{Rotations: []workshop.RotationGroup{{ID: "h", GearID: "other"}}}, 0},
	} {
		if got := codes(tc.p); len(got) != tc.want || len(got) > 0 && got[0] != "conversionRotation" {
			t.Errorf("%s: %v", name, got)
		}
	}
}
