package valuecheck

import (
	"slices"
	"testing"
)

// relocationTrack is a recording whose device distance is right while the
// GPS derivation undercounts it, and a copy of it that counts the move
// across a timer pause:
//
//   - 30 min walking north at 1.2 m/s;
//   - 30 min of slow movement the stop gate classifies as standing (the
//     receiver wanders around one place, the device counter advances at
//     0.8 m/s);
//   - a 60 min timer pause, after which the recording resumes 15 km away;
//   - 20 min walking at 1.2 m/s.
//
// It returns the samples, the timer pause and the device total.
func relocationTrack() ([]genPos, TimeRange, float64) {
	walk1 := genLine(0, 1, 1800, 0, 0, 1.2)
	w := lastPos(walk1)
	slow := genStationary(w.sec+1, 1, 1800, w.east, w.north, 11)
	s := lastPos(slow)
	pause := TimeRange{Start: genTime(s.sec), End: genTime(s.sec + 3600)}
	walk2 := genLine(s.sec+3601, 1, 1200, 15000, w.north, 1.2)
	ps := append(append(walk1, slow...), walk2...)
	d := 0.0
	for k := range ps {
		if k > 0 {
			dt := ps[k].sec - ps[k-1].sec
			switch {
			case k >= len(walk1) && k < len(walk1)+len(slow):
				d += 0.8 * dt
			case k == len(walk1)+len(slow): // first sample after the pause
			default:
				d += 1.2 * dt
			}
		}
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	return ps, pause, d
}

func TestCheckDistancePauseRelocation(t *testing.T) {
	ps, pause, device := relocationTrack()
	jump := 15000.0

	for _, tc := range []struct {
		name   string
		sensor bool
	}{
		{"gps distance", false},
		{"distance from a sensor", true},
	} {
		t.Run("device total with "+tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.Paused = []TimeRange{pause}
				ci.File.DistanceM = new(device)
				ci.Flags.DistanceFromSensor = tc.sensor
			})
			if res.Distance.Verdict != VerdictPlausible || len(res.Distance.Rules) > 0 {
				t.Fatalf("file %.0f: %s rules %+v, want plausible without rules", device, res.Distance.Verdict, res.Distance.Rules)
			}
			if res.GPS.TotalM >= device || res.GPS.LowerBoundM >= device {
				t.Fatalf("gps %.0f lower bound %.0f, want both below the device total %.0f (nothing across the pause)", res.GPS.TotalM, res.GPS.LowerBoundM, device)
			}
			if res.GPS.BridgedM != 0 || res.GPS.LooseM >= jump {
				t.Fatalf("bridged %.0f loose %.0f, want nothing across the pause", res.GPS.BridgedM, res.GPS.LooseM)
			}
			if !slices.Contains(res.GPS.Reasons, ReasonGPSMissesMovement) {
				t.Fatalf("gps = %+v, want %s", res.GPS.Quality, ReasonGPSMissesMovement)
			}
		})
	}

	t.Run("without the pause the jump is bridged, never a bound", func(t *testing.T) {
		// A copy without timer pauses: the move is a fix gap, counted as a
		// straight line and reported as bridged. The lower bound never
		// joins pieces, so the device total stays above it.
		res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(device) })
		if res.GPS.BridgedM < 0.9*jump {
			t.Fatalf("bridged %.0f, want the jump of about %.0f", res.GPS.BridgedM, jump)
		}
		if res.GPS.LowerBoundM >= device {
			t.Fatalf("lower bound %.0f, want below the device total %.0f", res.GPS.LowerBoundM, device)
		}
		if hasRule(res.Distance, RuleDistLowerBound) || res.Distance.Verdict != VerdictPlausible {
			t.Fatalf("%s rules %+v, want plausible", res.Distance.Verdict, res.Distance.Rules)
		}
	})

	t.Run("copy with the jump against the recording", func(t *testing.T) {
		// The copy's file counts the jump. The recording is its sibling:
		// its GPS misses movement, so its summary is poor and offers the
		// copy nothing to apply.
		in := genInput(ps)
		in.Paused = []TimeRange{pause}
		sib := SummariseSibling("rec", in, "dev-a", false, FileValues{DistanceM: new(device)})
		if sib.GPSQuality != TierPoor {
			t.Fatalf("sibling gps quality %s, want poor like the recording's own check", sib.GPSQuality)
		}
		copyGPS := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(copyGPS)
			ci.Siblings = []Sibling{sib}
		})
		if res.Distance.Verdict == VerdictImpossible || res.Distance.Verdict == VerdictImpossibleUnverified {
			t.Fatalf("%s rules %+v, want no hard rule", res.Distance.Verdict, res.Distance.Rules)
		}
		if src, id, ok := SuggestedSource(res.Distance); ok && src == SourceGroup {
			t.Fatalf("suggested group %q, want no poor sibling suggested", id)
		}
	})
}

