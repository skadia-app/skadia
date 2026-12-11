package valuecheck

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// withDevice sets a device cumulative distance on every sample: the device
// counts factor × the true step length, and nothing on samples where frozen
// returns true.
func withDevice(ps []genPos, factor float64, frozen func(k int) bool) []genPos {
	d := 0.0
	for k := range ps {
		if k > 0 && !frozen(k) {
			de, dn := ps[k].east-ps[k-1].east, ps[k].north-ps[k-1].north
			d += factor * math.Hypot(de, dn)
		}
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	return ps
}

func deviceTotal(ps []genPos) float64 { return lastPos(ps).deviceDistM }

func checkOf(ps []genPos, f func(*CheckInput)) Result {
	ci := CheckInput{Input: genInput(ps)}
	if f != nil {
		f(&ci)
	}
	return Check(ci)
}

func hasRule(m MetricResult, r RuleCode) bool {
	return slices.ContainsFunc(m.Rules, func(h RuleHit) bool { return h.Rule == r })
}

func candidate(m MetricResult, s Source) *Candidate {
	for i := range m.Candidates {
		if m.Candidates[i].Source == s {
			return &m.Candidates[i]
		}
	}
	return nil
}

func TestCheckHikeAShape(t *testing.T) {
	// Two hours of walking at 1.2 m/s with a gentle wiggle. The device
	// counts 74.5 % of every step and nothing on 6 blocks of 72 samples
	// (6 % of the samples), so its total is about 70 % of the track.
	ps := genLine(0, 1, 7200, 0, 0, 1.2)
	for i := range ps {
		ps[i].east = 20 * math.Sin(ps[i].north/300)
	}
	frozen := func(k int) bool { return k%1200 >= 500 && k%1200 < 572 }
	ps = withDevice(ps, 0.745, frozen)
	file := deviceTotal(ps)
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{DistanceM: new(file), MovingTimeS: new(0.56 * 7199)}
	})

	d := res.Distance
	gps := candidate(d, SourceGPS)
	if gps == nil || gps.Quality.Tier != TierGood {
		t.Fatalf("gps candidate = %+v, want good", gps)
	}
	if r := file / gps.Value; r < 0.66 || r > 0.74 {
		t.Fatalf("file/gps = %.3f, want ≈ 0.70", r)
	}
	if d.Verdict != VerdictImpossible || d.ReasonCode != RuleDistFrozen {
		t.Fatalf("distance verdict = %s/%s, want impossible/%s; rules %+v", d.Verdict, d.ReasonCode, RuleDistFrozen, d.Rules)
	}
	if !hasRule(d, RuleDistLowerBound) {
		t.Fatalf("lower-bound rule did not fire: %+v", d.Rules)
	}
	if fp := d.ReasonParams[ParamFrozenPoints]; math.Abs(fp-432) > 6 {
		t.Fatalf("frozen_points = %v, want ≈ 432", fp)
	}
	if d.ReasonParams[ParamFileValue] != file || d.ReasonParams[ParamCandidateValue] != gps.Value {
		t.Fatalf("reason params = %v", d.ReasonParams)
	}
	if d.Replacement != SourceGPS {
		t.Fatalf("replacement = %q, want gps", d.Replacement)
	}

	// Moving time at 0.56 of the recording: notable, not impossible.
	mt := res.MovingTime
	if mt.Verdict != VerdictNotable || mt.ReasonCode != RuleMovingDiffers {
		t.Fatalf("moving verdict = %s/%s, want notable/%s; rules %+v", mt.Verdict, mt.ReasonCode, RuleMovingDiffers, mt.Rules)
	}
}

func TestCheckHikeBShape(t *testing.T) {
	ps := genUpDown(711, 790, 790)
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{ElevationGainM: new(0.15 * 790), ElevationLossM: new(0.3 * 790)}
	})
	e := res.Elevation
	rec := candidate(e, SourceRecording)
	if rec == nil || rec.Quality.Tier != TierGood || math.Abs(rec.Value-790) > 20 {
		t.Fatalf("recording candidate = %+v, want good ≈ 790", rec)
	}
	// No standing counter and no sibling back the recording: a hint that
	// suggests it (TestCheckSecondSource).
	if e.Verdict != VerdictImpossibleUnverified || e.ReasonCode != RuleElevGain || !hasRule(e, RuleElevLoss) {
		t.Fatalf("elevation = %s/%s rules %+v, want impossible_unverified/%s plus %s", e.Verdict, e.ReasonCode, e.Rules, RuleElevGain, RuleElevLoss)
	}
	if e.Replacement != SourceRecording || !e.Uncorroborated {
		t.Fatalf("replacement %q uncorroborated %t, want the recording, uncorroborated", e.Replacement, e.Uncorroborated)
	}
	if e.ReasonParams[ParamMaxRise] < 780 {
		t.Fatalf("reason params = %v", e.ReasonParams)
	}
}

