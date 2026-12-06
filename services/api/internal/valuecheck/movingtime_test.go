package valuecheck

import (
	"math"
	"testing"
)

func movingOf(in Input, opt MovingTimeOptions) MovingTimeResult {
	return RecordingMovingTime(in, CleanGPSDistance(in), opt)
}

func TestRecordingMovingTimeDisplacement(t *testing.T) {
	walk := func(sec0 float64, n int, north0 float64) []genPos { return genLine(sec0, 1, n, 0, north0, 1.2) }

	t.Run("walk, stop, walk", func(t *testing.T) {
		a := walk(0, 600, 0)
		la := lastPos(a)
		stop := genStationary(la.sec+1, 1, 600, 0, la.north, 3)
		b := walk(la.sec+601, 600, la.north)
		mt := movingOf(genInput(append(append(a, stop...), b...)), MovingTimeOptions{})
		if !mt.Available || mt.Method != MovingMethodDisplacement {
			t.Fatalf("result = %+v, want displacement", mt)
		}
		// 1199 s of walking; window edges at the stop cost up to ~15 s each.
		if math.Abs(mt.Seconds-1199) > 40 {
			t.Fatalf("moving = %.0f s, want ≈ 1199", mt.Seconds)
		}
	})

	t.Run("timer pause never counts", func(t *testing.T) {
		ps := walk(0, 1800, 0) // keeps moving through the pause
		in := genInput(ps)
		in.Paused = []TimeRange{{Start: genTime(600), End: genTime(800)}}
		mt := movingOf(in, MovingTimeOptions{})
		if math.Abs(mt.Seconds-1599) > 2 {
			t.Fatalf("moving = %.0f s, want ≈ 1199 (pause excluded)", mt.Seconds)
		}
	})

	t.Run("gap over 5 min never counts", func(t *testing.T) {
		a := walk(0, 600, 0)
		la := lastPos(a)
		b := walk(la.sec+600, 600, la.north+720)
		mt := movingOf(genInput(append(a, b...)), MovingTimeOptions{})
		if math.Abs(mt.Seconds-1198) > 2 {
			t.Fatalf("moving = %.0f s, want ≈ 1198 (gap excluded)", mt.Seconds)
		}
	})

	t.Run("sparse sampling", func(t *testing.T) {
		mt := movingOf(genInput(genLine(0, 20, 181, 0, 0, 1.2)), MovingTimeOptions{})
		if math.Abs(mt.Seconds-3600) > 2 {
			t.Fatalf("moving = %.0f s, want ≈ 3600", mt.Seconds)
		}
	})

	t.Run("displacement boundary", func(t *testing.T) {
		// 15 m over 30 s is 0.5 m/s.
		for _, tc := range []struct {
			speed  float64
			moving bool
		}{{0.52, true}, {0.48, false}} {
			mt := movingOf(genInput(genLine(0, 1, 1200, 0, 0, tc.speed)), MovingTimeOptions{})
			if got := mt.Seconds > 1000; got != tc.moving {
				t.Fatalf("speed %.2f: moving = %.0f s, want moving=%v", tc.speed, mt.Seconds, tc.moving)
			}
		}
	})

	t.Run("barometric vertical movement counts", func(t *testing.T) {
		// Standing horizontally while climbing 0.2 m/s (6 m per 30 s).
		ps := genStationary(0, 1, 600, 0, 0, 5)
		for i := range ps {
			ps[i].altitudeM = 500 + 0.2*ps[i].sec
			ps[i].hasAltitude = true
		}
		in := genInput(ps)
		if mt := movingOf(in, MovingTimeOptions{Vertical: true}); mt.Seconds < 550 {
			t.Fatalf("vertical: moving = %.0f s, want ≈ 599", mt.Seconds)
		}
		if mt := movingOf(in, MovingTimeOptions{Vertical: false}); mt.Seconds > 30 {
			t.Fatalf("without barometric altitude: moving = %.0f s, want ≈ 0", mt.Seconds)
		}
	})

	t.Run("lift ride counts like any movement", func(t *testing.T) {
		in := genInput(genLine(0, 1, 600, 0, 0, 4))
		in.Lifts = []TimeRange{{Start: genTime(0), End: genTime(599)}}
		if mt := movingOf(in, MovingTimeOptions{}); math.Abs(mt.Seconds-599) > 2 {
			t.Fatalf("moving = %.0f s, want ≈ 599 with the lift counted", mt.Seconds)
		}
	})
}

func TestRecordingMovingTimeDeviceSpeed(t *testing.T) {
	withSpeed := func(noGPS bool) Input {
		ps := genLine(0, 1, 1200, 0, 0, 1.0)
		for i := range ps {
			ps[i].noGPS = noGPS
		}
		in := genInput(ps)
		for i := range in.Points {
			v := 1.0
			if i >= 600 {
				v = deviceSpeedMovingMS - 0.01
			}
			in.Points[i].SpeedMS = &v
		}
		return in
	}

	t.Run("no GPS uses device speed", func(t *testing.T) {
		mt := movingOf(withSpeed(true), MovingTimeOptions{})
		if !mt.Available || mt.Method != MovingMethodDeviceSpeed || math.Abs(mt.Seconds-599) > 1 {
			t.Fatalf("result = %+v, want device speed ≈ 599 s", mt)
		}
	})

	t.Run("indoor prefers device speed over GPS", func(t *testing.T) {
		mt := movingOf(withSpeed(false), MovingTimeOptions{PreferDeviceSpeed: true})
		if mt.Method != MovingMethodDeviceSpeed || math.Abs(mt.Seconds-599) > 1 {
			t.Fatalf("result = %+v, want device speed ≈ 599 s", mt)
		}
	})

	t.Run("timer pause never counts with device speed", func(t *testing.T) {
		in := withSpeed(true)
		in.Paused = []TimeRange{{Start: genTime(100), End: genTime(300)}}
		mt := movingOf(in, MovingTimeOptions{})
		if math.Abs(mt.Seconds-399) > 1 {
			t.Fatalf("moving = %.0f s, want ≈ 399 (pause excluded)", mt.Seconds)
		}
	})

	t.Run("no GPS and no speed is unavailable", func(t *testing.T) {
		ps := genLine(0, 1, 600, 0, 0, 1.0)
		for i := range ps {
			ps[i].noGPS = true
		}
		if mt := movingOf(genInput(ps), MovingTimeOptions{}); mt.Available {
			t.Fatalf("result = %+v, want unavailable", mt)
		}
	})
}
