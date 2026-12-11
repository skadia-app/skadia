package valuecheck

import (
	"testing"
)

// windowTrack is a walk of about three hours over a barometric climb and
// descent, one sample per second, whose activity window ends after the
// first inside samples: the stored stream runs on past the window.
func windowTrack(inside int) Input {
	in := genInput(genUpDown(700, 800, 600))
	in.End = in.Points[inside-1].Time
	return in
}

// windowTrackSamples is the sample count of windowTrack.
func windowTrackSamples() int { return len(genUpDown(700, 800, 600)) }

// Every metric's own candidate is derived inside the activity window. When
// the window leaves more than siblingDiffShare of the usable samples
// outside, it does not describe the recording, so no candidate derived
// inside it is good: the GPS recording, the gps distance candidate, the
// altitude and the elevation and moving-time candidates are poor with
// window_mismatch. A window set by a trim or split leaves the samples
// outside on purpose.
func TestWindowMismatchQuality(t *testing.T) {
	n := windowTrackSamples()
	tests := []struct {
		name     string
		in       func() Input
		mismatch bool
	}{
		{"whole recording", func() Input { return windowTrack(n) }, false},
		{"9 % outside", func() Input { return windowTrack(n - n*9/100) }, false},
		{"11 % outside", func() Input { return windowTrack(n - n*11/100) }, true},
		{"window of 8 s", func() Input { return windowTrack(9) }, true},
		{"samples before the window", func() Input {
			in := windowTrack(n)
			in.Start = in.Points[n*15/100].Time
			return in
		}, true},
		{"window set by a trim", func() Input {
			in := windowTrack(n / 2)
			in.WindowEdited = true
			return in
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.in()
			res := Check(CheckInput{Input: in, File: FileValues{
				DistanceM: new(1000.0), ElevationGainM: new(10.0), MovingTimeS: new(100.0),
			}})
			check := func(what string, q Quality) {
				t.Helper()
				if got := hasReason(q, ReasonWindowMismatch); got != tc.mismatch {
					t.Fatalf("%s: window_mismatch = %v, want %v (%+v)", what, got, tc.mismatch, q)
				}
				if tc.mismatch && q.Tier != TierPoor {
					t.Fatalf("%s: tier = %s, want poor (%+v)", what, q.Tier, q)
				}
			}
			check("GPS summary", res.GPS.Quality)
			if res.Altitude == nil {
				t.Fatal("no altitude summary")
			}
			check("altitude summary", res.Altitude.Quality)
			for _, c := range []struct {
				m   MetricResult
				src Source
			}{{res.Distance, SourceGPS}, {res.Elevation, SourceRecording}, {res.MovingTime, SourceRecording}} {
				own := candidate(c.m, c.src)
				if own == nil {
					t.Fatalf("%s: no %s candidate (eligibility %+v)", c.m.Metric, c.src, c.m.Eligibility)
				}
				check(string(c.m.Metric), own.Quality)
				if tc.mismatch && c.m.Replacement != "" {
					t.Fatalf("%s: replacement %q from a mismatched window", c.m.Metric, c.m.Replacement)
				}
			}
			if !tc.mismatch && (res.GPS.Tier != TierGood || res.Altitude.Tier != TierGood) {
				t.Fatalf("GPS %+v / altitude %+v, want both good", res.GPS.Quality, res.Altitude.Quality)
			}
		})
	}
}

// The stored shape of the defect: the activity window and the elapsed
// time cover the first seconds of a recording of two hours, and the file
// moving time is the recording's. The moving time does exceed the elapsed
// time, so H-moving fires, but the candidate derived inside the window
// counts seconds and is no replacement: the verdict is a hint.
func TestCheckWindowMismatchMovingTime(t *testing.T) {
	in := windowTrack(9)
	res := Check(CheckInput{Input: in, File: FileValues{MovingTimeS: new(7000.0)}})
	mt := res.MovingTime
	if mt.Eligibility.Status != EligibilityChecked {
		t.Fatalf("eligibility = %+v, want checked", mt.Eligibility)
	}
	if mt.Verdict != VerdictImpossibleUnverified || mt.ReasonCode != RuleMovingExceedsElapsed {
		t.Fatalf("moving time = %s/%s rules %+v, want impossible_unverified/%s", mt.Verdict, mt.ReasonCode, mt.Rules, RuleMovingExceedsElapsed)
	}
	if mt.Replacement != "" {
		t.Fatalf("replacement = %q, want none", mt.Replacement)
	}
}

// The device-speed moving-time candidate is derived inside the window too.
func TestWindowMismatchDeviceSpeed(t *testing.T) {
	in := windowTrack(9)
	for i := range in.Points {
		in.Points[i].SpeedMS = new(1.2)
	}
	res := Check(CheckInput{Input: in, File: FileValues{MovingTimeS: new(7000.0)}, Flags: ActivityFlags{IsIndoor: true}})
	own := candidate(res.MovingTime, SourceRecording)
	if own == nil || own.Method != MovingMethodDeviceSpeed {
		t.Fatalf("moving-time candidate = %+v, want device speed", own)
	}
	if own.Quality.Tier != TierPoor || !hasReason(own.Quality, ReasonMovingDeviceSpeed) || !hasReason(own.Quality, ReasonWindowMismatch) {
		t.Fatalf("quality = %+v, want poor with device speed and window_mismatch", own.Quality)
	}
}