func TestCheckGPSOnlyAltitudeDowngrade(t *testing.T) {
	ps := genUpDown(711, 790, 790)
	r := rand.New(rand.NewPCG(3, 9))
	for i := range ps {
		ps[i].altitudeM += r.NormFloat64() * 3
	}
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{ElevationGainM: new(0.15 * 790), ElevationLossM: new(0.3 * 790)}
	})
	e := res.Elevation
	if hasRule(e, RuleElevGain) || e.Verdict == VerdictImpossible || e.Verdict == VerdictImpossibleUnverified {
		t.Fatalf("hard rule on GPS-only altitude: %s %+v", e.Verdict, e.Rules)
	}
	if res.Altitude == nil || res.Altitude.Tier != TierFair {
		t.Fatalf("altitude quality = %+v, want fair", res.Altitude)
	}
}

func TestDeviceFrozenCatchUp(t *testing.T) {
	// The device writes its counter only every third sample, catching up
	// with the full distance each time: the counter stands still on two of
	// three steps, but no distance is lost.
	ps := genLine(0, 1, 3600, 0, 0, 1.2)
	for k := range ps {
		ps[k].deviceDistM, ps[k].hasDeviceDst = 1.2*float64(k-k%3), true
	}
	in := genInput(ps)
	fs := DeviceFrozen(in, CleanGPSDistance(in, MotionOptions{}))
	if fs.Points < 2000 {
		t.Fatalf("frozen points = %d, want the stand-still steps counted", fs.Points)
	}
	// Only the trailing run, which the recording ends before the counter
	// moves again, stays uncounted (two steps).
	if fs.DisplacementM > 2*1.2+0.1 {
		t.Fatalf("uncounted displacement = %.1f m, want ≈ 0 (caught up)", fs.DisplacementM)
	}
	res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(deviceTotal(ps)) })
	if hasRule(res.Distance, RuleDistFrozen) || res.Distance.Verdict != VerdictPlausible {
		t.Fatalf("verdict %s rules %+v, want plausible", res.Distance.Verdict, res.Distance.Rules)
	}

	t.Run("noisy catch-up", func(t *testing.T) {
		// The device measures each burst slightly differently from the
		// cleaned GPS track (±1 m, alternating): no distance is lost.
		ps := genLine(0, 1, 3600, 0, 0, 1.2)
		dev := 0.0
		for k := range ps {
			if k > 0 && k%3 == 0 {
				dev += 3 * 1.2
				if (k/3)%2 == 0 {
					dev += 1
				} else {
					dev -= 1
				}
			}
			ps[k].deviceDistM, ps[k].hasDeviceDst = dev, true
		}
		in := genInput(ps)
		fs := DeviceFrozen(in, CleanGPSDistance(in, MotionOptions{}))
		if fs.DisplacementM > 5 {
			t.Fatalf("uncounted displacement = %.1f m, want ≈ 0", fs.DisplacementM)
		}
	})

	t.Run("partial catch-up keeps the shortfall", func(t *testing.T) {
		// Frozen for 300 s at 1.2 m/s (360 m), then the counter jumps by
		// only 60 m: 300 m were never counted.
		ps := genLine(0, 1, 1200, 0, 0, 1.2)
		dev := 0.0
		for k := range ps {
			switch {
			case k == 0:
			case k > 300 && k < 600:
			case k == 600:
				dev += 60 + 1.2
			default:
				dev += 1.2
			}
			ps[k].deviceDistM, ps[k].hasDeviceDst = dev, true
		}
		in := genInput(ps)
		fs := DeviceFrozen(in, CleanGPSDistance(in, MotionOptions{}))
		if math.Abs(fs.DisplacementM-300) > 2 {
			t.Fatalf("uncounted displacement = %.1f m, want ≈ 300", fs.DisplacementM)
		}
	})
}

