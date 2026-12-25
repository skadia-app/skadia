package fitimport

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestExtractStreams_CourseAndDeviceFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.TimeFromCourse = -1500
	full.ActivityType = typedef.ActivityTypeCycling
	full.DeviceIndex = 3

	zeros := mesgdef.NewRecord(nil)
	zeros.TimeFromCourse = 0
	zeros.ActivityType = 0
	zeros.DeviceIndex = 0

	checkStreamFields(t, []*mesgdef.Record{full, zeros, mesgdef.NewRecord(nil)}, []streamFieldCase{
		{"TimeFromCourseS", func(p model.StreamPoint) string { return shown(p.TimeFromCourseS) }, [3]string{"-1.5", "0", "nil"}},
		{"ActivityType", func(p model.StreamPoint) string { return shown(p.ActivityType) }, [3]string{"2", "0", "nil"}},
		{"DeviceIndex", func(p model.StreamPoint) string { return shown(p.DeviceIndex) }, [3]string{"3", "0", "nil"}},
	})
}

// TestExtractStreams_PowerPhases uses arrays with an invalid element in the
// second sample and arrays that are too short in the third.
func TestExtractStreams_PowerPhases(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.LeftPowerPhase = []uint8{0, 32}
	full.LeftPowerPhasePeak = []uint8{64, 96}
	full.RightPowerPhase = []uint8{128, 160}
	full.RightPowerPhasePeak = []uint8{192, 224}

	partial := mesgdef.NewRecord(nil)
	partial.LeftPowerPhase = []uint8{0xFF, 32}
	partial.LeftPowerPhasePeak = []uint8{64, 0xFF}
	partial.RightPowerPhase = []uint8{0xFF, 0xFF}
	partial.RightPowerPhasePeak = []uint8{192, 224, 32}

	short := mesgdef.NewRecord(nil)
	short.LeftPowerPhase = []uint8{32}
	short.LeftPowerPhasePeak = []uint8{}

	degrees := func(p *float64) string {
		if p == nil {
			return "nil"
		}
		return shown(new(math.Round(*p)))
	}
	checkStreamFields(t, []*mesgdef.Record{full, partial, short}, []streamFieldCase{
		{"LeftPowerPhaseStartDeg", func(p model.StreamPoint) string { return degrees(p.LeftPowerPhaseStartDeg) }, [3]string{"0", "nil", "nil"}},
		{"LeftPowerPhaseEndDeg", func(p model.StreamPoint) string { return degrees(p.LeftPowerPhaseEndDeg) }, [3]string{"45", "45", "nil"}},
		{"LeftPowerPhasePeakStartDeg", func(p model.StreamPoint) string { return degrees(p.LeftPowerPhasePeakStartDeg) }, [3]string{"90", "90", "nil"}},
		{"LeftPowerPhasePeakEndDeg", func(p model.StreamPoint) string { return degrees(p.LeftPowerPhasePeakEndDeg) }, [3]string{"135", "nil", "nil"}},
		{"RightPowerPhaseStartDeg", func(p model.StreamPoint) string { return degrees(p.RightPowerPhaseStartDeg) }, [3]string{"180", "nil", "nil"}},
		{"RightPowerPhaseEndDeg", func(p model.StreamPoint) string { return degrees(p.RightPowerPhaseEndDeg) }, [3]string{"225", "nil", "nil"}},
		{"RightPowerPhasePeakStartDeg", func(p model.StreamPoint) string { return degrees(p.RightPowerPhasePeakStartDeg) }, [3]string{"270", "270", "nil"}},
		{"RightPowerPhasePeakEndDeg", func(p model.StreamPoint) string { return degrees(p.RightPowerPhasePeakEndDeg) }, [3]string{"315", "315", "nil"}},
	})
}

