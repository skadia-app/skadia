package valuecheck

import "testing"

func TestCheckNoZeroCandidates(t *testing.T) {
	t.Run("indoor device speed never above the threshold", func(t *testing.T) {
		ps := genLine(0, 1, 1800, 0, 0, 0)
		for i := range ps {
			ps[i].noGPS = true
		}
		in := withDeviceSpeed(ps, func(int) float64 { return 0.1 })
		res := Check(CheckInput{Input: in, Flags: ActivityFlags{IsIndoor: true}, File: FileValues{MovingTimeS: new(1500.0)}})
		mt := res.MovingTime
		if mt.Eligibility.Status != EligibilityChecked {
			t.Fatalf("eligibility = %+v, want checked", mt.Eligibility)
		}
		if len(mt.Candidates) != 0 || mt.Replacement != "" {
			t.Fatalf("candidates %+v replacement %q, want none", mt.Candidates, mt.Replacement)
		}
		if _, _, ok := SuggestedSource(mt); ok {
			t.Fatalf("a source is suggested without a candidate")
		}
	})

	t.Run("indoor device speed above the threshold", func(t *testing.T) {
		ps := genLine(0, 1, 1800, 0, 0, 0)
		for i := range ps {
			ps[i].noGPS = true
		}
		in := withDeviceSpeed(ps, func(int) float64 { return 2 })
		res := Check(CheckInput{Input: in, Flags: ActivityFlags{IsIndoor: true}, File: FileValues{MovingTimeS: new(1500.0)}})
		if c := candidate(res.MovingTime, SourceRecording); c == nil || c.Value < 1700 {
			t.Fatalf("moving-time candidate = %+v, want the device-speed time", c)
		}
	})

	t.Run("GPS that never moves", func(t *testing.T) {
		ps := genLine(0, 1, 1800, 0, 0, 0)
		res := checkOf(ps, func(ci *CheckInput) { ci.File.DistanceM = new(5000.0) })
		d := res.Distance
		if d.Eligibility.Status != EligibilityChecked {
			t.Fatalf("eligibility = %+v, want checked", d.Eligibility)
		}
		if c := candidate(d, SourceGPS); c != nil {
			t.Fatalf("gps candidate = %+v, want none below 1 m", c)
		}
		if d.Replacement != "" || len(d.Rules) != 0 {
			t.Fatalf("replacement %q rules %+v, want none", d.Replacement, d.Rules)
		}
	})
}

func TestCheckMovingTimeEqualToElapsed(t *testing.T) {
	// One hour of walking, then one hour standing still: the recording
	// moving time is about one hour, the elapsed time two.
	ps := genLine(0, 1, 3600, 0, 0, 1.2)
	p := lastPos(ps)
	ps = append(ps, genStationary(p.sec+1, 1, 3600, p.east, p.north, 3)...)
	elapsed := lastPos(ps).sec
	tests := []struct {
		name    string
		file    float64
		derived bool
		want    Verdict
	}{
		{"derived moving time equal to the elapsed time", elapsed, true, VerdictUnknown},
		{"derived moving time one second off the elapsed time", elapsed - 1, true, VerdictUnknown},
		{"device moving time equal to the elapsed time", elapsed, false, VerdictPlausible},
		{"derived moving time below the elapsed time", 0.6 * elapsed, true, VerdictPlausible},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{MovingTimeS: new(tc.file), MovingTimeDerived: tc.derived}
			})
			if res.MovingTime.Verdict != tc.want {
				t.Fatalf("verdict %s rules %+v, want %s", res.MovingTime.Verdict, res.MovingTime.Rules, tc.want)
			}
		})
	}
}

func TestCheckMovingTimeHintOnlyWhenDeviceCountsLess(t *testing.T) {
	ps := genLine(0, 1, 3600, 0, 0, 1.2)
	p := lastPos(ps)
	ps = append(ps, genStationary(p.sec+1, 1, 3600, p.east, p.north, 3)...)
	rec := checkOf(ps, nil).MovingTime.Candidates[0].Value
	tests := []struct {
		name string
		file float64
		want Verdict
	}{
		{"device counts more than the recording", 1.6 * rec, VerdictPlausible},
		{"device counts less than the recording", 0.7 * rec, VerdictNotable},
		// Without a standing counter the recording is no second source of
		// its own: a hint (TestCheckSecondSource).
		{"device counts less than half", 0.4 * rec, VerdictImpossibleUnverified},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) { ci.File.MovingTimeS = new(tc.file) })
			if res.MovingTime.Verdict != tc.want {
				t.Fatalf("file %.0f against %.0f: %s rules %+v, want %s", tc.file, rec, res.MovingTime.Verdict, res.MovingTime.Rules, tc.want)
			}
		})
	}
}