func TestDeviceFrozenSameTimestamp(t *testing.T) {
	// Four records per second at 2 m/s with the device counter frozen
	// throughout: steps between records that share a timestamp are frozen
	// steps like any other.
	ps := withDevice(genSubSecond(600, 4, 2), 1, func(int) bool { return true })
	in := genInput(ps)
	fs := DeviceFrozen(in, CleanGPSDistance(in, MotionOptions{}))
	if want := len(ps) - 1; fs.Points != want {
		t.Fatalf("frozen points = %d, want %d", fs.Points, want)
	}
	if want := 2 * (599 + 0.75); relErr(fs.DisplacementM, want) > 1e-3 {
		t.Fatalf("frozen displacement = %.1f, want %.1f", fs.DisplacementM, want)
	}
}

func TestCheckFrozenRuleExclusions(t *testing.T) {
	// Walk 50 min, then 200 s at 3 m/s with the device counter frozen
	// (600 m, shorter than a gap so only the exclusion under test can
	// remove it), then walk 50 min.
	build := func() ([]genPos, TimeRange) {
		a := genLine(0, 1, 3000, 0, 0, 1.2)
		la := lastPos(a)
		b := genLine(la.sec+1, 1, 200, 0, la.north+3, 3)
		lb := lastPos(b)
		c := genLine(lb.sec+1, 1, 3000, 0, lb.north+1.2, 1.2)
		ps := append(append(a, b...), c...)
		ps = withDevice(ps, 1, func(k int) bool { return k > 3000 && k <= 3200 })
		return ps, TimeRange{Start: genTime(la.sec), End: genTime(lb.sec)}
	}

	t.Run("frozen while moving fires", func(t *testing.T) {
		ps, _ := build()
		res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(deviceTotal(ps)) })
		if !hasRule(res.Distance, RuleDistFrozen) {
			t.Fatalf("frozen rule did not fire: %+v", res.Distance.Rules)
		}
	})

	t.Run("frozen stream counter with a correct total does not fire", func(t *testing.T) {
		// The per-point counter froze, but the session total still holds
		// the full distance: the total is not impossible.
		ps, _ := build()
		gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
		res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(gps) })
		if hasRule(res.Distance, RuleDistFrozen) || res.Distance.Verdict != VerdictPlausible {
			t.Fatalf("verdict %s rules %+v, want plausible", res.Distance.Verdict, res.Distance.Rules)
		}
	})

	t.Run("lift segment is ignored", func(t *testing.T) {
		ps, lift := build()
		for _, inc := range []LiftInclusion{LiftsExcluded, LiftsUnknown} {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(deviceTotal(ps))
				ci.Lifts = []TimeRange{lift}
				ci.LiftInclusion = inc
			})
			d := res.Distance
			if hasRule(d, RuleDistFrozen) || d.Verdict != VerdictPlausible {
				t.Fatalf("inclusion %s: verdict %s rules %+v, want plausible", inc, d.Verdict, d.Rules)
			}
		}
	})

	t.Run("timer pause is ignored", func(t *testing.T) {
		ps, span := build()
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(deviceTotal(ps))
			ci.Paused = []TimeRange{span}
		})
		if hasRule(res.Distance, RuleDistFrozen) {
			t.Fatalf("frozen rule fired inside a pause: %+v", res.Distance.Rules)
		}
		if res.Distance.Verdict != VerdictPlausible {
			t.Fatalf("verdict %s rules %+v, want plausible", res.Distance.Verdict, res.Distance.Rules)
		}
	})
}

