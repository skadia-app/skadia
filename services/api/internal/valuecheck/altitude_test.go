package valuecheck

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// genClimb walks north at speedMS, one sample per second, for n samples,
// with altitude alt0 + grade × distance (barometric-smooth).
func genClimb(sec0 float64, n int, north0, speedMS, alt0, grade float64) []genPos {
	ps := genLine(sec0, 1, n, 0, north0, speedMS)
	for i := range ps {
		ps[i].altitudeM = alt0 + grade*(ps[i].north-north0)
		ps[i].hasAltitude = true
	}
	return ps
}

// genUpDown climbs riseM at 10 % grade and descends dropM at 10 % grade,
// walking at 1.2 m/s, starting at alt0.
func genUpDown(alt0, riseM, dropM float64) []genPos {
	const speed, grade = 1.2, 0.10
	up := int(riseM / grade / speed)
	down := int(dropM / grade / speed)
	ps := genClimb(0, up, 0, speed, alt0, grade)
	last := lastPos(ps)
	ps = append(ps, genClimb(last.sec+1, down, last.north+speed, speed, last.altitudeM-grade*speed, -grade)...)
	return ps
}

func TestMaxRiseDrop(t *testing.T) {
	tests := []struct {
		name       string
		alts       []float64
		rise, drop float64
	}{
		{"empty", nil, 0, 0},
		{"single", []float64{5}, 0, 0},
		{"monotonic up", []float64{1, 2, 3, 10}, 9, 0},
		{"monotonic down", []float64{10, 3, 2, 1}, 0, 9},
		{"up then down", []float64{100, 500, 50}, 400, 450},
		{"down then up", []float64{100, 20, 300, 250}, 280, 80},
		{"later lower low", []float64{50, 60, 10, 40}, 30, 50},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rise, drop := MaxRiseDrop(tc.alts)
			if rise != tc.rise || drop != tc.drop {
				t.Fatalf("MaxRiseDrop = (%v, %v), want (%v, %v)", rise, drop, tc.rise, tc.drop)
			}
		})
	}
}

func TestDeriveElevation(t *testing.T) {
	t.Run("barometric climb and descent", func(t *testing.T) {
		er := DeriveElevation(genInput(genUpDown(700, 800, 600)), false)
		if !er.Available {
			t.Fatal("not available")
		}
		if math.Abs(er.GainM-800) > 20 || math.Abs(er.LossM-600) > 20 {
			t.Fatalf("gain/loss = %.1f/%.1f, want ≈ 800/600", er.GainM, er.LossM)
		}
		if math.Abs(er.MaxRiseM-800) > 10 || math.Abs(er.MaxDropM-600) > 10 {
			t.Fatalf("max rise/drop = %.1f/%.1f, want ≈ 800/600", er.MaxRiseM, er.MaxDropM)
		}
		if er.Quality.Source != "barometric" || er.Quality.Tier != TierGood || len(er.Quality.Reasons) != 0 {
			t.Fatalf("quality = %+v, want barometric good", er.Quality)
		}
	})

	t.Run("no altitude", func(t *testing.T) {
		er := DeriveElevation(genInput(genLine(0, 1, 600, 0, 0, 1.2)), false)
		if er.Available {
			t.Fatalf("available without altitude: %+v", er)
		}
	})

	t.Run("gps-only altitude is at best fair", func(t *testing.T) {
		ps := genUpDown(700, 300, 300)
		r := rand.New(rand.NewPCG(7, 11))
		for i := range ps {
			ps[i].altitudeM += r.NormFloat64() * 3
		}
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Source != "gps_only" || er.Quality.Tier != TierFair ||
			!slices.Contains(er.Quality.Reasons, ReasonAltitudeGPSOnly) {
			t.Fatalf("quality = %+v, want gps_only fair with %s", er.Quality, ReasonAltitudeGPSOnly)
		}
	})

	t.Run("dem altitude", func(t *testing.T) {
		er := DeriveElevation(genInput(genUpDown(700, 300, 300)), true)
		if er.Quality.Source != AltitudeSourceDEM || er.Quality.Tier != TierGood {
			t.Fatalf("quality = %+v, want dem good", er.Quality)
		}
	})

	t.Run("pause splits the gain", func(t *testing.T) {
		// Climb 200 m, pause while the altitude jumps up by 300 m, climb
		// 200 m more: the jump across the pause is no gain.
		a := genClimb(0, 1667, 0, 1.2, 500, 0.10)
		la := lastPos(a)
		b := genClimb(la.sec+600, 1667, la.north+10, 1.2, la.altitudeM+300, 0.10)
		in := genInput(append(a, b...))
		in.Paused = []TimeRange{{Start: genTime(la.sec), End: genTime(la.sec + 600)}}
		er := DeriveElevation(in, false)
		if math.Abs(er.GainM-400) > 20 {
			t.Fatalf("gain = %.1f, want ≈ 400 (no gain across the pause)", er.GainM)
		}
		if math.Abs(er.MaxRiseM-400) > 10 {
			t.Fatalf("max rise = %.1f, want ≈ 400 (per run, summed)", er.MaxRiseM)
		}
	})

	t.Run("lift climb is excluded from the rise bound only", func(t *testing.T) {
		// Ride up 500 m on a lift, ski down 500 m.
		up := genClimb(0, 1000, 0, 5, 1000, 0.10)
		lu := lastPos(up)
		down := genClimb(lu.sec+1, 2000, lu.north+5, 5, lu.altitudeM-0.5, -0.05)
		in := genInput(append(up, down...))
		in.Lifts = []TimeRange{{Start: genTime(0), End: genTime(lu.sec)}}
		er := DeriveElevation(in, false)
		if er.MaxRiseM > 10 {
			t.Fatalf("max rise = %.1f, want ≈ 0 with the lift excluded", er.MaxRiseM)
		}
		if math.Abs(er.MaxDropM-500) > 10 {
			t.Fatalf("max drop = %.1f, want ≈ 500", er.MaxDropM)
		}
		if math.Abs(er.GainM-500) > 20 {
			t.Fatalf("recording gain = %.1f, want ≈ 500 (lift counted)", er.GainM)
		}
	})
}

