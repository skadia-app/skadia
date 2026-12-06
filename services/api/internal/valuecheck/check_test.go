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
	if e.Verdict != VerdictImpossible || e.ReasonCode != RuleElevGain || !hasRule(e, RuleElevLoss) {
		t.Fatalf("elevation = %s/%s rules %+v, want impossible/%s plus %s", e.Verdict, e.ReasonCode, e.Rules, RuleElevGain, RuleElevLoss)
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
	gps := CleanGPSDistance(genInput(ps)).TotalM
	ownTS := make([]time.Time, len(ps))
	for i, p := range ps {
		ownTS[i] = genTime(p.sec)
	}

	tests := []struct {
		name    string
		sib     Sibling
		verdict Verdict
	}{
		{"independent good sibling", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood,
			Recording: RecordingFingerprint{DeviceID: "dev-b", Timestamps: ownTS}}, VerdictNotable},
		{"re-export is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierGood,
			Recording: RecordingFingerprint{DeviceID: "dev-a", Timestamps: ownTS}}, VerdictPlausible},
		{"fair sibling is no evidence", Sibling{ActivityID: "sib-1", GPSDistanceM: gps, GPSQuality: TierFair,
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
			g := candidate(d, SourceGroup)
			if g == nil || g.SourceActivityID != "sib-1" || g.Value != gps {
				t.Fatalf("group candidate = %+v", g)
			}
		})
	}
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
	for _, k := range []string{"algorithm_version", "distance", "elevation", "moving_time", "gps", "altitude"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing key %q in %s", k, b)
		}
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