func TestCheckLiftLikeForLike(t *testing.T) {
	// Walk, ride a lift 3000 m, walk. The file is the distance without the
	// lift (a device that does not count lifts).
	a := genLine(0, 1, 3000, 0, 0, 1.2)
	la := lastPos(a)
	b := genLine(la.sec+1, 1, 1000, 0, la.north+3, 3)
	lb := lastPos(b)
	c := genLine(lb.sec+1, 1, 3000, 0, lb.north+1.2, 1.2)
	ps := append(append(a, b...), c...)
	lift := TimeRange{Start: genTime(la.sec), End: genTime(lb.sec)}
	walked := 2*2999*1.2 + 1.2

	tests := []struct {
		name     string
		inc      LiftInclusion
		file     float64
		verdict  Verdict
		lbFires  bool
		lbChecks bool
	}{
		{"file without lift, inclusion known", LiftsExcluded, walked, VerdictPlausible, false, true},
		{"file without lift, inclusion unknown", LiftsUnknown, walked, VerdictPlausible, false, false},
		{"file with lift, inclusion known", LiftsIncluded, walked + 3000, VerdictPlausible, false, true},
		{"file without lift claimed to include it", LiftsIncluded, walked, VerdictImpossible, true, true},
		{"file with lift, inclusion unknown", LiftsUnknown, walked + 3000, VerdictPlausible, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(tc.file)
				ci.Lifts = []TimeRange{lift}
				ci.LiftInclusion = tc.inc
			})
			d := res.Distance
			if d.Verdict != tc.verdict || hasRule(d, RuleDistLowerBound) != tc.lbFires {
				t.Fatalf("verdict %s rules %+v, want %s (lower bound fires %v)", d.Verdict, d.Rules, tc.verdict, tc.lbFires)
			}
			if res.GPS == nil || math.Abs(res.GPS.LiftDistanceM-3000) > 10 {
				t.Fatalf("lift distance = %+v, want ≈ 3000", res.GPS)
			}
			if res.GPS.LowerBoundChecked != tc.lbChecks {
				t.Fatalf("lower bound checked = %v, want %v", res.GPS.LowerBoundChecked, tc.lbChecks)
			}
		})
	}
}

func TestCheckSiblingEvidence(t *testing.T) {
	// Own GPS is only fair (a 12 min gap); the file over-reports by 12 %.
	a := genLine(0, 1, 3600, 0, 0, 1.2)
	la := lastPos(a)
	b := genLine(la.sec+720, 1, 3600, 0, la.north+864, 1.2)
	ps := append(a, b...)
	gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
	ownTS := make([]time.Time, len(ps))
	for i, p := range ps {
		ownTS[i] = genTime(p.sec)
	}
	span := TimeRange{Start: ownTS[0], End: ownTS[len(ownTS)-1]}

	tests := []struct {
		name    string
		sib     Sibling
		verdict Verdict
	}{
		{"independent good sibling", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictNotable},
		{"re-export is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
			Recording: RecordingFingerprint{DeviceID: "dev-a", Timestamps: ownTS}}, VerdictPlausible},
		{"fair sibling is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierFair, GPSCoverage: 1, Span: span,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictPlausible},
		// A sibling that recorded only part of the activity measured a
		// different distance; it is no evidence about this total.
		{"sibling covering half the activity is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1,
			Span:      TimeRange{Start: span.Start, End: span.Start.Add(span.End.Sub(span.Start) / 2)},
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictPlausible},
		{"sibling covering 92 % of the activity is evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1,
			Span:      TimeRange{Start: span.Start.Add(span.End.Sub(span.Start) * 8 / 100), End: span.End},
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictNotable},
		{"sibling without a span is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood, GPSCoverage: 1,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictPlausible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(1.12 * gps)
				ci.DeviceID = "dev-a"
				ci.Siblings = []Sibling{tc.sib}
			})
			d := res.Distance
			if own := candidate(d, SourceGPS); own == nil || own.Quality.Tier != TierFair {
				t.Fatalf("own gps candidate = %+v, want fair", own)
			}
			if d.Verdict != tc.verdict {
				t.Fatalf("verdict %s rules %+v, want %s", d.Verdict, d.Rules, tc.verdict)
			}
			if tc.verdict == VerdictNotable && d.ReasonCode != RuleDistGroupEvidence {
				t.Fatalf("reason = %s, want %s", d.ReasonCode, RuleDistGroupEvidence)
			}
			// Only a sibling that covers the same time is a candidate
			// (groupCandidate).
			g := candidate(d, SourceGroup)
			if !SameSpan(TimeRange{Start: ownTS[0], End: ownTS[len(ownTS)-1]}, tc.sib.Span) {
				if g != nil {
					t.Fatalf("group candidate = %+v, want none", g)
				}
				return
			}
			if g == nil || g.SourceActivityID != "sib-1" || g.Value != gps {
				t.Fatalf("group candidate = %+v", g)
			}
		})
	}
}

