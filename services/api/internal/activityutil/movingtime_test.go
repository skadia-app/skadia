package activityutil

import (
	"math"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCalcMovingTimeForTupleUsesSportThreshold(t *testing.T) {
	slow := 0.3
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &slow},
		{Time: time.Unix(10, 0), SpeedMS: &slow},
	}
	if got := CalcMovingTimeForTuple(streams, "walking", ""); got != 10 {
		t.Fatalf("walking moving time = %d, want 10", got)
	}
	if got := CalcMovingTimeForTuple(streams, "running", ""); got != 0 {
		t.Fatalf("running moving time = %d, want 0", got)
	}
}

func TestStreamMovingTimeUsesTupleAndFallback(t *testing.T) {
	slow := 0.3
	still := 0.0
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &slow},
		{Time: time.Unix(10, 0), SpeedMS: &slow},
		{Time: time.Unix(20, 0), SpeedMS: &still},
	}
	if got := StreamMovingTime(streams, "walking", "", 99); got != 10 {
		t.Fatalf("walking moving time = %d, want 10", got)
	}
	// Speed data below the running threshold: the track did not move, so the
	// answer is 0, not the fallback.
	if got := StreamMovingTime(streams, "running", "", 99); got != 0 {
		t.Fatalf("running moving time = %d, want 0", got)
	}
	// Neither speed nor positions: the streams cannot tell, use the fallback.
	hrOnly := []model.StreamPoint{{Time: time.Unix(0, 0)}, {Time: time.Unix(10, 0)}}
	if got := StreamMovingTime(hrOnly, "running", "", 99); got != 99 {
		t.Fatalf("moving time without speed or positions = %d, want fallback 99", got)
	}
}

// jitterTrack returns a synthetic 1 Hz track in the mid-Atlantic (no real
// place): movingSecs at 3 m/s northwards, then stillSecs standing still with
// 2-4 m of position noise around the stop, as a receiver reports it. Speed
// is derived from consecutive positions, as the GPX parser does.
func jitterTrack(movingSecs, stillSecs int) []model.StreamPoint {
	const mPerDeg = 111_320.0
	var pts []model.StreamPoint
	var prevLat, prevLng float64
	for i := 0; i <= movingSecs+stillSecs; i++ {
		north := float64(min(i, movingSecs)) * 3.0
		var dn, de float64
		if i > movingSecs {
			// Deterministic noise: radius 2-4 m, golden-angle bearing.
			r := 2 + 2*math.Mod(float64(i)*0.618034, 1)
			a := float64(i) * 2.399963
			dn, de = r*math.Cos(a), r*math.Sin(a)
		}
		lat := (north + dn) / mPerDeg
		lng := -30 + de/mPerDeg
		p := model.StreamPoint{Time: time.Unix(int64(i), 0), Lat: new(lat), Lng: new(lng)}
		if i > 0 {
			p.SpeedMS = new(HaversineMeters(prevLat, prevLng, lat, lng))
		}
		prevLat, prevLng = lat, lng
		pts = append(pts, p)
	}
	return pts
}

// Position noise while standing still must not count as moving, even for the
// unknown sport's low threshold.
func TestStreamMovingTimeIgnoresStandstillJitter(t *testing.T) {
	t.Run("move then stand", func(t *testing.T) {
		got := StreamMovingTime(jitterTrack(600, 600), "unknown", "", 1200)
		if got < 590 || got > 610 {
			t.Fatalf("moving time = %d, want about 600", got)
		}
	})
	t.Run("standing only", func(t *testing.T) {
		got := StreamMovingTime(jitterTrack(0, 900), "unknown", "", 900)
		if got > 30 {
			t.Fatalf("moving time = %d, want about 0", got)
		}
	})
}

// Slow but steady movement above the threshold still counts, sampled every
// second or every ten seconds.
func TestStreamMovingTimeCountsSlowMovement(t *testing.T) {
	const mPerDeg = 111_320.0
	for _, step := range []int{1, 10} {
		var pts []model.StreamPoint
		for i := 0; i <= 600; i += step {
			lat := float64(i) * 0.3 / mPerDeg // 0.3 m/s
			pts = append(pts, model.StreamPoint{Time: time.Unix(int64(i), 0), Lat: new(lat), Lng: new(-30.0)})
		}
		if got := StreamMovingTime(pts, "unknown", "", 600); got < 560 {
			t.Errorf("step %d s: moving time = %d, want about 600", step, got)
		}
		if got := StreamMovingTime(pts, "cycling", "", 600); got != 0 {
			t.Errorf("step %d s: cycling moving time = %d, want 0 (below threshold)", step, got)
		}
	}
}