func TestExtractStreams_BodyFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.TotalHemoglobinConc = 1250
	full.TotalHemoglobinConcMin = 1225
	full.TotalHemoglobinConcMax = 1275
	full.SaturatedHemoglobinPercent = 655
	full.SaturatedHemoglobinPercentMin = 605
	full.SaturatedHemoglobinPercentMax = 705
	full.CoreTemperature = 3725
	full.EnhancedRespirationRate = 1850
	full.CurrentStress = 4250
	full.BatterySoc = 151

	zeros := mesgdef.NewRecord(nil)
	zeros.TotalHemoglobinConc = 0
	zeros.TotalHemoglobinConcMin = 0
	zeros.TotalHemoglobinConcMax = 0
	zeros.SaturatedHemoglobinPercent = 0
	zeros.SaturatedHemoglobinPercentMin = 0
	zeros.SaturatedHemoglobinPercentMax = 0
	zeros.CoreTemperature = 0
	zeros.EnhancedRespirationRate = 0
	zeros.CurrentStress = 0
	zeros.BatterySoc = 0

	checkStreamFields(t, []*mesgdef.Record{full, zeros, mesgdef.NewRecord(nil)}, []streamFieldCase{
		{"TotalHemoglobinConc", func(p model.StreamPoint) string { return shown(p.TotalHemoglobinConc) }, [3]string{"12.5", "0", "nil"}},
		{"TotalHemoglobinConcMin", func(p model.StreamPoint) string { return shown(p.TotalHemoglobinConcMin) }, [3]string{"12.25", "0", "nil"}},
		{"TotalHemoglobinConcMax", func(p model.StreamPoint) string { return shown(p.TotalHemoglobinConcMax) }, [3]string{"12.75", "0", "nil"}},
		{"SaturatedHemoglobinPct", func(p model.StreamPoint) string { return shown(p.SaturatedHemoglobinPct) }, [3]string{"65.5", "0", "nil"}},
		{"SaturatedHemoglobinPctMin", func(p model.StreamPoint) string { return shown(p.SaturatedHemoglobinPctMin) }, [3]string{"60.5", "0", "nil"}},
		{"SaturatedHemoglobinPctMax", func(p model.StreamPoint) string { return shown(p.SaturatedHemoglobinPctMax) }, [3]string{"70.5", "0", "nil"}},
		{"CoreTemperatureC", func(p model.StreamPoint) string { return shown(p.CoreTemperatureC) }, [3]string{"37.25", "0", "nil"}},
		{"EnhancedRespirationRate", func(p model.StreamPoint) string { return shown(p.EnhancedRespirationRate) }, [3]string{"18.5", "0", "nil"}},
		{"CurrentStress", func(p model.StreamPoint) string { return shown(p.CurrentStress) }, [3]string{"42.5", "0", "nil"}},
		{"BatterySocPct", func(p model.StreamPoint) string { return shown(p.BatterySocPct) }, [3]string{"75.5", "0", "nil"}},
	})
}

func TestExtractStreams_BikeAndBallFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.MotorPower = 40000
	full.EbikeTravelRange = 61
	full.EbikeBatteryLevel = 82
	full.EbikeAssistMode = 2
	full.EbikeAssistLevelPercent = 63
	full.Grit = 1.5
	full.Flow = 2.25
	full.StrokeType = typedef.StrokeTypeForehand
	full.Zone = 4
	full.BallSpeed = 2750

	zeros := mesgdef.NewRecord(nil)
	zeros.MotorPower = 0
	zeros.EbikeTravelRange = 0
	zeros.EbikeBatteryLevel = 0
	zeros.EbikeAssistMode = 0
	zeros.EbikeAssistLevelPercent = 0
	zeros.Grit = 0
	zeros.Flow = 0
	zeros.StrokeType = 0
	zeros.Zone = 0
	zeros.BallSpeed = 0

	checkStreamFields(t, []*mesgdef.Record{full, zeros, mesgdef.NewRecord(nil)}, []streamFieldCase{
		{"MotorPowerW", func(p model.StreamPoint) string { return shown(p.MotorPowerW) }, [3]string{"40000", "0", "nil"}},
		{"EbikeTravelRangeKm", func(p model.StreamPoint) string { return shown(p.EbikeTravelRangeKm) }, [3]string{"61", "0", "nil"}},
		{"EbikeBatteryLevelPct", func(p model.StreamPoint) string { return shown(p.EbikeBatteryLevelPct) }, [3]string{"82", "0", "nil"}},
		{"EbikeAssistMode", func(p model.StreamPoint) string { return shown(p.EbikeAssistMode) }, [3]string{"2", "0", "nil"}},
		{"EbikeAssistLevelPct", func(p model.StreamPoint) string { return shown(p.EbikeAssistLevelPct) }, [3]string{"63", "0", "nil"}},
		{"Grit", func(p model.StreamPoint) string { return shown(p.Grit) }, [3]string{"1.5", "0", "nil"}},
		{"Flow", func(p model.StreamPoint) string { return shown(p.Flow) }, [3]string{"2.25", "0", "nil"}},
		{"StrokeType", func(p model.StreamPoint) string { return shown(p.StrokeType) }, [3]string{"3", "0", "nil"}},
		{"Zone", func(p model.StreamPoint) string { return shown(p.Zone) }, [3]string{"4", "0", "nil"}},
		{"BallSpeedMs", func(p model.StreamPoint) string { return shown(p.BallSpeedMs) }, [3]string{"27.5", "0", "nil"}},
	})
}