func TestCheckSiblingConsensus(t *testing.T) {
	sib := func(id string, value float64, span TimeRange) Sibling {
		return Sibling{ActivityID: id, GPSDistanceM: value, GPSQuality: TierGood, GPSCoverage: 1, Span: span,
			Recording: RecordingFingerprint{DeviceID: "dev-" + id}}
	}
	t.Run("own fair GPS", func(t *testing.T) {
		// Own GPS is only fair (a 12 min gap).
		a := genLine(0, 1, 3600, 0, 0, 1.2)
		la := lastPos(a)
		ps := append(a, genLine(la.sec+720, 1, 3600, 0, la.north+864, 1.2)...)
		span := TimeRange{Start: genTime(0), End: genTime(lastPos(ps).sec)}
		gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
		file := 1.12 * gps
		tests := []struct {
			name    string
			sibs    []Sibling
			verdict Verdict
		}{
			{"all siblings differ", []Sibling{sib("b", gps, span), sib("c", 0.99*gps, span)}, VerdictNotable},
			{"one sibling agrees with the file", []Sibling{sib("b", gps, span), sib("c", file, span)}, VerdictPlausible},
			{"siblings differ in opposite directions", []Sibling{sib("b", gps, span), sib("c", 1.3*file, span)}, VerdictPlausible},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				res := checkOf(ps, func(ci *CheckInput) {
					ci.File.DistanceM = new(file)
					ci.DeviceID = "dev-a"
					ci.Siblings = tc.sibs
				})
				if res.Distance.Verdict != tc.verdict {
					t.Fatalf("verdict %s rules %+v, want %s", res.Distance.Verdict, res.Distance.Rules, tc.verdict)
				}
			})
		}
	})
	t.Run("own good GPS decides", func(t *testing.T) {
		// Own good GPS agrees with the file; a sibling that differs is not
		// evidence against both.
		ps := genLine(0, 1, 7200, 0, 0, 1.2)
		span := TimeRange{Start: genTime(0), End: genTime(lastPos(ps).sec)}
		gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(gps)
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{sib("b", 0.85*gps, span)}
		})
		if res.Distance.Verdict != VerdictPlausible {
			t.Fatalf("verdict %s rules %+v, want plausible", res.Distance.Verdict, res.Distance.Rules)
		}
	})
}

func TestCheckEligibilityAndElapsed(t *testing.T) {
	ps := genLine(0, 1, 3600, 0, 0, 1.2)

	t.Run("indoor marks distance unknown", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(1000.0)
			ci.Flags.IsIndoor = true
		})
		if res.Distance.Verdict != VerdictUnknown || res.Distance.Eligibility.Status != EligibilityUnknown {
			t.Fatalf("distance = %+v, want unknown", res.Distance)
		}
	})

	t.Run("open water never impossible", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File.DistanceM = new(1000.0)
			ci.Flags.WaterSport, ci.Flags.OpenWater = true, true
		})
		if res.Distance.Verdict != VerdictImpossibleUnverified || res.Distance.Eligibility.Status != EligibilityHintOnly {
			t.Fatalf("distance = %s/%s, want impossible_unverified/hint_only", res.Distance.Verdict, res.Distance.Eligibility.Status)
		}
	})

	t.Run("moving time above elapsed", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) { ci.File.MovingTimeS = new(4000.0) })
		mt := res.MovingTime
		if mt.Verdict != VerdictImpossible || mt.ReasonCode != RuleMovingExceedsElapsed {
			t.Fatalf("moving = %s/%s rules %+v, want impossible/%s", mt.Verdict, mt.ReasonCode, mt.Rules, RuleMovingExceedsElapsed)
		}
		if mt.ReasonParams[ParamElapsed] != 3599 {
			t.Fatalf("params = %v", mt.ReasonParams)
		}
	})

	t.Run("no file value", func(t *testing.T) {
		res := checkOf(ps, nil)
		if res.Distance.Verdict != VerdictUnknown || res.Distance.FileValue != nil {
			t.Fatalf("distance = %+v, want unknown without file value", res.Distance)
		}
	})
}