func TestAltitudeQualitySteps(t *testing.T) {
	tests := []struct {
		name      string
		jumpM     float64
		lateralM  float64 // horizontal displacement during the jump
		wantSteps int
	}{
		{"jump above threshold without movement", 40, 0, 1},
		// 1 s of the 10 % climb adds 0.12 m to the jump, 2 s add 0.24 m.
		{"jump just above threshold", altitudeStepMinM + 0.2, 0, 1},
		{"jump just below threshold", altitudeStepMinM - 0.3, 0, 0},
		{"jump matched by movement", 40, 60, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := genClimb(0, 3000, 0, 1.2, 500, 0.10)
			for i := 1500; i < len(ps); i++ {
				ps[i].altitudeM += tc.jumpM
				ps[i].east += tc.lateralM
			}
			er := DeriveElevation(genInput(ps), false)
			if er.Quality.Steps != tc.wantSteps {
				t.Fatalf("steps = %d, want %d", er.Quality.Steps, tc.wantSteps)
			}
			has := slices.Contains(er.Quality.Reasons, ReasonAltitudeSteps)
			if has != (tc.wantSteps > 0) {
				t.Fatalf("reasons = %v, steps %d", er.Quality.Reasons, tc.wantSteps)
			}
			if tc.wantSteps > 0 && er.Quality.Tier != TierFair {
				t.Fatalf("tier = %s, want fair; %+v", er.Quality.Tier, er.Quality)
			}
		})
	}
}

func TestAltitudeQualityStartDrift(t *testing.T) {
	// 5 min standing while the altitude creeps by driftM, then a 50 min
	// walk over rolling terrain (±3 m, no net trend).
	build := func(driftM float64) []genPos {
		var ps []genPos
		for i := range 300 {
			ps = append(ps, genPos{sec: float64(i), north: 0, altitudeM: 500 + driftM*float64(i)/299, hasAltitude: true})
		}
		walk := genLine(300, 1, 3000, 0, 1.2, 1.2)
		for i := range walk {
			walk[i].altitudeM = 500 + driftM + 3*math.Sin((walk[i].north-1.2)/15)
			walk[i].hasAltitude = true
		}
		return append(ps, walk...)
	}
	tests := []struct {
		name      string
		driftM    float64
		wantDrift bool
	}{
		{"strong start drift", 40, true},
		{"below the minimum", startDriftMinM - 1, false},
		{"no drift", 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			er := DeriveElevation(genInput(build(tc.driftM)), false)
			has := slices.Contains(er.Quality.Reasons, ReasonAltitudeStartDrift)
			if has != tc.wantDrift {
				t.Fatalf("drift reason = %v (start drift %.1f m), want %v; quality %+v",
					has, er.Quality.StartDriftM, tc.wantDrift, er.Quality)
			}
			wantTier := TierGood
			if tc.wantDrift {
				wantTier = TierFair
			}
			if er.Quality.Tier != wantTier {
				t.Fatalf("tier = %s, want %s; quality %+v", er.Quality.Tier, wantTier, er.Quality)
			}
		})
	}

	t.Run("steady climb from the start is no drift", func(t *testing.T) {
		er := DeriveElevation(genInput(genClimb(0, 3600, 0, 1.2, 500, 0.10)), false)
		if slices.Contains(er.Quality.Reasons, ReasonAltitudeStartDrift) {
			t.Fatalf("drift on a steady climb: %+v", er.Quality)
		}
	})
}

