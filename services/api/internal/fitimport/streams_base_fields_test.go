package fitimport

import (
	"fmt"
	"testing"
	"time"

	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// shown renders an optional stream value so that nil and zero stay apart.
func shown[T any](p *T) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// streamFieldCase names one stream field and its expected values in three
// samples.
type streamFieldCase struct {
	field string
	get   func(p model.StreamPoint) string
	want  [3]string
}

// checkStreamFields extracts three records, one second apart, and compares the
// named fields.
func checkStreamFields(t *testing.T, records []*mesgdef.Record, cases []streamFieldCase) {
	t.Helper()
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	for i, rec := range records {
		rec.Timestamp = start.Add(time.Duration(i) * time.Second)
	}
	streams := ExtractStreams(records, nil)
	if len(streams) != len(records) || len(streams) != 3 {
		t.Fatalf("got %d points from %d records, want 3", len(streams), len(records))
	}
	for _, c := range cases {
		got := [3]string{c.get(streams[0]), c.get(streams[1]), c.get(streams[2])}
		if got != c.want {
			t.Errorf("%s = %v, want %v", c.field, got, c.want)
		}
	}
}

// TestExtractStreams_BaseFields pins position, altitude, speed, distance,
// heart rate, power, cadence, temperature, running dynamics and balance for a
// fully recorded sample, a sample that uses the fallback fields, and a sample
// without values.
func TestExtractStreams_BaseFields(t *testing.T) {
	full := mesgdef.NewRecord(nil)
	full.PositionLat = 536870912   // 45°
	full.PositionLong = 1073741824 // 90°
	full.EnhancedAltitude = 3500
	full.Altitude = 2600 // loses against the enhanced field
	full.EnhancedSpeed = 2500
	full.Speed = 900 // loses against the enhanced field
	full.Distance = 0
	full.HeartRate = 120
	full.Power = 150
	full.Cadence = 80
	full.Temperature = 12
	full.StanceTime = 2500
	full.VerticalOscillation = 850
	full.StanceTimePercent = 3400
	full.LeftRightBalance = typedef.LeftRightBalance(0x80 | 52)

	fallback := mesgdef.NewRecord(nil)
	fallback.PositionLat = 536870912 // a latitude alone is no position
	fallback.EnhancedAltitude = 0
	fallback.Altitude = 3000
	fallback.EnhancedSpeed = 0
	fallback.Speed = 1500
	fallback.Distance = 0 // a zero after the first sample is no distance
	fallback.HeartRate = 0
	fallback.Power = 160
	fallback.Cadence = 82
	fallback.Temperature = -5
	fallback.StanceTime = 0
	fallback.VerticalOscillation = 0
	fallback.StanceTimePercent = 0
	fallback.LeftRightBalance = typedef.LeftRightBalance(48)

	empty := mesgdef.NewRecord(nil)
	empty.Altitude = 0 // below the plausible range
	empty.Distance = 1250

	checkStreamFields(t, []*mesgdef.Record{full, fallback, empty}, []streamFieldCase{
		{"Lat", func(p model.StreamPoint) string { return shown(p.Lat) }, [3]string{"45", "nil", "nil"}},
		{"Lng", func(p model.StreamPoint) string { return shown(p.Lng) }, [3]string{"90", "nil", "nil"}},
		{"AltitudeM", func(p model.StreamPoint) string { return shown(p.AltitudeM) }, [3]string{"200", "100", "nil"}},
		{"SpeedMS", func(p model.StreamPoint) string { return shown(p.SpeedMS) }, [3]string{"2.5", "1.5", "nil"}},
		{"DistanceM", func(p model.StreamPoint) string { return shown(p.DistanceM) }, [3]string{"0", "nil", "12.5"}},
		{"HeartRate", func(p model.StreamPoint) string { return shown(p.HeartRate) }, [3]string{"120", "nil", "nil"}},
		{"PowerW", func(p model.StreamPoint) string { return shown(p.PowerW) }, [3]string{"150", "160", "nil"}},
		{"Cadence", func(p model.StreamPoint) string { return shown(p.Cadence) }, [3]string{"80", "82", "nil"}},
		{"TemperatureC", func(p model.StreamPoint) string { return shown(p.TemperatureC) }, [3]string{"12", "-5", "nil"}},
		{"GroundContactTimeMs", func(p model.StreamPoint) string { return shown(p.GroundContactTimeMs) }, [3]string{"250", "nil", "nil"}},
		{"VerticalOscillationMm", func(p model.StreamPoint) string { return shown(p.VerticalOscillationMm) }, [3]string{"85", "nil", "nil"}},
		{"StanceTimePercent", func(p model.StreamPoint) string { return shown(p.StanceTimePercent) }, [3]string{"34", "nil", "nil"}},
		{"LeftRightBalance", func(p model.StreamPoint) string { return shown(p.LeftRightBalance) }, [3]string{"52", "48", "nil"}},
	})
}

// TestExtractStreams_AltitudeLimit pins that only the older altitude field is
// limited to values below 10,000 m.
func TestExtractStreams_AltitudeLimit(t *testing.T) {
	below := mesgdef.NewRecord(nil)
	below.Altitude = 52499
	limit := mesgdef.NewRecord(nil)
	limit.Altitude = 52500
	enhanced := mesgdef.NewRecord(nil)
	enhanced.EnhancedAltitude = 52500

	checkStreamFields(t, []*mesgdef.Record{below, limit, enhanced}, []streamFieldCase{
		{"AltitudeM", func(p model.StreamPoint) string { return shown(p.AltitudeM) }, [3]string{"9999.8", "nil", "10000"}},
	})
}

// TestExtractStreams_StartingZeroAfterSkippedRecord pins that a distance of
// zero counts in the first record that is kept, not in the first of the file.
func TestExtractStreams_StartingZeroAfterSkippedRecord(t *testing.T) {
	start := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	var records []*mesgdef.Record
	for _, at := range []time.Time{{}, start, start.Add(time.Second)} {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = at
		rec.Distance = 0
		records = append(records, rec)
	}

	streams := ExtractStreams(records, nil)
	if len(streams) != 2 {
		t.Fatalf("got %d points, want 2", len(streams))
	}
	if first, second := shown(streams[0].DistanceM), shown(streams[1].DistanceM); first != "0" || second != "nil" {
		t.Errorf("distances = %s and %s, want 0 and nil", first, second)
	}
}