func TestCheckResultJSON(t *testing.T) {
	ps := genUpDown(700, 300, 300)
	ps = withDevice(ps, 1, func(int) bool { return false })
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(300.0), ElevationLossM: new(300.0), MovingTimeS: new(5000.0)}
	})
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"algorithm_version", "distance", "elevation", "moving_time", "gps", "altitude", "speeds"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing key %q in %s", k, b)
		}
	}
	speeds := m["speeds"].(map[string]any)
	for _, k := range []string{"gps_max_ms", "gps_cum_max_m", "device_cum_max_m"} {
		if _, ok := speeds[k]; !ok {
			t.Fatalf("missing speeds key %q in %s", k, b)
		}
	}
	if _, ok := speeds["device_max_ms"]; ok {
		t.Fatalf("device_max_ms with GPS fixes: %s", b)
	}
	dist := m["distance"].(map[string]any)
	for _, k := range []string{"metric", "eligibility", "file_value", "candidates", "verdict"} {
		if _, ok := dist[k]; !ok {
			t.Fatalf("missing distance key %q in %s", k, b)
		}
	}
	cand := dist["candidates"].([]any)[0].(map[string]any)
	for _, k := range []string{"source", "value", "quality"} {
		if _, ok := cand[k]; !ok {
			t.Fatalf("missing candidate key %q in %s", k, b)
		}
	}
	if q := cand["quality"].(map[string]any); q["tier"] == nil {
		t.Fatalf("quality without tier: %s", b)
	}
	var back Result
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	b2, _ := json.Marshal(back)
	if string(b) != string(b2) {
		t.Fatalf("round trip differs:\n%s\n%s", b, b2)
	}
	if back.Speeds == nil || *back.Speeds.GPSMaxMS != *res.Speeds.GPSMaxMS || back.Speeds.GPSCumMaxM != res.Speeds.GPSCumMaxM {
		t.Fatalf("speeds round trip: %+v, want %+v", back.Speeds, res.Speeds)
	}
	// A result cached before the speed summary decodes without one.
	delete(m, "speeds")
	old, _ := json.Marshal(m)
	var noSpeeds Result
	if err := json.Unmarshal(old, &noSpeeds); err != nil || noSpeeds.Speeds != nil {
		t.Fatalf("result without speeds: %v %+v", err, noSpeeds.Speeds)
	}
	// Deterministic output.
	b3, _ := json.Marshal(checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(300.0), ElevationLossM: new(300.0), MovingTimeS: new(5000.0)}
	}))
	if string(b) != string(b3) {
		t.Fatal("Check is not deterministic")
	}
}

func BenchmarkCheck50k(b *testing.B) {
	// 50 000 points: walking with regular stops, device distance and
	// altitude on every sample, one lift segment.
	var ps []genPos
	for len(ps) < 50000 {
		p := genPos{sec: -1}
		if len(ps) > 0 {
			p = lastPos(ps)
		}
		ps = append(ps, genLine(p.sec+1, 1, 1800, p.east, p.north, 1.4)...)
		q := lastPos(ps)
		ps = append(ps, genStationary(q.sec+1, 1, 600, q.east, q.north, uint64(len(ps)))...)
	}
	for i := range ps {
		ps[i].altitudeM, ps[i].hasAltitude = 400+ps[i].north*0.05, true
	}
	ps = withDevice(ps, 1, func(int) bool { return false })
	ci := CheckInput{Input: genInput(ps)}
	ci.Lifts = []TimeRange{{Start: genTime(5000), End: genTime(5600)}}
	ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(100.0), ElevationLossM: new(0.0), MovingTimeS: new(30000.0)}
	b.ResetTimer()
	for b.Loop() {
		Check(ci)
	}
}

func elevationOf(ps []genPos, gain float64, dem bool) Result {
	return checkOf(ps, func(ci *CheckInput) {
		ci.File = FileValues{ElevationGainM: new(gain)}
		ci.AltitudeIsDEM = dem
	})
}

