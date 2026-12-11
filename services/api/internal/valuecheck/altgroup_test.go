package valuecheck

import (
	"slices"
	"testing"
)

// terrainSpanM is the altitude span of the test siblings: above the span of
// every own fixture, so they recorded the same terrain
// (sameTerrain).
const terrainSpanM = 1000

// altSibling is an independent recording-group sibling over span whose own
// altitude counts gain (strict) to loose.
func altSibling(id string, span TimeRange, gain, loose float64, tier Tier, dem bool) Sibling {
	return Sibling{
		ActivityID: id, GPSQuality: TierFair, GPSCoverage: 1, Span: span,
		Recording: RecordingFingerprint{DeviceID: "dev-" + id},
		Altitude: &SiblingAltitude{
			GainM: gain, LooseGainM: loose, LossM: gain, LooseLossM: loose, Tier: tier, DEM: dem, SpanM: terrainSpanM,
		},
	}
}

func spanOf(ps []genPos) TimeRange {
	return TimeRange{Start: genTime(ps[0].sec), End: genTime(lastPos(ps).sec)}
}

func TestCheckAltitudeGroupConflict(t *testing.T) {
	// Good barometric altitude with a clear band; the file is far below it.
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), false)
	strict, loose := er.GainM, er.LooseGainM
	if er.Quality.Tier != TierGood || strict < 400 {
		t.Fatalf("fixture: strict %.1f quality %+v", strict, er.Quality)
	}
	span := spanOf(ps)
	file := 0.3 * strict
	low := altSibling("b", span, file, file*1.05, TierGood, false)
	agree := altSibling("c", span, strict, loose, TierGood, false)

	tests := []struct {
		name     string
		sibs     []Sibling
		conflict bool
	}{
		{"no sibling", nil, false},
		{"independent good sibling far below", []Sibling{low}, true},
		{"two siblings far below", []Sibling{low, altSibling("d", span, file*0.9, file, TierGood, false)}, true},
		{"one sibling agrees with the recording", []Sibling{low, agree}, false},
		{"sibling band within the margin", []Sibling{altSibling("b", span, 0.9*strict, 0.95*strict, TierGood, false)}, false},
		{"fair sibling altitude does not count", []Sibling{altSibling("b", span, file, file, TierFair, false)}, false},
		{"DEM sibling altitude does not count", []Sibling{altSibling("b", span, file, file, TierGood, true)}, false},
		{"sibling over another span does not count", []Sibling{altSibling("b", TimeRange{Start: span.Start, End: span.Start.Add(span.End.Sub(span.Start) / 2)}, file, file, TierGood, false)}, false},
		{"re-export does not count", []Sibling{func() Sibling {
			s := low
			s.Recording = Fingerprint(genInput(ps), "dev-a")
			return s
		}()}, false},
		{"sibling without altitude does not count", []Sibling{func() Sibling {
			s := low
			s.Altitude = nil
			return s
		}()}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{ElevationGainM: new(file)}
				ci.DeviceID = "dev-a"
				ci.Siblings = tc.sibs
			})
			got := res.Altitude != nil && slices.Contains(res.Altitude.Reasons, ReasonAltitudeGroupConflict)
			if got != tc.conflict {
				t.Fatalf("group conflict = %t, want %t (altitude %+v)", got, tc.conflict, res.Altitude)
			}
			e := res.Elevation
			if tc.conflict {
				if res.Altitude.Tier != TierFair {
					t.Fatalf("altitude tier = %s, want fair", res.Altitude.Tier)
				}
				if rec := candidate(e, SourceRecording); rec == nil || rec.Quality.Tier != TierFair {
					t.Fatalf("recording candidate = %+v, want fair", rec)
				}
				if e.Verdict != VerdictPlausible || len(e.Rules) != 0 || e.Replacement != "" {
					t.Fatalf("elevation %s rules %+v replacement %q, want plausible without rules", e.Verdict, e.Rules, e.Replacement)
				}
				return
			}
			if e.Verdict == VerdictPlausible {
				t.Fatalf("elevation plausible without a conflict; rules %+v", e.Rules)
			}
		})
	}

	t.Run("own altitude above the siblings", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(strict)}
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{altSibling("b", span, 0.2*strict, 0.25*strict, TierGood, false)}
		})
		if res.Altitude == nil || res.Altitude.Tier != TierFair || !slices.Contains(res.Altitude.Reasons, ReasonAltitudeGroupConflict) {
			t.Fatalf("altitude = %+v, want fair with %s", res.Altitude, ReasonAltitudeGroupConflict)
		}
	})

	t.Run("own DEM altitude is not judged", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(file)}
			ci.AltitudeIsDEM = true
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{low}
		})
		if res.Altitude == nil || slices.Contains(res.Altitude.Reasons, ReasonAltitudeGroupConflict) {
			t.Fatalf("altitude = %+v, want no group conflict on DEM altitude", res.Altitude)
		}
	})
}