// quantise rounds an altitude to the 0.2 m storage resolution of a
// barometric recorder.
func quantise(a float64) float64 { return math.Round(a*5) / 5 }

// genRolling walks north at 1.2 m/s for n seconds over a 2 km rolling wave
// of ±waveM with short bumps of ±bumpM every 30 m on top, quantised to
// 0.2 m. The bumps are shorter than the recording smoothing, so the
// recording candidate ignores them while a device counting the stored
// altitude with a 1 m deadband counts them.
func genRolling(n int, waveM, bumpM float64) []genPos {
	ps := genLine(0, 1, n, 0, 0, 1.2)
	for i := range ps {
		d := ps[i].north
		ps[i].altitudeM = quantise(500 + waveM*math.Sin(2*math.Pi*d/2000) + bumpM*math.Sin(2*math.Pi*d/30))
		ps[i].hasAltitude = true
	}
	return ps
}

// deadbandGainLoss is the test's own reference count: gain and loss of the
// values with a deadband of h metres.
func deadbandGainLoss(alts []float64, h float64) (gain, loss float64) {
	ref := alts[0]
	for _, a := range alts[1:] {
		switch d := a - ref; {
		case d > h:
			gain, ref = gain+d, a
		case d < -h:
			loss, ref = loss-d, a
		}
	}
	return gain, loss
}

func altitudesOf(ps []genPos) []float64 {
	out := make([]float64, len(ps))
	for i, p := range ps {
		out[i] = p.altitudeM
	}
	return out
}

func TestDeriveElevationLooseEdge(t *testing.T) {
	t.Run("short bumps count in the loose edge only", func(t *testing.T) {
		ps := genRolling(7200, 60, 2)
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Tier != TierGood {
			t.Fatalf("quality = %+v, want good", er.Quality)
		}
		wantG, wantL := deadbandGainLoss(altitudesOf(ps), looseDeadbandM)
		if relErr(er.LooseGainM, wantG) > 0.01 || relErr(er.LooseLossM, wantL) > 0.01 {
			t.Fatalf("loose gain/loss = %.1f/%.1f, want %.1f/%.1f", er.LooseGainM, er.LooseLossM, wantG, wantL)
		}
		if er.LooseGainM < 1.5*er.GainM {
			t.Fatalf("loose gain %.1f not well above the recording gain %.1f", er.LooseGainM, er.GainM)
		}
	})

	t.Run("one mean value per timestamp", func(t *testing.T) {
		// Every sample stored twice under its timestamp, 0.4 m apart: the
		// loose count uses the mean and equals the count of the mean series.
		base := genRolling(3600, 60, 2)
		var ps, mean []genPos
		for _, p := range base {
			a, b := p, p
			b.altitudeM += 0.4
			b.east += 0.1
			ps = append(ps, a, b)
			m := p
			m.altitudeM += 0.2
			mean = append(mean, m)
		}
		er := DeriveElevation(genInput(ps), false)
		wantG, wantL := deadbandGainLoss(altitudesOf(mean), looseDeadbandM)
		if relErr(er.LooseGainM, wantG) > 0.01 || relErr(er.LooseLossM, wantL) > 0.01 {
			t.Fatalf("loose gain/loss = %.1f/%.1f, want %.1f/%.1f", er.LooseGainM, er.LooseLossM, wantG, wantL)
		}
	})

	t.Run("summed per run", func(t *testing.T) {
		// A 300 m altitude jump across a timer pause is no loose gain.
		a := genClimb(0, 1667, 0, 1.2, 500, 0.10)
		la := lastPos(a)
		b := genClimb(la.sec+600, 1667, la.north+10, 1.2, la.altitudeM+300, 0.10)
		in := genInput(append(a, b...))
		in.Paused = []TimeRange{{Start: genTime(la.sec), End: genTime(la.sec + 600)}}
		er := DeriveElevation(in, false)
		if math.Abs(er.LooseGainM-400) > 10 {
			t.Fatalf("loose gain = %.1f, want ≈ 400 (no gain across the pause)", er.LooseGainM)
		}
	})
}