func TestCheckElevationBand(t *testing.T) {
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), false)
	strict, loose := er.GainM, er.LooseGainM
	if er.Quality.Tier != TierGood || loose < 1.5*strict || strict < 400 {
		t.Fatalf("fixture: strict %.1f loose %.1f quality %+v", strict, loose, er.Quality)
	}
	tests := []struct {
		name string
		file float64
		want Verdict
	}{
		{"at the strict edge", strict, VerdictPlausible},
		{"inside the band", (strict + loose) / 2, VerdictPlausible},
		{"at the loose edge", loose, VerdictPlausible},
		{"above the loose edge within the margin", loose * 1.14, VerdictPlausible},
		// Above the band only a second source shows an over-count.
		{"above the loose edge beyond the margin", loose * 1.16, VerdictPlausible},
		{"far above the loose edge", loose * 3, VerdictPlausible},
		{"below the strict edge within the margin", strict * 0.86, VerdictPlausible},
		{"below the strict edge beyond the margin", strict * 0.84, VerdictNotable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := elevationOf(ps, tc.file, false).Elevation
			if e.Verdict != tc.want {
				t.Fatalf("file %.1f in [%.1f, %.1f]: verdict %s, want %s; rules %+v", tc.file, strict, loose, e.Verdict, tc.want, e.Rules)
			}
			if tc.want == VerdictNotable {
				if e.ReasonCode != RuleElevGainDiffers {
					t.Fatalf("reason = %s, want %s", e.ReasonCode, RuleElevGainDiffers)
				}
				if e.ReasonParams[ParamCandidateValue] != strict || e.ReasonParams[ParamBandUpper] != loose {
					t.Fatalf("reason params = %v, want candidate %.1f and band upper %.1f", e.ReasonParams, strict, loose)
				}
			}
		})
	}

	t.Run("altitude summary carries the loose edge", func(t *testing.T) {
		res := elevationOf(ps, strict, false)
		if res.Altitude == nil || res.Altitude.LooseGainM != loose || res.Altitude.LooseLossM != er.LooseLossM {
			t.Fatalf("altitude summary = %+v, want loose %.1f/%.1f", res.Altitude, loose, er.LooseLossM)
		}
	})

	t.Run("loss uses the same band", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationLossM: new(er.LossM * 0.84)}
		})
		if e := res.Elevation; e.Verdict != VerdictNotable || e.ReasonCode != RuleElevLossDiffers {
			t.Fatalf("loss below the band: %s/%s, want notable/%s", e.Verdict, e.ReasonCode, RuleElevLossDiffers)
		}
		res = checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationLossM: new(er.LooseLossM * 1.16)}
		})
		if e := res.Elevation; e.Verdict != VerdictPlausible {
			t.Fatalf("loss above the band: %s %+v, want plausible", e.Verdict, e.Rules)
		}
		res = checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationLossM: new(er.LooseLossM)}
		})
		if e := res.Elevation; e.Verdict != VerdictPlausible {
			t.Fatalf("loss at the loose edge: %s %+v, want plausible", e.Verdict, e.Rules)
		}
	})
}

func TestCheckElevationDEMHasNoUpperEdge(t *testing.T) {
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), true)
	if er.Quality.Tier != TierGood {
		t.Fatalf("fixture quality = %+v, want good", er.Quality)
	}
	e := elevationOf(ps, 3*er.LooseGainM, true).Elevation
	if e.Verdict != VerdictPlausible {
		t.Fatalf("far above the loose edge on DEM altitude: %s %+v, want plausible", e.Verdict, e.Rules)
	}
	e = elevationOf(ps, 0.8*er.GainM, true).Elevation
	if e.Verdict != VerdictNotable || e.ReasonCode != RuleElevGainDiffers {
		t.Fatalf("below the strict edge on DEM altitude: %s/%s, want notable/%s", e.Verdict, e.ReasonCode, RuleElevGainDiffers)
	}
	if _, ok := e.ReasonParams[ParamBandUpper]; ok {
		t.Fatalf("band upper reported without an upper edge: %v", e.ReasonParams)
	}
	if _, err := json.Marshal(e); err != nil {
		t.Fatalf("marshal: %v", err)
	}
}

