package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestExtractStreams_ExtendedRunningDynamics pins step length, vertical
// ratio, stance time balance and fractional cadence for a recorded sample, a
// sample of zeros and a sample without values.
func TestExtractStreams_ExtendedRunningDynamics(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.StepLength = 11500
	full.VerticalRatio = 850
	full.StanceTimeBalance = 5025
	full.FractionalCadence = 64

	zeros := mesgdef.NewRecord(nil)
	zeros.StepLength = 0
	zeros.VerticalRatio = 0
	zeros.StanceTimeBalance = 0
	zeros.FractionalCadence = 0

	empty := mesgdef.NewRecord(nil)

	checkStreamFields(t, []*mesgdef.Record{full, zeros, empty}, []streamFieldCase{
		{"StepLengthMm", func(p model.StreamPoint) string { return shown(p.StepLengthMm) }, [3]string{"1150", "0", "nil"}},
		{"VerticalRatioPct", func(p model.StreamPoint) string { return shown(p.VerticalRatioPct) }, [3]string{"8.5", "0", "nil"}},
		{"StanceTimeBalancePct", func(p model.StreamPoint) string { return shown(p.StanceTimeBalancePct) }, [3]string{"50.25", "0", "nil"}},
		{"FractionalCadence", func(p model.StreamPoint) string { return shown(p.FractionalCadence) }, [3]string{"0.5", "0", "nil"}},
	})
}