func TestAltitudeQualityAmbiguous(t *testing.T) {
	t.Run("interleaved series is poor", func(t *testing.T) {
		// Two altitude series 3 m apart under every timestamp.
		var ps []genPos
		for i, p := range genRolling(3600, 100, 0) {
			a, b := p, p
			b.altitudeM += 3
			b.east += 0.1
			if i%2 == 1 {
				a, b = b, a // consecutive timestamps continue the same series
			}
			ps = append(ps, a, b)
		}
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Tier != TierPoor || !slices.Contains(er.Quality.Reasons, ReasonAltitudeAmbiguous) {
			t.Fatalf("quality = %+v, want poor with %s", er.Quality, ReasonAltitudeAmbiguous)
		}
	})

	t.Run("isolated conflicts stay good", func(t *testing.T) {
		// 3 samples out of 10 000 carry a second altitude 3 m away.
		base := genRolling(10000, 100, 0)
		var ps []genPos
		for i, p := range base {
			ps = append(ps, p)
			if i == 1000 || i == 5000 || i == 9000 {
				q := p
				q.altitudeM += 3
				q.east += 0.1
				ps = append(ps, q)
			}
		}
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Tier != TierGood || slices.Contains(er.Quality.Reasons, ReasonAltitudeAmbiguous) {
			t.Fatalf("quality = %+v, want good", er.Quality)
		}
	})

	t.Run("fast sub-second descent at distinct positions stays good", func(t *testing.T) {
		// 5 records per whole second while descending at 10 m/s on a 25 %
		// grade: the altitudes under one timestamp span 2 m, but every
		// record lies 2 m further along the track.
		var ps []genPos
		for i := range 5 * 600 {
			north := 10 * float64(i) / 5
			ps = append(ps, genPos{sec: float64(i / 5), north: north, altitudeM: quantise(2000 - 0.25*north), hasAltitude: true})
		}
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Tier != TierGood || slices.Contains(er.Quality.Reasons, ReasonAltitudeAmbiguous) {
			t.Fatalf("quality = %+v, want good", er.Quality)
		}
	})

	t.Run("interleaved series without positions is poor", func(t *testing.T) {
		var ps []genPos
		for i, p := range genRolling(3600, 100, 0) {
			a, b := p, p
			a.noGPS, b.noGPS = true, true
			b.altitudeM += 3
			if i%2 == 1 {
				a, b = b, a
			}
			ps = append(ps, a, b)
		}
		er := DeriveElevation(genInput(ps), false)
		if !slices.Contains(er.Quality.Reasons, ReasonAltitudeAmbiguous) {
			t.Fatalf("quality = %+v, want %s", er.Quality, ReasonAltitudeAmbiguous)
		}
	})

	t.Run("shared timestamps within the conflict distance stay good", func(t *testing.T) {
		var ps []genPos
		for _, p := range genRolling(3600, 100, 0) {
			a, b := p, p
			b.altitudeM += 0.8 * altitudeConflictMinM
			b.east += 0.1
			ps = append(ps, a, b)
		}
		er := DeriveElevation(genInput(ps), false)
		if er.Quality.Tier != TierGood {
			t.Fatalf("quality = %+v, want good", er.Quality)
		}
	})
}

func TestDeriveElevationSpan(t *testing.T) {
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), false)
	lo, hi := ps[0].altitudeM, ps[0].altitudeM
	for _, p := range ps {
		lo, hi = min(lo, p.altitudeM), max(hi, p.altitudeM)
	}
	if er.SpanM <= 0.8*(hi-lo) || er.SpanM > hi-lo {
		t.Fatalf("span %.1f, want close to the range %.1f", er.SpanM, hi-lo)
	}
	// One spike far above the terrain does not move the robust span.
	spiked := slices.Clone(ps)
	spiked[len(spiked)/2].altitudeM += 500
	if got := DeriveElevation(genInput(spiked), false).SpanM; math.Abs(got-er.SpanM) > 1 {
		t.Fatalf("span with a spike %.1f, want %.1f", got, er.SpanM)
	}
}