func TestCheckElevationInterleavedHasNoRules(t *testing.T) {
	var ps []genPos
	for i, p := range genRolling(7200, 100, 0) {
		a, b := p, p
		b.altitudeM += 3
		b.east += 0.1
		if i%2 == 1 {
			a, b = b, a // consecutive timestamps continue the same series
		}
		ps = append(ps, a, b)
	}
	for _, file := range []float64{1, 10000} {
		res := elevationOf(ps, file, false)
		if res.Altitude == nil || res.Altitude.Tier != TierPoor || !slices.Contains(res.Altitude.Reasons, ReasonAltitudeAmbiguous) {
			t.Fatalf("altitude = %+v, want poor with %s", res.Altitude, ReasonAltitudeAmbiguous)
		}
		if e := res.Elevation; len(e.Rules) != 0 || e.Verdict != VerdictPlausible {
			t.Fatalf("file %.0f: %s rules %+v, want plausible without rules", file, e.Verdict, e.Rules)
		}
	}
}

func TestCheckElevationFlatNoisyNotOverReported(t *testing.T) {
	// Two hours of riding on flat ground at 5 m/s. The barometric altitude
	// wanders ±0.8 m with a 60 s period plus sensor noise, stored at 0.2 m.
	// The recording counts nothing; a device counting the stored altitude
	// with a 1.2 m deadband counts the wander. That is a noise convention,
	// not an over-report.
	r := rand.New(rand.NewPCG(5, 17))
	ps := genLine(0, 1, 7200, 0, 0, 5)
	for i := range ps {
		ps[i].altitudeM = quantise(300 + 0.8*math.Sin(2*math.Pi*ps[i].sec/60) + 0.25*r.NormFloat64())
		ps[i].hasAltitude = true
	}
	device, _ := deadbandGainLoss(altitudesOf(ps), 1.2)
	res := elevationOf(ps, device, false)
	if res.Altitude == nil || res.Altitude.Tier != TierGood {
		t.Fatalf("altitude = %+v, want good", res.Altitude)
	}
	rec := candidate(res.Elevation, SourceRecording)
	if rec == nil || device < rec.Value+100 || device < 1.5*rec.Value {
		t.Fatalf("fixture: device %.1f vs recording %+v; want the device well above the recording", device, rec)
	}
	if e := res.Elevation; e.Verdict != VerdictPlausible {
		t.Fatalf("device %.1f, recording %.1f, loose %.1f: %s %+v, want plausible",
			device, rec.Value, res.Altitude.LooseGainM, e.Verdict, e.Rules)
	}
}

// TestCheckAfterFiniteBoundary pins the input contract: a stored +Inf
// altitude or NaN speed or distance, and a NaN file value, make the raw
// result unserialisable; after FinitePoint and FileValues.Finite the result
// marshals and the non-finite file value counts as absent.
func TestCheckAfterFiniteBoundary(t *testing.T) {
	ps := genLine(0, 1, 1800, 0, 0, 1.2)
	for i := range ps {
		ps[i].altitudeM, ps[i].hasAltitude = 300+float64(i%60), true
	}
	ps = withDevice(ps, 1, func(int) bool { return false })
	ci := CheckInput{Input: genInput(ps), File: FileValues{DistanceM: new(math.NaN()), ElevationGainM: new(120.0)}}
	ci.Points[100].AltitudeM = new(math.Inf(1))
	ci.Points[200].SpeedMS = new(math.NaN())
	ci.Points[300].DistanceM = new(math.Inf(-1))

	if _, err := json.Marshal(Check(ci)); err == nil {
		t.Fatalf("raw non-finite input marshalled; the boundary would be untested")
	}

	sane := ci
	sane.Points = slices.Clone(ci.Points)
	for i := range sane.Points {
		FinitePoint(&sane.Points[i])
	}
	sane.File = ci.File.Finite()
	if sane.Points[100].AltitudeM != nil || sane.Points[200].SpeedMS != nil || sane.Points[300].DistanceM != nil {
		t.Fatalf("FinitePoint kept a non-finite value")
	}
	if sane.Points[101].AltitudeM == nil || sane.File.ElevationGainM == nil || sane.File.DistanceM != nil {
		t.Fatalf("finite values changed: alt %v gain %v dist %v", sane.Points[101].AltitudeM, sane.File.ElevationGainM, sane.File.DistanceM)
	}
	res := Check(sane)
	if _, err := json.Marshal(res); err != nil {
		t.Fatalf("result after the boundary does not marshal: %v", err)
	}
	if res.Distance.FileValue != nil || res.Distance.Verdict != VerdictUnknown {
		t.Fatalf("NaN file distance: file %v verdict %s, want absent/unknown", res.Distance.FileValue, res.Distance.Verdict)
	}
}
