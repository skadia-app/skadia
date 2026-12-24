package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestExtractStreams_PedalAnalytics pins torque effectiveness, pedal
// smoothness and platform center offset for a recorded sample, a sample of
// zeros and a sample without values.
func TestExtractStreams_PedalAnalytics(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.LeftTorqueEffectiveness = 150
	full.RightTorqueEffectiveness = 151
	full.LeftPedalSmoothness = 40
	full.RightPedalSmoothness = 41
	full.CombinedPedalSmoothness = 45
	full.LeftPco = -6
	full.RightPco = 4

	zeros := mesgdef.NewRecord(nil)
	zeros.LeftTorqueEffectiveness = 0
	zeros.RightTorqueEffectiveness = 0
	zeros.LeftPedalSmoothness = 0
	zeros.RightPedalSmoothness = 0
	zeros.CombinedPedalSmoothness = 0
	zeros.LeftPco = 0
	zeros.RightPco = 0

	empty := mesgdef.NewRecord(nil)

	checkStreamFields(t, []*mesgdef.Record{full, zeros, empty}, []streamFieldCase{
		{"LeftTorqueEffectivenessPct", func(p model.StreamPoint) string { return shown(p.LeftTorqueEffectivenessPct) }, [3]string{"75", "0", "nil"}},
		{"RightTorqueEffectivenessPct", func(p model.StreamPoint) string { return shown(p.RightTorqueEffectivenessPct) }, [3]string{"75.5", "0", "nil"}},
		{"LeftPedalSmoothnessPct", func(p model.StreamPoint) string { return shown(p.LeftPedalSmoothnessPct) }, [3]string{"20", "0", "nil"}},
		{"RightPedalSmoothnessPct", func(p model.StreamPoint) string { return shown(p.RightPedalSmoothnessPct) }, [3]string{"20.5", "0", "nil"}},
		{"CombinedPedalSmoothnessPct", func(p model.StreamPoint) string { return shown(p.CombinedPedalSmoothnessPct) }, [3]string{"22.5", "0", "nil"}},
		{"LeftPcoMm", func(p model.StreamPoint) string { return shown(p.LeftPcoMm) }, [3]string{"-6", "0", "nil"}},
		{"RightPcoMm", func(p model.StreamPoint) string { return shown(p.RightPcoMm) }, [3]string{"4", "0", "nil"}},
	})
}
