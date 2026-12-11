package valuecheck

import (
	"slices"
	"testing"
)

// TestCheckSecondSource: an elevation below the recording, and a moving
// time below it, are corrected without the user only when a second source
// backs the recording: a standing distance counter in the same activity
// or, for the elevation, a counting sibling nearer the recording than the
// file. Otherwise the hard rule gives a hint that still suggests the
// recording. A moving time above the elapsed time needs no second source.
func TestCheckSecondSource(t *testing.T) {
	never := func(int) bool { return false }
	blocks := func(k int) bool { return k%1200 >= 500 && k%1200 < 572 }

	t.Run("elevation", func(t *testing.T) {
		base := genUpDown(711, 790, 790)
		span := spanOf(base)
		er := DeriveElevation(genInput(base), false)
		gain, loss := 0.15*790, 0.3*790
		agree := altSibling("b", span, er.GainM, er.LooseGainM, TierGood, false)
		nearFile := altSibling("c", span, gain, gain*1.05, TierGood, false)
		// A re-export of the own recording (same device, same samples) is
		// no independent source.
		reexport := altSibling("d", span, er.GainM, er.LooseGainM, TierGood, false)
		reexport.Recording = Fingerprint(genInput(base), "dev-a")
		// A sibling whose altitude barely moves recorded no terrain.
		flat := altSibling("e", span, er.GainM, er.LooseGainM, TierGood, false)
		flat.Altitude.SpanM = 0.1 * er.SpanM

		tests := []struct {
			name    string
			counter func(int) bool
			sibs    []Sibling
			verdict Verdict
			repl    bool
		}{
			{"standing counter", blocks, nil, VerdictImpossible, true},
			{"counting counter, no sibling", never, nil, VerdictImpossibleUnverified, true},
			{"counting counter, sibling backs the recording", never, []Sibling{agree}, VerdictImpossible, true},
			// One sibling backs the recording, so the altitude is not in
			// conflict with the group; the other one contradicts it.
			{"counting counter, a sibling nearer the file", never, []Sibling{agree, nearFile}, VerdictImpossibleUnverified, false},
			{"counting counter, a re-export is no sibling", never, []Sibling{reexport}, VerdictImpossibleUnverified, true},
			{"counting counter, a flat sibling backs nothing", never, []Sibling{flat}, VerdictImpossibleUnverified, true},
			{"standing counter, sibling nearer the file", blocks, []Sibling{agree, nearFile}, VerdictImpossibleUnverified, false},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				ps := withDevice(slices.Clone(base), 0.745, tc.counter)
				res := checkOf(ps, func(ci *CheckInput) {
					ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(gain), ElevationLossM: new(loss)}
					ci.DeviceID = "dev-a"
					ci.Siblings = tc.sibs
				})
				if frozen := hasRule(res.Distance, RuleDistFrozen); frozen != (tc.counter(500)) {
					t.Fatalf("dist_frozen fired %t; distance rules %+v", frozen, res.Distance.Rules)
				}
				e := res.Elevation
				if e.Verdict != tc.verdict || e.ReasonCode != RuleElevGain {
					t.Fatalf("elevation %s/%s, want %s/%s; rules %+v", e.Verdict, e.ReasonCode, tc.verdict, RuleElevGain, e.Rules)
				}
				if (e.Replacement == SourceRecording) != tc.repl {
					t.Fatalf("replacement %q, want the recording %t", e.Replacement, tc.repl)
				}
				if want := tc.repl && tc.verdict != VerdictImpossible; e.Uncorroborated != want {
					t.Fatalf("uncorroborated %t, want %t", e.Uncorroborated, want)
				}
				// The hint still offers the recording.
				if src, _, ok := SuggestedSource(e); !ok || src != SourceRecording {
					t.Fatalf("suggested %q %t, want the recording", src, ok)
				}
			})
		}

		t.Run("a soft hint needs the second source too", func(t *testing.T) {
			// Rolling terrain without a long climb: half the recorded gain
			// is elev_gain_differs, no hard rule. A strict device rule must
			// not apply it without a second source (Select).
			base := genRolling(7200, 60, 2)
			er := DeriveElevation(genInput(base), false)
			agree := altSibling("b", spanOf(base), er.GainM, er.LooseGainM, TierGood, false)
			file := 0.5 * er.GainM
			for _, tc := range []struct {
				name    string
				counter func(int) bool
				sibs    []Sibling
				uncorr  bool
			}{
				{"alone", never, nil, true},
				{"standing counter", blocks, nil, false},
				{"sibling backs the recording", never, []Sibling{agree}, false},
			} {
				ps := withDevice(slices.Clone(base), 0.745, tc.counter)
				e := checkOf(ps, func(ci *CheckInput) {
					ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(file)}
					ci.DeviceID = "dev-a"
					ci.Siblings = tc.sibs
				}).Elevation
				if e.Verdict != VerdictNotable || e.Replacement != SourceRecording || e.Uncorroborated != tc.uncorr {
					t.Fatalf("%s: %s replacement %q uncorroborated %t, want notable, the recording, uncorroborated %t; rules %+v",
						tc.name, e.Verdict, e.Replacement, e.Uncorroborated, tc.uncorr, e.Rules)
				}
			}
		})

		t.Run("a standing counter backs no file above the recording", func(t *testing.T) {
			// A counter that stood still missed counts: it explains a file
			// value too low, never one too high.
			ps := withDevice(slices.Clone(base), 0.745, blocks)
			above := 1.5 * max(er.GainM, er.LooseGainM)
			e := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(above), ElevationLossM: new(above)}
			}).Elevation
			if e.Replacement != SourceRecording || !e.Uncorroborated {
				t.Fatalf("replacement %q uncorroborated %t, want the recording, uncorroborated", e.Replacement, e.Uncorroborated)
			}
		})
	})

	t.Run("a standing sensor distance backs only the moving time", func(t *testing.T) {
		// A distance from a sensor (hint_only) that stood still points at
		// the sensor, not at the counting of the device: no second source
		// for the elevation, but one for the moving time.
		base := genUpDown(711, 790, 790)
		er := DeriveElevation(genInput(base), false)
		gain, loss := 0.15*790, 0.3*790
		rec := checkOf(base, nil).MovingTime.Candidates[0].Value
		ps := withDevice(slices.Clone(base), 0.745, blocks)
		res := checkOf(ps, func(ci *CheckInput) {
			ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(gain), ElevationLossM: new(loss), MovingTimeS: new(0.4 * rec)}
			ci.Flags.DistanceFromSensor = true
		})
		if res.Distance.Eligibility.Status != EligibilityHintOnly || !hasRule(res.Distance, RuleDistFrozen) {
			t.Fatalf("distance %s, rules %+v; want hint_only with dist_frozen", res.Distance.Eligibility.Status, res.Distance.Rules)
		}
		if e := res.Elevation; e.Verdict != VerdictImpossibleUnverified || e.Replacement != SourceRecording || !e.Uncorroborated {
			t.Fatalf("elevation %s replacement %q uncorroborated %t, want impossible_unverified, the recording, uncorroborated (gain %.0f of %.0f)",
				e.Verdict, e.Replacement, e.Uncorroborated, gain, er.GainM)
		}
		if m := res.MovingTime; m.Verdict != VerdictImpossible || m.Uncorroborated {
			t.Fatalf("moving time %s uncorroborated %t, want impossible; rules %+v", m.Verdict, m.Uncorroborated, m.Rules)
		}
	})

	t.Run("a standing counter backs no loss above the recording", func(t *testing.T) {
		// The replacement takes over gain and loss: with a file loss above
		// the recording the counter explains only half of the correction.
		base := genUpDown(711, 790, 790)
		er := DeriveElevation(genInput(base), false)
		gain := 0.15 * 790
		ps := withDevice(slices.Clone(base), 0.745, blocks)
		for _, tc := range []struct {
			name    string
			loss    float64
			verdict Verdict
		}{
			{"loss below", 0.3 * er.LossM, VerdictImpossible},
			{"loss above", 1.5 * max(er.LossM, er.LooseLossM), VerdictImpossibleUnverified},
		} {
			e := checkOf(ps, func(ci *CheckInput) {
				ci.File = FileValues{DistanceM: new(deviceTotal(ps)), ElevationGainM: new(gain), ElevationLossM: new(tc.loss)}
			}).Elevation
			if e.Verdict != tc.verdict || e.ReasonCode != RuleElevGain || e.Replacement != SourceRecording {
				t.Fatalf("%s: elevation %s/%s replacement %q, want %s/%s, the recording; rules %+v",
					tc.name, e.Verdict, e.ReasonCode, e.Replacement, tc.verdict, RuleElevGain, e.Rules)
			}
			if want := tc.verdict != VerdictImpossible; e.Uncorroborated != want {
				t.Fatalf("%s: uncorroborated %t, want %t", tc.name, e.Uncorroborated, want)
			}
		}
	})

	t.Run("moving time", func(t *testing.T) {
		base := genRolling(7200, 60, 2)
		rec := checkOf(base, nil).MovingTime.Candidates[0].Value
		elapsed := lastPos(base).sec - base[0].sec

		tests := []struct {
			name    string
			counter func(int) bool
			file    float64
			rule    RuleCode
			verdict Verdict
			uncorr  bool
		}{
			{"below the recording, standing counter", blocks, 0.4 * rec, RuleMovingBelowRecording, VerdictImpossible, false},
			{"below the recording, counting counter", never, 0.4 * rec, RuleMovingBelowRecording, VerdictImpossibleUnverified, true},
			{"soft hint, standing counter", blocks, 0.7 * rec, RuleMovingDiffers, VerdictNotable, false},
			{"soft hint, counting counter", never, 0.7 * rec, RuleMovingDiffers, VerdictNotable, true},
			// Above the elapsed time the file is impossible in itself.
			{"above the elapsed time", never, elapsed + 600, RuleMovingExceedsElapsed, VerdictImpossible, false},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				ps := withDevice(slices.Clone(base), 0.745, tc.counter)
				res := checkOf(ps, func(ci *CheckInput) {
					ci.File = FileValues{DistanceM: new(deviceTotal(ps)), MovingTimeS: new(tc.file)}
				})
				if frozen := hasRule(res.Distance, RuleDistFrozen); frozen != tc.counter(500) {
					t.Fatalf("dist_frozen fired %t; distance rules %+v", frozen, res.Distance.Rules)
				}
				m := res.MovingTime
				if m.Verdict != tc.verdict || m.ReasonCode != tc.rule {
					t.Fatalf("moving time %s/%s, want %s/%s; rules %+v", m.Verdict, m.ReasonCode, tc.verdict, tc.rule, m.Rules)
				}
				if m.Replacement != SourceRecording || m.Uncorroborated != tc.uncorr {
					t.Fatalf("replacement %q uncorroborated %t, want the recording, uncorroborated %t", m.Replacement, m.Uncorroborated, tc.uncorr)
				}
			})
		}
	})

	t.Run("distance needs no second source", func(t *testing.T) {
		ps := withDevice(genLine(0, 1, 7200, 0, 0, 1.2), 0.745, blocks)
		d := checkOf(ps, func(ci *CheckInput) { ci.File = FileValues{DistanceM: new(deviceTotal(ps))} }).Distance
		if d.Verdict != VerdictImpossible || d.Uncorroborated {
			t.Fatalf("distance %s uncorroborated %t, want impossible", d.Verdict, d.Uncorroborated)
		}
	})
}

