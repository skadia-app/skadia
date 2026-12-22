package gpximport

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// buildMovingTimeTestGPX returns a synthetic GPX track in the mid-Atlantic
// (no real place) with one point every 10 s: movingSecs at about 3 m/s
// northwards, then stillSecs without moving. trkType is written as <type>
// when non-empty.
func buildMovingTimeTestGPX(trkType string, movingSecs, stillSecs int) string {
	const (
		baseLat = 0.0
		baseLon = -30.0
		step    = 10               // seconds between points
		dLat    = 30.0 / 111_320.0 // ~30 m per step = ~3 m/s
	)
	start := time.Date(2021, 5, 2, 8, 0, 0, 0, time.UTC)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk>`)
	if trkType != "" {
		fmt.Fprintf(&sb, "<type>%s</type>", trkType)
	}
	sb.WriteString("<trkseg>")
	lat := baseLat
	for off := 0; off <= movingSecs+stillSecs; off += step {
		if off > 0 && off <= movingSecs {
			lat += dLat
		}
		fmt.Fprintf(&sb, `<trkpt lat="%.7f" lon="%.7f"><ele>10</ele><time>%s</time></trkpt>`,
			lat, baseLon, start.Add(time.Duration(off)*time.Second).Format(time.RFC3339))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return sb.String()
}

// A GPX without a track type resolves to the unknown sport. Standing still
// must not count as moving time.
func TestParseGPX_UntypedTrackExcludesStandstillFromMovingTime(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildMovingTimeTestGPX("", 600, 600)), "untyped.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.SportType != "unknown" {
		t.Fatalf("SportType = %q, want unknown", data.SportType)
	}
	if data.ElapsedTimeS != 1200 {
		t.Fatalf("ElapsedTimeS = %d, want 1200", data.ElapsedTimeS)
	}
	if data.MovingTimeS != 600 {
		t.Fatalf("MovingTimeS = %d, want 600", data.MovingTimeS)
	}
}

// buildJitterTestGPX returns a synthetic untyped 1 Hz GPX track in the
// mid-Atlantic (no real place): movingSecs at 3 m/s northwards, then stillSecs
// standing still with 2-4 m of position noise around the stop.
func buildJitterTestGPX(movingSecs, stillSecs int) string {
	return buildTypedJitterTestGPX("", movingSecs, stillSecs)
}

// buildTypedJitterTestGPX is buildJitterTestGPX with trkType written as
// <type> when non-empty.
func buildTypedJitterTestGPX(trkType string, movingSecs, stillSecs int) string {
	const mPerDeg = 111_320.0
	start := time.Date(2021, 5, 2, 8, 0, 0, 0, time.UTC)

	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	sb.WriteString(`<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk>`)
	if trkType != "" {
		fmt.Fprintf(&sb, "<type>%s</type>", trkType)
	}
	sb.WriteString("<trkseg>")
	for i := 0; i <= movingSecs+stillSecs; i++ {
		north := float64(min(i, movingSecs)) * 3.0
		var dn, de float64
		if i > movingSecs {
			// Deterministic noise: radius 2-4 m, golden-angle bearing.
			r := 2 + 2*math.Mod(float64(i)*0.618034, 1)
			a := float64(i) * 2.399963
			dn, de = r*math.Cos(a), r*math.Sin(a)
		}
		fmt.Fprintf(&sb, `<trkpt lat="%.8f" lon="%.8f"><ele>10</ele><time>%s</time></trkpt>`,
			(north+dn)/mPerDeg, -30+de/mPerDeg, start.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
	}
	sb.WriteString("</trkseg></trk></gpx>")
	return sb.String()
}

// Position noise while standing still is not movement: an untyped 1 Hz track
// with 600 s at 3 m/s and 600 s of standstill jitter moves for about 600 s.
func TestParseGPX_StandstillJitterIsNotMovingTime(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildJitterTestGPX(600, 600)), "jitter.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.SportType != "unknown" {
		t.Fatalf("SportType = %q, want unknown", data.SportType)
	}
	if data.ElapsedTimeS != 1200 {
		t.Fatalf("ElapsedTimeS = %d, want 1200", data.ElapsedTimeS)
	}
	if data.MovingTimeS < 590 || data.MovingTimeS > 610 {
		t.Fatalf("MovingTimeS = %d, want about 600", data.MovingTimeS)
	}
}

// A track that never moves has (almost) no moving time; it does not fall
// back to the elapsed time.
func TestParseGPX_StationaryJitterTrackHasNoMovingTime(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildJitterTestGPX(0, 900)), "stationary.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.MovingTimeS > 30 {
		t.Fatalf("MovingTimeS = %d, want about 0", data.MovingTimeS)
	}
}

// A track typed generic carries no more information than an untyped one:
// standstill position noise must not count as moving time either.
func TestParseGPX_GenericTrackStandstillJitterIsNotMovingTime(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildTypedJitterTestGPX("generic", 600, 600)), "generic.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	if data.SportType != "generic" {
		t.Fatalf("SportType = %q, want generic", data.SportType)
	}
	if data.ElapsedTimeS != 1200 {
		t.Fatalf("ElapsedTimeS = %d, want 1200", data.ElapsedTimeS)
	}
	if data.MovingTimeS < 590 || data.MovingTimeS > 610 {
		t.Fatalf("MovingTimeS = %d, want about 600", data.MovingTimeS)
	}
}

func TestParseGPX_TotalsOriginsParserDerived(t *testing.T) {
	data, err := ParseGPX(strings.NewReader(buildMovingTimeTestGPX("", 600, 0)), "o.gpx")
	if err != nil {
		t.Fatalf("ParseGPX: %v", err)
	}
	want := model.TotalsOrigins{Distance: model.OriginParserDerived, Elevation: model.OriginParserDerived, MovingTime: model.OriginParserDerived}
	if data.TotalsOrigins != want {
		t.Fatalf("origins = %+v, want %+v", data.TotalsOrigins, want)
	}
}

func TestParseGPX_TimedTrackIncludesPause(t *testing.T) {
	raw := `<gpx version="1.1"><trk><type>running</type><trkseg>
<trkpt lat="0.001" lon="-31"><time>2023-02-04T20:00:00Z</time></trkpt>
<trkpt lat="0.002" lon="-31"><time>2023-02-04T20:00:30Z</time></trkpt>
</trkseg><trkseg>
<trkpt lat="0.002" lon="-31"><time>2023-02-05T05:00:00Z</time></trkpt>
<trkpt lat="0.003" lon="-31"><time>2023-02-05T05:00:30Z</time></trkpt>
</trkseg></trk></gpx>`
	data, err := ParseGPX(strings.NewReader(raw), "pause.gpx")
	if err != nil {
		t.Fatal(err)
	}
	if data.ElapsedTimeS != 9*3600+30 || data.TimerTimeS != nil || data.MovingTimeS != 60 || math.Abs(data.AvgSpeedMS-data.DistanceM/60) > 1e-6 {
		t.Errorf("elapsed=%d moving=%d avg speed=%f", data.ElapsedTimeS, data.MovingTimeS, data.AvgSpeedMS)
	}
}

func TestParseGPXSubsecond(t *testing.T) {
	raw := `<gpx version="1.1" creator="synthetic" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>cycling</type><trkseg>
 <trkpt lat="1" lon="-30"><time>2023-01-01T00:00:00Z</time></trkpt>
 <trkpt lat="1.0002" lon="-30"><time>2023-01-01T00:00:00.600Z</time></trkpt>
 <trkpt lat="1.0004" lon="-30"><time>2023-01-01T00:00:01.200Z</time></trkpt>
 </trkseg></trk></gpx>`
	data, err := ParseGPX(strings.NewReader(raw), "timing.gpx")
	if err != nil {
		t.Fatal(err)
	}
	if data.ElapsedTimeS != 1 || data.MovingTimeS > data.ElapsedTimeS {
		t.Errorf("elapsed=%d moving=%d", data.ElapsedTimeS, data.MovingTimeS)
	}
}

// A point written before the clock was set must not stretch the activity.
func TestParseGPXIgnoresWrongClockForDuration(t *testing.T) {
	const ride = `
<trkpt lat="0.001" lon="-31"><time>2023-02-04T10:00:00Z</time></trkpt>
<trkpt lat="0.002" lon="-31"><time>2023-02-04T10:00:30Z</time></trkpt>
<trkpt lat="0.003" lon="-31"><time>2023-02-04T10:01:00Z</time></trkpt>`
	for _, wrong := range []string{"1950-01-01T00:00:00Z", "2006-05-01T00:00:00Z", "2023-02-03T10:00:00Z", "2023-02-05T10:00:00Z", "2040-01-01T00:00:00Z"} {
		raw := `<gpx version="1.1"><trk><type>cycling</type><trkseg><trkpt lat="0.001" lon="-31"><time>` + wrong + `</time></trkpt>` + ride + `</trkseg></trk></gpx>`
		data, err := ParseGPX(strings.NewReader(raw), "clock.gpx")
		if err != nil {
			t.Fatal(err)
		}
		if data.ElapsedTimeS != 60 || !data.StartedAt.Equal(time.Date(2023, 2, 4, 10, 0, 0, 0, time.UTC)) {
			t.Errorf("%s: start=%v elapsed=%d, want 60", wrong, data.StartedAt, data.ElapsedTimeS)
		}
	}
}