func TestCheckReplacementContradictedByGroup(t *testing.T) {
	t.Run("elevation", func(t *testing.T) {
		ps := genUpDown(711, 790, 790)
		span := spanOf(ps)
		file := 0.15 * 790
		er := DeriveElevation(genInput(ps), false)
		agree := altSibling("b", span, er.GainM, er.LooseGainM, TierGood, false)
		withFile := altSibling("c", span, file, file*1.05, TierGood, false)
		// The file loss lies below the recording's; a sibling whose loss band
		// sits between them, within the margin of the recording's band, is
		// nearer the file loss but no group conflict.
		fileLoss := 0.8 * 790
		lossOnly := altSibling("d", span, er.GainM, er.LooseGainM, TierGood, false)
		lossOnly.Altitude.LossM, lossOnly.Altitude.LooseLossM = 0.88*790, 0.9*790
		tests := []struct {
			name    string
			sibs    []Sibling
			verdict Verdict
			repl    bool
		}{
			// Without a sibling (and without a standing counter) nothing
			// backs the recording: a hint with the recording as suggestion.
			{"no sibling", nil, VerdictImpossibleUnverified, true},
			{"sibling confirms the recording", []Sibling{agree}, VerdictImpossible, true},
			// One sibling agrees with the recording, so the altitude is not
			// in conflict with the group; another one agrees with the file,
			// so the replacement is not confirmed.
			{"a sibling is nearer the file", []Sibling{agree, withFile}, VerdictImpossibleUnverified, false},
			{"a fair sibling near the file does not count", []Sibling{agree, altSibling("c", span, file, file, TierFair, false)}, VerdictImpossible, true},
			// Nearer the file loss only and nearer the replacement on the
			// gain: it neither contradicts nor backs the replacement.
			{"a sibling nearer the file loss only", []Sibling{lossOnly}, VerdictImpossibleUnverified, true},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				res := checkOf(ps, func(ci *CheckInput) {
					ci.File = FileValues{ElevationGainM: new(file), ElevationLossM: new(fileLoss)}
					ci.DeviceID = "dev-a"
					ci.Siblings = tc.sibs
				})
				e := res.Elevation
				if e.Verdict != tc.verdict || e.ReasonCode != RuleElevGain {
					t.Fatalf("elevation %s/%s, want %s/%s; rules %+v", e.Verdict, e.ReasonCode, tc.verdict, RuleElevGain, e.Rules)
				}
				if (e.Replacement != "") != tc.repl {
					t.Fatalf("replacement %q, want set %t", e.Replacement, tc.repl)
				}
				if wantUncorr := tc.repl && tc.verdict != VerdictImpossible; e.Uncorroborated != wantUncorr {
					t.Fatalf("uncorroborated %t, want %t", e.Uncorroborated, wantUncorr)
				}
			})
		}
	})

	t.Run("distance", func(t *testing.T) {
		// The Hike A shape: the device counter stands still, the file is
		// about 70 % of the cleaned GPS distance.
		ps := genLine(0, 1, 7200, 0, 0, 1.2)
		frozen := func(k int) bool { return k%1200 >= 500 && k%1200 < 572 }
		ps = withDevice(ps, 0.745, frozen)
		file := deviceTotal(ps)
		gps := CleanGPSDistance(genInput(ps), MotionOptions{}).TotalM
		span := spanOf(ps)
		sib := func(id string, v float64, tier Tier) Sibling {
			return Sibling{ActivityID: id, GPSDistanceM: v, GPSQuality: tier, GPSCoverage: 1, Span: span,
				Recording: RecordingFingerprint{DeviceID: "dev-" + id}}
		}
		tests := []struct {
			name    string
			sibs    []Sibling
			verdict Verdict
		}{
			{"no sibling", nil, VerdictImpossible},
			{"sibling confirms the GPS distance", []Sibling{sib("b", 0.98*gps, TierGood)}, VerdictImpossible},
			{"a good sibling is nearer the file", []Sibling{sib("b", 0.98*gps, TierGood), sib("c", 1.02*file, TierGood)}, VerdictImpossibleUnverified},
			{"a fair sibling near the file does not count", []Sibling{sib("c", file, TierFair)}, VerdictImpossible},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				res := checkOf(ps, func(ci *CheckInput) {
					ci.File = FileValues{DistanceM: new(file)}
					ci.DeviceID = "dev-a"
					ci.Siblings = tc.sibs
				})
				d := res.Distance
				if d.Verdict != tc.verdict || d.ReasonCode != RuleDistFrozen {
					t.Fatalf("distance %s/%s, want %s/%s; rules %+v", d.Verdict, d.ReasonCode, tc.verdict, RuleDistFrozen, d.Rules)
				}
				if wantRepl := tc.verdict == VerdictImpossible; (d.Replacement != "") != wantRepl {
					t.Fatalf("replacement %q, want set %t", d.Replacement, wantRepl)
				}
			})
		}
	})
}

