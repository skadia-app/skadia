package valuecheck

import (
	"math"
	"testing"
)

// pauselessExport walks 3600 s north at 1.2 m/s, is carried bridgeM north
// within 480 s without a single fix, and walks 3600 s more: a recording
// exported without its timer pauses, where the transport with the timer
// stopped shows as a fix gap. The gap stays below goodMaxGap and the
// coverage above goodMinCoverage, so the GPS recording itself rates good.
// The device counter counts the walking only (its timer was stopped during
// the transport); it is frozen on the last frozenM metres of the second
// walk. walked is the distance walked.
func pauselessExport(bridgeM, frozenM float64) (ps []genPos, walked float64) {
	a := genLine(0, 1, 3600, 0, 0, 1.2)
	la := lastPos(a)
	b := genLine(la.sec+480, 1, 3600, 0, la.north+bridgeM, 1.2)
	ps = append(a, b...)
	frozenFrom := len(ps) - int(math.Round(frozenM/1.2))
	d := 0.0
	for k := range ps {
		if k > 0 && k != len(a) && k < frozenFrom {
			d += math.Hypot(ps[k].east-ps[k-1].east, ps[k].north-ps[k-1].north)
		}
		ps[k].deviceDistM, ps[k].hasDeviceDst = d, true
	}
	return ps, 2 * 3599 * 1.2
}

// The own gps candidate of a pause-less export counts the transport as a
// straight line across the gap. Beyond the soft distance margin that total
// is no measurement of the activity (the same test as measuredSibling), so
// the candidate is at best fair and never an automatic replacement. The
// lower bound never joins pieces, so the hard rule still fires on a file
// far below the walked distance, as a hint.
func TestCheckOwnGPSBridgedIsNoReplacement(t *testing.T) {
	tests := []struct {
		name    string
		bridgeM float64
		tier    Tier
		verdict Verdict
	}{
		{"transport across the gap", 4000, TierFair, VerdictImpossibleUnverified},
		{"bridge within the absolute margin", 250, TierGood, VerdictImpossible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps, _ := pauselessExport(tc.bridgeM, 0)
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{DistanceM: new(5000.0), MovingTimeS: new(7199.0)}
			})
			if res.GPS.Tier != TierGood {
				t.Fatalf("GPS recording quality = %+v, want good", res.GPS.Quality)
			}
			if math.Abs(res.GPS.BridgedM-tc.bridgeM) > 1 {
				t.Fatalf("bridged = %.1f, want %.0f", res.GPS.BridgedM, tc.bridgeM)
			}
			d := res.Distance
			own := candidate(d, SourceGPS)
			if own == nil || own.Quality.Tier != tc.tier {
				t.Fatalf("own gps candidate = %+v, want %s", own, tc.tier)
			}
			bridged := own.Quality.Tier != TierGood
			if got := hasReason(own.Quality, ReasonGPSBridged); got != bridged {
				t.Fatalf("gps_bridged reason = %v, want %v (%+v)", got, bridged, own.Quality)
			}
			if d.Verdict != tc.verdict || d.ReasonCode != RuleDistLowerBound {
				t.Fatalf("distance = %s/%s rules %+v, want %s/%s", d.Verdict, d.ReasonCode, d.Rules, tc.verdict, RuleDistLowerBound)
			}
			if wantRepl := map[bool]Source{true: "", false: SourceGPS}[bridged]; d.Replacement != wantRepl {
				t.Fatalf("replacement = %q, want %q", d.Replacement, wantRepl)
			}
			// Moving time never counts a gap; its candidate keeps the GPS
			// recording quality.
			if mt := candidate(res.MovingTime, SourceRecording); mt == nil || mt.Quality.Tier != TierGood {
				t.Fatalf("moving-time candidate = %+v, want good", mt)
			}
		})
	}
}

// A total that rests on bridges is no basis for a soft difference either:
// the file of a pause-less export counts what was walked.
func TestCheckOwnGPSBridgedNoSoftRule(t *testing.T) {
	ps, walked := pauselessExport(4000, 0)
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File.DistanceM = new(walked)
	})
	if d := res.Distance; d.Verdict != VerdictPlausible {
		t.Fatalf("distance = %s rules %+v, want plausible", d.Verdict, d.Rules)
	}
}

// H-dist-frozen condition (b) compares the file with the measured GPS
// distance, without the straight lines across gaps: condition (a) never
// counts a step across a gap either. A frozen per-point counter whose
// session total is complete is then not called impossible because of the
// transport; a session total that misses the frozen stretch still is.
func TestCheckFrozenIgnoresBridges(t *testing.T) {
	const frozenM = 1000
	ps, walked := pauselessExport(4000, frozenM)
	tests := []struct {
		name  string
		file  float64
		fires bool
	}{
		{"session total complete", walked, false},
		{"session total misses the frozen stretch", walked - frozenM, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File.DistanceM = new(tc.file)
			})
			if !res.GPS.Frozen.Checked || res.GPS.Frozen.DisplacementM < 900 {
				t.Fatalf("frozen stats = %+v, want ≈ 1000 m", res.GPS.Frozen)
			}
			d := res.Distance
			if got := hasRule(d, RuleDistFrozen); got != tc.fires {
				t.Fatalf("dist_frozen fired = %v, want %v; rules %+v", got, tc.fires, d.Rules)
			}
			if tc.fires && d.Verdict != VerdictImpossibleUnverified {
				t.Fatalf("verdict = %s, want %s", d.Verdict, VerdictImpossibleUnverified)
			}
		})
	}
}

func hasReason(q Quality, r Reason) bool {
	for _, x := range q.Reasons {
		if x == r {
			return true
		}
	}
	return false
}

// The lift share of a straight line across a gap is reported apart, so the
// measured (bridge-free) lift distance is LiftM − LiftBridgedM.
func TestLiftBridgedAcrossFixGap(t *testing.T) {
	ps, lift, _ := gapLiftTrack()
	in := genInput(ps)
	in.Lifts = []TimeRange{lift}
	d := CleanGPSDistance(in, MotionOptions{})
	// The bridge is 3000 m over 360 s; the lift covers 300 s of it and
	// nothing else.
	if want := 3000.0 * 300 / 360; math.Abs(d.LiftBridgedM-want) > 5 || math.Abs(d.LiftM-d.LiftBridgedM) > 1 {
		t.Fatalf("lift bridged = %.1f of %.1f, want ≈ %.1f of the same", d.LiftBridgedM, d.LiftM, want)
	}
}