func TestExtractStreams_DivingFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.Depth = 18500
	full.NextStopDepth = 5250
	full.NextStopTime = 181
	full.TimeToSurface = 242
	full.NdlTime = 603
	full.CnsLoad = 14
	full.N2Load = 305
	full.AirTimeRemaining = 1806
	full.PressureSac = 125
	full.VolumeSac = 1550
	full.Rmv = 1675
	full.Po2 = 150

	zeros := mesgdef.NewRecord(nil)
	zeros.Depth = 0
	zeros.NextStopDepth = 0
	zeros.NextStopTime = 0
	zeros.TimeToSurface = 0
	zeros.NdlTime = 0
	zeros.CnsLoad = 0
	zeros.N2Load = 0
	zeros.AirTimeRemaining = 0
	zeros.PressureSac = 0
	zeros.VolumeSac = 0
	zeros.Rmv = 0
	zeros.Po2 = 0

	checkStreamFields(t, []*mesgdef.Record{full, zeros, mesgdef.NewRecord(nil)}, []streamFieldCase{
		{"DepthM", func(p model.StreamPoint) string { return shown(p.DepthM) }, [3]string{"18.5", "0", "nil"}},
		{"NextStopDepthM", func(p model.StreamPoint) string { return shown(p.NextStopDepthM) }, [3]string{"5.25", "0", "nil"}},
		{"NextStopTimeS", func(p model.StreamPoint) string { return shown(p.NextStopTimeS) }, [3]string{"181", "0", "nil"}},
		{"TimeToSurfaceS", func(p model.StreamPoint) string { return shown(p.TimeToSurfaceS) }, [3]string{"242", "0", "nil"}},
		{"NdlTimeS", func(p model.StreamPoint) string { return shown(p.NdlTimeS) }, [3]string{"603", "0", "nil"}},
		{"CnsLoadPct", func(p model.StreamPoint) string { return shown(p.CnsLoadPct) }, [3]string{"14", "0", "nil"}},
		{"N2LoadPct", func(p model.StreamPoint) string { return shown(p.N2LoadPct) }, [3]string{"305", "0", "nil"}},
		{"AirTimeRemainingS", func(p model.StreamPoint) string { return shown(p.AirTimeRemainingS) }, [3]string{"1806", "0", "nil"}},
		{"PressureSac", func(p model.StreamPoint) string { return shown(p.PressureSac) }, [3]string{"1.25", "0", "nil"}},
		{"VolumeSac", func(p model.StreamPoint) string { return shown(p.VolumeSac) }, [3]string{"15.5", "0", "nil"}},
		{"Rmv", func(p model.StreamPoint) string { return shown(p.Rmv) }, [3]string{"16.75", "0", "nil"}},
		{"Po2", func(p model.StreamPoint) string { return shown(p.Po2) }, [3]string{"1.5", "0", "nil"}},
	})
}