func TestAltitudeCoverage(t *testing.T) {
	withoutAltitude := func(ps []genPos, from, to int) []genPos {
		for i := from; i < to; i++ {
			ps[i].hasAltitude = false
		}
		return ps
	}
	tests := []struct {
		name string
		ps   func() []genPos
		low  bool
	}{
		{"full coverage", func() []genPos { return genUpDown(711, 790, 790) }, false},
		// 15 % of the window without altitude, in gaps of under ten minutes.
		{"coverage below 90 %", func() []genPos {
			ps := genUpDown(711, 790, 790)
			n := len(ps)
			for k := range 5 {
				from := n/10 + k*n/6
				ps = withoutAltitude(ps, from, from+n*3/100)
			}
			return ps
		}, true},
		// One gap of 11 minutes in a long recording: coverage stays above
		// 90 %, the gap is too long.
		{"gap over ten minutes", func() []genPos {
			ps := genUpDown(711, 790, 790)
			return withoutAltitude(ps, 3000, 3000+660)
		}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := tc.ps()
			res := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{ElevationGainM: new(0.15 * 790)}
			})
			low := res.Altitude != nil && slices.Contains(res.Altitude.Reasons, ReasonAltitudeCoverageLow)
			if low != tc.low {
				t.Fatalf("coverage low = %t, want %t (altitude %+v)", low, tc.low, res.Altitude)
			}
			if tc.low {
				if res.Altitude.Tier != TierFair {
					t.Fatalf("altitude tier = %s, want fair", res.Altitude.Tier)
				}
				if res.Elevation.Verdict == VerdictImpossible || res.Elevation.Verdict == VerdictImpossibleUnverified {
					t.Fatalf("hard rule on partly covered altitude: %s %+v", res.Elevation.Verdict, res.Elevation.Rules)
				}
			} else if e := res.Elevation; !hasRule(e, RuleElevGain) || e.Replacement != SourceRecording {
				// Without a second source the hard rule gives a hint
				// (TestCheckSecondSource); here only that it fires.
				t.Fatalf("elevation %s replacement %q rules %+v, want the hard rule with the recording on fully covered altitude", e.Verdict, e.Replacement, e.Rules)
			}
		})
	}

	t.Run("paused stretch without altitude", func(t *testing.T) {
		ps := withoutAltitude(genUpDown(711, 790, 790), 3000, 3000+660)
		for i := 3000; i < 3660; i++ {
			ps[i].noGPS = true
		}
		res := checkOf(ps, func(ci *CheckInput) {
			ci.Paused = []TimeRange{{Start: genTime(ps[2999].sec), End: genTime(ps[3660].sec)}}
		})
		if res.Altitude == nil || slices.Contains(res.Altitude.Reasons, ReasonAltitudeCoverageLow) {
			t.Fatalf("altitude = %+v, want no coverage reason for a paused stretch", res.Altitude)
		}
	})
}
