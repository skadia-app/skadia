package valuecheck

import (
	"math"
	"testing"
)

// The lower bound is skipped for unknown lift inclusion only when it holds
// lift distance; a lift ridden while the receiver stands still adds none.
func TestCheckLowerBoundSkipFollowsLiftDistance(t *testing.T) {
	a := genLine(0, 1, 3000, 0, 0, 1.2)
	la := lastPos(a)
	// A lift segment while the receiver stands exactly still: no lift
	// GPS distance.
	still := genLine(la.sec+1, 1, 600, 0, la.north, 0)
	ls := lastPos(still)
	c := genLine(ls.sec+1, 1, 3000, 0, ls.north+1.2, 1.2)
	ps := append(append(a, still...), c...)
	lift := TimeRange{Start: genTime(la.sec + 60), End: genTime(ls.sec - 60)}

	res := checkOf(ps, func(ci *CheckInput) {
		ci.File.DistanceM = new(2000.0) // far below the ≈ 7.2 km walked
		ci.Lifts = []TimeRange{lift}
		ci.LiftInclusion = LiftsUnknown
	})
	if res.GPS.LiftDistanceM != 0 {
		t.Fatalf("lift distance = %.1f, want 0", res.GPS.LiftDistanceM)
	}
	if !res.GPS.LowerBoundChecked || !hasRule(res.Distance, RuleDistLowerBound) {
		t.Fatalf("lower bound checked %v, rules %+v; want checked and fired", res.GPS.LowerBoundChecked, res.Distance.Rules)
	}
}

// gapLiftTrack walks 3000 s north at 1.2 m/s, rides a lift 3000 m north
// in 360 s without a single fix (a gap longer than gapThreshold, bridged
// by a straight line), and walks 3000 s more. The lift segment lies inside
// the gap, 30 s after its first and 30 s before its last fix.
func gapLiftTrack() (ps []genPos, lift TimeRange, walked float64) {
	a := genLine(0, 1, 3000, 0, 0, 1.2)
	la := lastPos(a)
	c := genLine(la.sec+360, 1, 3000, 0, la.north+3000, 1.2)
	ps = append(a, c...)
	lift = TimeRange{Start: genTime(la.sec + 30), End: genTime(la.sec + 330)}
	return ps, lift, 2 * 2999 * 1.2
}

// The lift GPS distance is the cleaned cumulative distance at lift end
// minus at lift start, also when the lift has no fix inside and the total
// carries it as a straight line across the gap.
func TestLiftDistanceAcrossFixGap(t *testing.T) {
	ps, lift, _ := gapLiftTrack()
	in := genInput(ps)
	in.Lifts = []TimeRange{lift}
	d := CleanGPSDistance(in, MotionOptions{})
	// The bridge is 3000 m over 360 s; the lift covers 300 s of it.
	if want := 3000.0 * 300 / 360; math.Abs(d.LiftM-want) > 5 {
		t.Fatalf("lift distance = %.1f, want ≈ %.1f (total %.1f)", d.LiftM, want, d.TotalM)
	}
	// The lower bound never joins pieces, so it holds none of the lift.
	if d.LowerBoundLiftM != 0 {
		t.Fatalf("lower bound lift share = %.1f, want 0", d.LowerBoundLiftM)
	}
}

// A file that leaves the lift out agrees with the net GPS distance; with
// unknown inclusion no rule may fire on it. The lower bound holds no lift
// distance, so it is still checked.
func TestCheckLiftAcrossFixGapUnknownInclusion(t *testing.T) {
	ps, lift, walked := gapLiftTrack()
	res := checkOf(ps, func(ci *CheckInput) {
		ci.File.DistanceM = new(walked)
		ci.Lifts = []TimeRange{lift}
		ci.LiftInclusion = LiftsUnknown
	})
	if res.GPS.LiftDistanceM < 2400 {
		t.Fatalf("lift distance = %.1f, want ≈ 2500", res.GPS.LiftDistanceM)
	}
	if res.Distance.Verdict != VerdictPlausible {
		t.Fatalf("verdict %s (tier %s) rules %+v, want plausible", res.Distance.Verdict, res.GPS.Tier, res.Distance.Rules)
	}
	if !res.GPS.LowerBoundChecked {
		t.Fatal("lower bound skipped, want checked: it holds no lift distance")
	}
}

// Lift edges between sparse fixes are interpolated: one fix every 60 s,
// the lift starts and ends 30 s after a fix.
func TestLiftDistanceInterpolatesSparseFixes(t *testing.T) {
	ps := genLine(0, 60, 100, 0, 0, 2) // 120 m per step
	in := genInput(ps)
	in.Lifts = []TimeRange{{Start: genTime(30*60 + 30), End: genTime(40*60 + 30)}}
	d := CleanGPSDistance(in, MotionOptions{})
	if math.Abs(d.LiftM-1200) > 1 {
		t.Fatalf("lift distance = %.1f, want 1200", d.LiftM)
	}
	if d.LowerBoundLiftM < 1190 || d.LowerBoundLiftM > 1201 {
		t.Fatalf("lower bound lift share = %.1f, want ≈ 1200", d.LowerBoundLiftM)
	}
}