// TestSelectUncorroborated: an uncorroborated candidate is never applied
// without the user, under no device rule and with the switch on; a user
// decision and the trust rule are unaffected.
func TestSelectUncorroborated(t *testing.T) {
	rule := &Decision{Origin: OriginDeviceRule, Source: SourceRecording}
	auto := &Decision{Origin: OriginAuto, Source: SourceRecording}
	user := &Decision{Origin: OriginUser, Source: SourceRecording}
	tests := []struct {
		name     string
		existing *Decision
		policy   DevicePolicy
		verdict  Verdict
		action   SelectionAction
		hint     HintVisibility
	}{
		{"strict, notable", nil, PolicyStrict, VerdictNotable, ActionNone, HintShown},
		{"strict, unverified", nil, PolicyStrict, VerdictImpossibleUnverified, ActionNone, HintShown},
		{"strict, notable, existing device-rule decision", rule, PolicyStrict, VerdictNotable, ActionRemove, HintShown},
		{"no rule, unverified, existing auto decision", auto, PolicyNone, VerdictImpossibleUnverified, ActionRemove, HintShown},
		{"trust, notable", nil, PolicyTrust, VerdictNotable, ActionNone, HintHidden},
		{"user decision", user, PolicyStrict, VerdictNotable, ActionKeep, HintNone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Select(SelectionInput{
				Existing: tc.existing, Policy: tc.policy, Verdict: tc.verdict,
				Candidate: SourceRecording, CandidateGood: true, Uncorroborated: true, GlobalSwitch: true,
			})
			if got.Action != tc.action || got.Hint != tc.hint || got.Set != nil {
				t.Fatalf("Select = %+v, want action %s hint %s", got, tc.action, tc.hint)
			}
		})
	}
	// The same strict, notable input with a second source applies.
	got := Select(SelectionInput{Policy: PolicyStrict, Verdict: VerdictNotable, Candidate: SourceRecording, CandidateGood: true})
	if got.Action != ActionSet || got.Set == nil || got.Set.Origin != OriginDeviceRule {
		t.Fatalf("Select = %+v, want a device-rule decision", got)
	}
}
