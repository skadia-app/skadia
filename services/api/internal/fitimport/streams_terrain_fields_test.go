package fitimport

import (
	"testing"

	"github.com/muktihari/fit/profile/mesgdef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// TestExtractStreams_TerrainAndMovementFields pins grade, vertical speed, GPS
// accuracy, calories, resistance, total cycles, accumulated power, absolute
// pressure and ascent rate for a recorded sample, a sample of zeros and a
// sample without values.
func TestExtractStreams_TerrainAndMovementFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.Grade = 550
	full.VerticalSpeed = -250
	full.GpsAccuracy = 3
	full.Calories = 42
	full.Resistance = 7
	full.TotalCycles = 1200
	full.AccumulatedPower = 90000
	full.AbsolutePressure = 95000
	full.AscentRate = 500

	zeros := mesgdef.NewRecord(nil)
	zeros.Grade = 0
	zeros.VerticalSpeed = 0
	zeros.GpsAccuracy = 0
	zeros.Calories = 0
	zeros.Resistance = 0
	zeros.TotalCycles = 0
	zeros.AccumulatedPower = 0
	zeros.AbsolutePressure = 0
	zeros.AscentRate = 0

	empty := mesgdef.NewRecord(nil)

	checkStreamFields(t, []*mesgdef.Record{full, zeros, empty}, []streamFieldCase{
		{"GradePct", func(p model.StreamPoint) string { return shown(p.GradePct) }, [3]string{"5.5", "0", "nil"}},
		{"VerticalSpeedMs", func(p model.StreamPoint) string { return shown(p.VerticalSpeedMs) }, [3]string{"-0.25", "0", "nil"}},
		{"GpsAccuracyM", func(p model.StreamPoint) string { return shown(p.GpsAccuracyM) }, [3]string{"3", "0", "nil"}},
		{"Calories", func(p model.StreamPoint) string { return shown(p.Calories) }, [3]string{"42", "0", "nil"}},
		{"Resistance", func(p model.StreamPoint) string { return shown(p.Resistance) }, [3]string{"7", "0", "nil"}},
		{"TotalCycles", func(p model.StreamPoint) string { return shown(p.TotalCycles) }, [3]string{"1200", "0", "nil"}},
		{"AccumulatedPowerW", func(p model.StreamPoint) string { return shown(p.AccumulatedPowerW) }, [3]string{"90000", "0", "nil"}},
		{"AbsolutePressurePa", func(p model.StreamPoint) string { return shown(p.AbsolutePressurePa) }, [3]string{"95000", "0", "nil"}},
		{"AscentRateMs", func(p model.StreamPoint) string { return shown(p.AscentRateMs) }, [3]string{"0.5", "0", "nil"}},
	})
}