// TestExtractStreams_UndocumentedFields pins the fields read by number:
// stamina keeps zero and drops values outside 0-100, the grade-adjusted speed
// drops zero and values of another type.
func TestExtractStreams_UndocumentedFields(t *testing.T) {
	record := func(potential, stamina, gap proto.Value) *mesgdef.Record {
		rec := mesgdef.NewRecord(nil)
		rec.UnknownFields = []proto.Field{
			{FieldBase: &proto.FieldBase{Num: 137}, Value: potential},
			{FieldBase: &proto.FieldBase{Num: 138}, Value: stamina},
			{FieldBase: &proto.FieldBase{Num: 140}, Value: gap},
		}
		return rec
	}
	potential := func(p model.StreamPoint) string { return shown(p.PotentialStamina) }
	stamina := func(p model.StreamPoint) string { return shown(p.Stamina) }
	gap := func(p model.StreamPoint) string { return shown(p.GapSpeedMS) }

	checkStreamFields(t, []*mesgdef.Record{
		record(proto.Uint8(100), proto.Int8(60), proto.Uint32(2750)),
		record(proto.Uint8(0), proto.Int8(0), proto.Uint32(0)),
		record(proto.Uint8(101), proto.Int8(-1), proto.Uint32(math.MaxUint32)),
	}, []streamFieldCase{
		{"PotentialStamina", potential, [3]string{"100", "0", "nil"}},
		{"Stamina", stamina, [3]string{"60", "0", "nil"}},
		{"GapSpeedMS", gap, [3]string{"2.75", "nil", "nil"}},
	})
	checkStreamFields(t, []*mesgdef.Record{
		record(proto.Uint8(0xFF), proto.Uint16(50), proto.Uint16(2750)),
		record(proto.Value{}, proto.Value{}, proto.Value{}),
		mesgdef.NewRecord(nil),
	}, []streamFieldCase{
		{"PotentialStamina", potential, [3]string{"nil", "nil", "nil"}},
		{"Stamina", stamina, [3]string{"nil", "nil", "nil"}},
		{"GapSpeedMS", gap, [3]string{"nil", "nil", "nil"}},
	})
}

// TestExtractStreams_RepeatedFieldDescription pins that a second description
// of a developer field without a name replaces the scale but keeps the name.
func TestExtractStreams_RepeatedFieldDescription(t *testing.T) {
	named := mesgdef.NewFieldDescription(nil)
	named.DeveloperDataIndex = 0
	named.FieldDefinitionNumber = 4
	named.FieldName = []string{"Example ", "field"}
	named.Scale = 10

	unnamed := mesgdef.NewFieldDescription(nil)
	unnamed.DeveloperDataIndex = 0
	unnamed.FieldDefinitionNumber = 4
	unnamed.FieldName = []string{""}
	unnamed.Scale = 2

	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	rec.DeveloperFields = []proto.DeveloperField{{DeveloperDataIndex: 0, Num: 4, Value: proto.Uint16(50)}}

	got := ExtractStreams([]*mesgdef.Record{rec}, []*mesgdef.FieldDescription{named, unnamed})[0].DeveloperFields
	if want := map[string]any{"Example field": 25.0}; !reflect.DeepEqual(got, want) {
		t.Errorf("developer fields = %#v, want %#v", got, want)
	}
}

// TestExtractStreams_NonFiniteDeveloperFields pins that NaN and Inf are
// dropped from float fields of both sizes, which JSONB could not store.
func TestExtractStreams_NonFiniteDeveloperFields(t *testing.T) {
	rec := mesgdef.NewRecord(nil)
	rec.Timestamp = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for i, val := range []proto.Value{
		proto.Float32(1.5),
		proto.Float32(float32(math.NaN())),
		proto.Float32(float32(math.Inf(1))),
		proto.Float32(float32(math.Inf(-1))),
		proto.Float64(2.5),
		proto.Float64(math.NaN()),
		proto.Float64(math.Inf(1)),
	} {
		rec.DeveloperFields = append(rec.DeveloperFields, proto.DeveloperField{DeveloperDataIndex: 0, Num: uint8(i), Value: val})
	}

	got := ExtractStreams([]*mesgdef.Record{rec}, nil)[0].DeveloperFields
	if want := map[string]any{"0": float32(1.5), "4": 2.5}; !reflect.DeepEqual(got, want) {
		t.Errorf("developer fields = %#v, want %#v", got, want)
	}
}