// A standstill must not count as moving when the sport is unknown.
func TestCalcMovingTimeForTupleUnknownSportExcludesStandstill(t *testing.T) {
	moving := 3.0
	still := 0.0
	streams := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &moving},
		{Time: time.Unix(10, 0), SpeedMS: &moving},
		{Time: time.Unix(20, 0), SpeedMS: &still},
		{Time: time.Unix(30, 0), SpeedMS: &still},
	}
	if got := CalcMovingTimeForTuple(streams, "unknown", ""); got != 10 {
		t.Fatalf("unknown moving time = %d, want 10", got)
	}
}

// deviceTimerTrack returns synthetic speed samples every 10 s: movingSecs at
// 3 m/s, then slowSecs at 0.3 m/s (above the unknown and generic threshold,
// below the running and cycling threshold).
func deviceTimerTrack(movingSecs, slowSecs int) []model.StreamPoint {
	var pts []model.StreamPoint
	for off := 0; off <= movingSecs+slowSecs; off += 10 {
		v := 3.0
		if off > movingSecs {
			v = 0.3
		}
		pts = append(pts, model.StreamPoint{Time: time.Unix(int64(off), 0), SpeedMS: &v})
	}
	return pts
}

// The device timer is authoritative: stream moving time for the tuple only
// refines it downwards, a stream without a usable result keeps the timer, and
// the result never exceeds elapsed time.
func TestDeviceBoundedMovingTime(t *testing.T) {
	track := deviceTimerTrack(600, 600)
	hrOnly := []model.StreamPoint{{Time: time.Unix(0, 0)}, {Time: time.Unix(10, 0)}}
	still := 0.0
	standing := []model.StreamPoint{
		{Time: time.Unix(0, 0), SpeedMS: &still},
		{Time: time.Unix(10, 0), SpeedMS: &still},
	}

	tests := []struct {
		name           string
		streams        []model.StreamPoint
		sport          string
		timer, elapsed int
		want           int
	}{
		{"stream refines the timer for the tuple", track, "running", 1200, 1200, 600},
		{"placeholder sport counts the slow stretch", track, "unknown", 1200, 1200, 1200},
		{"timer bounds the stream moving time", track, "unknown", 900, 1200, 900},
		{"no speed or positions keeps the timer", hrOnly, "running", 1000, 1200, 1000},
		{"no stream movement keeps the timer", standing, "running", 1000, 1200, 1000},
		{"timer above elapsed is capped", hrOnly, "running", 3600, 1800, 1800},
		{"unknown elapsed leaves the timer", hrOnly, "running", 3600, 0, 3600},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeviceBoundedMovingTime(tc.streams, tc.sport, "", tc.timer, tc.elapsed); got != tc.want {
				t.Fatalf("DeviceBoundedMovingTime = %d, want %d", got, tc.want)
			}
		})
	}
}

// RecomputeMovingTimeForSport applies each format's moving-time rule with the
// sport tuple the activity is stored with.
func TestRecomputeMovingTimeForSport(t *testing.T) {
	for _, format := range []string{"fit", "tcx"} {
		t.Run(format, func(t *testing.T) {
			data := &model.ActivityData{
				FileFormat: format, ElapsedTimeS: 1200, MovingTimeS: 1200,
				DeviceMovingTimeS: 1200, Streams: deviceTimerTrack(600, 600),
			}
			RecomputeMovingTimeForSport(data, "running", "")
			if data.MovingTimeS != 600 {
				t.Fatalf("running MovingTimeS = %d, want 600", data.MovingTimeS)
			}
			RecomputeMovingTimeForSport(data, "unknown", "")
			if data.MovingTimeS != 1200 {
				t.Fatalf("unknown MovingTimeS = %d, want 1200", data.MovingTimeS)
			}
		})
	}

	t.Run("device format without a timer keeps the parsed value", func(t *testing.T) {
		data := &model.ActivityData{
			FileFormat: "fit", ElapsedTimeS: 1200, MovingTimeS: 700,
			Streams: deviceTimerTrack(600, 600),
		}
		RecomputeMovingTimeForSport(data, "running", "")
		if data.MovingTimeS != 700 {
			t.Fatalf("MovingTimeS = %d, want 700", data.MovingTimeS)
		}
	})

	t.Run("gpx", func(t *testing.T) {
		data := &model.ActivityData{
			FileFormat: "gpx", ElapsedTimeS: 1200, MovingTimeS: 1200,
			Streams: jitterTrack(600, 600),
		}
		RecomputeMovingTimeForSport(data, "running", "")
		if data.MovingTimeS < 590 || data.MovingTimeS > 610 {
			t.Fatalf("MovingTimeS = %d, want about 600", data.MovingTimeS)
		}
	})
}