// pushingTrack is slow pushing with many short stops: 30 cycles of 2 min
// pushing at 0.8 m/s and 2 min of creeping that the stop gate classifies
// as standing while the device counter advances at 0.4 m/s. It returns
// the samples and the device total.
func pushingTrack() ([]genPos, float64) {
	var ps []genPos
	sec, north := 0.0, 0.0
	for k := range 30 {
		push := genLine(sec, 1, 120, 0, north, 0.8)
		p := lastPos(push)
		creep := genStationary(p.sec+1, 1, 120, p.east, p.north, uint64(k+21))
		ps = append(append(ps, push...), creep...)
		sec, north = lastPos(creep).sec+1, p.north+0.8
	}
	d := 0.0
	for k := range ps {
		if k > 0 {
			rate := 0.8
			if (k/120)%2 == 1 {
				rate = 0.4
			}
			d += rate * (ps[k].sec - ps[k-1].sec)
		}
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	return ps, d
}

// resampled copies a track the way an export with its own sample times
// does: every sample half a second later and without the device counter.
// Its timestamps all differ, so it counts as an independent recording.
func resampled(ps []genPos) []genPos {
	out := slices.Clone(ps)
	for k := range out {
		out[k].sec += 0.5
		out[k].hasDeviceDst = false
	}
	return out
}

func TestCheckDistanceSlowPushing(t *testing.T) {
	ps, device := pushingTrack()
	own := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(device) })
	if !slices.Contains(own.GPS.Reasons, ReasonGPSMissesMovement) || own.GPS.TotalM > 0.8*device {
		t.Fatalf("fixture: gps %.0f %+v, want it missing the creeping below the device total %.0f", own.GPS.TotalM, own.GPS.Quality, device)
	}

	t.Run("device total alone", func(t *testing.T) {
		if own.Distance.Verdict != VerdictPlausible || len(own.Distance.Rules) > 0 {
			t.Fatalf("%s rules %+v, want plausible without rules", own.Distance.Verdict, own.Distance.Rules)
		}
	})

	t.Run("an independent copy measures the same gated GPS", func(t *testing.T) {
		// The copy's GPS distance misses the creeping just like the own
		// one; its loose distance does not. The file lies inside the copy's
		// band, so the copy is no evidence against it.
		cp := resampled(ps)
		sib := SummariseSibling("copy", genInput(cp), "", false, FileValues{})
		if sib.GPSQuality != TierGood || !IndependentSibling(Fingerprint(genInput(ps), "dev-a"), sib.Recording) {
			t.Fatalf("fixture: copy quality %s, want good and independent", sib.GPSQuality)
		}
		if device-sib.GPSDistanceM < 0.2*device {
			t.Fatalf("fixture: copy gps %.0f, want well below the device total %.0f", sib.GPSDistanceM, device)
		}
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(device)
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{sib}
		})
		if res.Distance.Verdict != VerdictPlausible || hasRule(res.Distance, RuleDistGroupEvidence) {
			t.Fatalf("%s rules %+v, want plausible without group evidence", res.Distance.Verdict, res.Distance.Rules)
		}
	})
}

func TestCheckDistanceCopyWithPauseJump(t *testing.T) {
	// The partner is an independent copy of the recording without its
	// timer pause: its distance holds the straight line of the move. It is
	// not measured (measuredSibling), so it is never evidence against the
	// device total.
	ps, pause, device := relocationTrack()
	sib := SummariseSibling("copy", genInput(resampled(ps)), "", false, FileValues{})
	if measuredSibling(sib) || sib.GPSDistanceM < 15000 {
		t.Fatalf("fixture: copy gps %.0f bridged %.0f, want the jump bridged", sib.GPSDistanceM, sib.GPSBridgedM)
	}
	res := checkOf(ps, func(ci *CheckInput) {
		ci.Paused = []TimeRange{pause}
		ci.File.DistanceM = new(device)
		ci.DeviceID = "dev-a"
		ci.Siblings = []Sibling{sib}
	})
	if res.Distance.Verdict != VerdictPlausible || len(res.Distance.Rules) > 0 {
		t.Fatalf("%s rules %+v, want plausible without rules", res.Distance.Verdict, res.Distance.Rules)
	}
	if src, _, ok := SuggestedSource(res.Distance); ok && src == SourceGroup {
		t.Fatal("the copy is suggested, want it never offered")
	}
}
