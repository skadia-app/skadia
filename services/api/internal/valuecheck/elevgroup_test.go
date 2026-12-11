package valuecheck

import "testing"

// confirmedSibling is an independent recording-group sibling over span whose
// own altitude counts gain (strict) to loose and whose file reports
// fileGain (and the same loss).
func confirmedSibling(id string, span TimeRange, gain, loose, fileGain float64) Sibling {
	s := altSibling(id, span, gain, loose, TierGood, false)
	s.Altitude.FileGainM, s.Altitude.FileLossM = new(fileGain), new(fileGain)
	return s
}

// TestCheckElevationOverCountNeedsSecondSource: a file value above the
// band of the own recording is no hint on its own; below the band it is.
func TestCheckElevationOverCountNeedsSecondSource(t *testing.T) {
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), false)
	if er.Quality.Tier != TierGood || er.GainM < 400 {
		t.Fatalf("fixture: strict %.1f quality %+v", er.GainM, er.Quality)
	}
	t.Run("over-count without a second source", func(t *testing.T) {
		file := 2 * max(er.LooseGainM, er.GainM)
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(file), ElevationLossM: new(file)}
		})
		if e := res.Elevation; e.Verdict != VerdictPlausible || len(e.Rules) != 0 {
			t.Fatalf("elevation %s rules %+v, want plausible", e.Verdict, e.Rules)
		}
	})
	t.Run("under-count stays a hint", func(t *testing.T) {
		file := 0.5 * er.GainM
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(file)}
		})
		if e := res.Elevation; e.Verdict != VerdictNotable || e.ReasonCode != RuleElevGainDiffers {
			t.Fatalf("elevation %s reason %s, want notable %s", e.Verdict, e.ReasonCode, RuleElevGainDiffers)
		}
	})
}

// TestCheckElevationGroupEvidence: two devices record the same ride. The
// first one's file counts far more than the second one, whose file agrees
// with its own recording.
func TestCheckElevationGroupEvidence(t *testing.T) {
	ps := genRolling(7200, 60, 2)
	er := DeriveElevation(genInput(ps), false)
	s := er.GainM
	if er.Quality.Tier != TierGood || s < 400 {
		t.Fatalf("fixture: strict %.1f quality %+v", s, er.Quality)
	}
	span := spanOf(ps)
	fileA := 1.75 * s
	partner := confirmedSibling("b", span, 0.66*s, 0.75*s, 0.7*s)

	check := func(file float64, sibs ...Sibling) MetricResult {
		return checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(file), ElevationLossM: new(file)}
			ci.DeviceID = "dev-a"
			ci.Siblings = sibs
		}).Elevation
	}

	t.Run("file far above a confirmed partner", func(t *testing.T) {
		e := check(fileA, partner)
		if e.Verdict != VerdictNotable || e.ReasonCode != RuleElevGroupEvidence {
			t.Fatalf("elevation %s reason %s rules %+v, want notable %s", e.Verdict, e.ReasonCode, e.Rules, RuleElevGroupEvidence)
		}
		if e.ReasonParams[ParamSiblingValue] != 0.7*s || e.Rules[0].SourceActivityID != "b" {
			t.Fatalf("hit %+v, want the partner's file value and id", e.Rules[0])
		}
		if e.Replacement != "" {
			t.Fatalf("replacement %q, want none from group evidence", e.Replacement)
		}
		c := groupCand(e, "b")
		if c == nil || c.Value != 0.7*s || c.LossValue == nil || *c.LossValue != 0.7*s {
			t.Fatalf("group candidate = %+v, want the partner's file values", c)
		}
		src, id, ok := SuggestedSource(e)
		if !ok || src != SourceGroup || id != "b" {
			t.Fatalf("suggested %q %q %t, want the partner", src, id, ok)
		}
	})
	t.Run("a partner with an almost flat altitude is no evidence and no candidate", func(t *testing.T) {
		// The partner's altitude barely moves while the own one climbs: it
		// recorded no terrain. Its small totals confirm each other, but they
		// are no evidence and no candidate for this activity.
		flat := confirmedSibling("b", span, 5, 40, 6)
		flat.Altitude.SpanM = 0.4 * er.SpanM
		e := check(fileA, flat)
		if hasRule(e, RuleElevGroupEvidence) || e.Verdict != VerdictPlausible {
			t.Fatalf("%s rules %+v, want plausible without evidence", e.Verdict, e.Rules)
		}
		if c := groupCand(e, "b"); c != nil {
			t.Fatalf("group candidate %+v, want none from a flat partner", c)
		}
		flat.Altitude.SpanM = 0.6 * er.SpanM
		if e := check(fileA, flat); !hasRule(e, RuleElevGroupEvidence) || groupCand(e, "b") == nil {
			t.Fatalf("rules %+v candidates %+v, want evidence and a candidate once the partner spans the terrain", e.Rules, e.Candidates)
		}
	})
	t.Run("a file inside the own loose band is still group evidence", func(t *testing.T) {
		// The own loose count explains small noise steps a device counts as
		// climbing; only the recorded gain confirms the own file, so the
		// group shows such an over-count.
		file := (er.GainM + er.LooseGainM) / 2
		if !softDiffers(file, er.GainM, softElevRel, softElevAbsM) {
			t.Fatalf("fixture: file %.0f within the margin of the recorded gain %.0f", file, er.GainM)
		}
		e := check(file, partner)
		if e.ReasonCode != RuleElevGroupEvidence {
			t.Fatalf("file %.0f in the own band [%.0f, %.0f]: %s rules %+v, want %s", file, er.GainM, er.LooseGainM, e.Verdict, e.Rules, RuleElevGroupEvidence)
		}
	})
	t.Run("group evidence suggests the partner over a good recording", func(t *testing.T) {
		// The own altitude agrees with the partner (no group conflict), so
		// the recording stays good and is the replacement; the hint compares
		// the file with the partner, so the partner is suggested.
		e := check(1.6*s, confirmedSibling("b", span, 0.9*s, 0.95*s, 0.92*s))
		if e.ReasonCode != RuleElevGroupEvidence || e.Replacement != SourceRecording {
			t.Fatalf("reason %s replacement %q, want %s with the recording as replacement", e.ReasonCode, e.Replacement, RuleElevGroupEvidence)
		}
		src, id, ok := SuggestedSource(e)
		if !ok || src != SourceGroup || id != "b" {
			t.Fatalf("suggested %q %q %t, want the partner", src, id, ok)
		}
	})
	t.Run("file below a confirmed partner", func(t *testing.T) {
		e := check(0.3*s, confirmedSibling("b", span, s, 1.05*s, s))
		if !hasRule(e, RuleElevGroupEvidence) {
			t.Fatalf("rules %+v, want %s", e.Rules, RuleElevGroupEvidence)
		}
	})
	t.Run("own file agrees with the own recording", func(t *testing.T) {
		// Two recordings that each agree with their own file disagree in
		// their altitude, which the altitude quality judges; no file is
		// shown wrong.
		e := check(1.1*s, confirmedSibling("b", span, 0.4*s, 0.42*s, 0.4*s))
		if hasRule(e, RuleElevGroupEvidence) {
			t.Fatalf("rules %+v, want no group evidence", e.Rules)
		}
	})
	t.Run("file within the margin of the partner's band", func(t *testing.T) {
		e := check(0.78*s, partner)
		if hasRule(e, RuleElevGroupEvidence) {
			t.Fatalf("rules %+v, want no group evidence", e.Rules)
		}
	})
	t.Run("a second partner near the file", func(t *testing.T) {
		e := check(fileA, partner, confirmedSibling("c", span, 1.7*s, 1.8*s, 1.75*s))
		if hasRule(e, RuleElevGroupEvidence) || e.Verdict != VerdictPlausible {
			t.Fatalf("elevation %s rules %+v, want plausible without group evidence", e.Verdict, e.Rules)
		}
	})
	t.Run("partners on both sides", func(t *testing.T) {
		e := check(s, confirmedSibling("b", span, 0.4*s, 0.42*s, 0.4*s), confirmedSibling("c", span, 2*s, 2.1*s, 2*s))
		if hasRule(e, RuleElevGroupEvidence) {
			t.Fatalf("rules %+v, want no group evidence", e.Rules)
		}
	})

	notCounting := []struct {
		name string
		mod  func(*Sibling)
	}{
		{"partner file disagrees with its recording", func(x *Sibling) { x.Altitude.FileGainM = new(1.2 * s) }},
		{"partner without a file value", func(x *Sibling) { x.Altitude.FileGainM, x.Altitude.FileLossM = nil, nil }},
		{"fair partner altitude", func(x *Sibling) { x.Altitude.Tier = TierFair }},
		{"DEM partner altitude", func(x *Sibling) { x.Altitude.DEM = true }},
		{"partner over another span", func(x *Sibling) { x.Span.End = span.Start.Add(span.End.Sub(span.Start) / 2) }},
		{"re-export", func(x *Sibling) { x.Recording = Fingerprint(genInput(ps), "dev-a") }},
	}
	for _, tc := range notCounting {
		t.Run(tc.name, func(t *testing.T) {
			p := confirmedSibling("b", span, 0.66*s, 0.75*s, 0.7*s)
			tc.mod(&p)
			e := check(fileA, p)
			if hasRule(e, RuleElevGroupEvidence) || groupCand(e, "b") != nil {
				t.Fatalf("rules %+v candidates %+v, want no group evidence and no group candidate", e.Rules, e.Candidates)
			}
		})
	}

	t.Run("the partner's own check stays plausible", func(t *testing.T) {
		// Seen from the partner: the first device's file disagrees with its
		// own recording, so it is no evidence.
		first := confirmedSibling("a", span, 1.5*s, 2*s, 2.6*s)
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(1.05 * s), ElevationLossM: new(1.05 * s)}
			ci.DeviceID = "dev-b"
			ci.Siblings = []Sibling{first}
		})
		if e := res.Elevation; e.Verdict != VerdictPlausible || groupCand(e, "a") != nil {
			t.Fatalf("elevation %s rules %+v candidates %+v, want plausible without a group candidate", e.Verdict, e.Rules, e.Candidates)
		}
	})

	t.Run("no group candidate on DEM altitude", func(t *testing.T) {
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{ElevationGainM: new(fileA)}
			ci.AltitudeIsDEM = true
			ci.DeviceID = "dev-a"
			ci.Siblings = []Sibling{partner}
		})
		if groupCand(res.Elevation, "b") != nil {
			t.Fatalf("candidates %+v, want no group candidate", res.Elevation.Candidates)
		}
	})
}

func groupCand(m MetricResult, id string) *Candidate {
	for i := range m.Candidates {
		if c := &m.Candidates[i]; c.Source == SourceGroup && c.SourceActivityID == id {
			return c
		}
	}
	return nil
}
