package valuecheck

import "testing"

func TestSelect(t *testing.T) {
	user := &Decision{Origin: OriginUser, Source: SourceFile}
	auto := &Decision{Origin: OriginAuto, Source: SourceGPS}
	rule := &Decision{Origin: OriginDeviceRule, Source: SourceGPS}
	setAuto := &Decision{Origin: OriginAuto, Source: SourceGPS}
	setRule := &Decision{Origin: OriginDeviceRule, Source: SourceGPS}

	type row struct {
		name     string
		existing *Decision
		policy   DevicePolicy
		verdict  Verdict
		good     bool
		global   bool
		hintOnly bool
		action   SelectionAction
		set      *Decision
		hint     HintVisibility
	}
	rows := []row{
		// Row 1: a user decision is kept, whatever else holds.
		{"user/none/impossible/on", user, PolicyNone, VerdictImpossible, true, true, false, ActionKeep, nil, HintNone},
		{"user/strict/notable", user, PolicyStrict, VerdictNotable, true, false, false, ActionKeep, nil, HintNone},
		{"user/trust/plausible", user, PolicyTrust, VerdictPlausible, false, false, false, ActionKeep, nil, HintNone},

		// Row 2: trust keeps file; impossible* shows a hint, notable is hidden.
		{"none/trust/impossible/on", nil, PolicyTrust, VerdictImpossible, true, true, false, ActionNone, nil, HintShown},
		{"none/trust/unverified", nil, PolicyTrust, VerdictImpossibleUnverified, false, false, false, ActionNone, nil, HintShown},
		{"none/trust/notable", nil, PolicyTrust, VerdictNotable, true, false, false, ActionNone, nil, HintHidden},
		{"auto/trust/impossible", auto, PolicyTrust, VerdictImpossible, true, true, false, ActionRemove, nil, HintShown},
		{"rule/trust/notable", rule, PolicyTrust, VerdictNotable, true, false, false, ActionRemove, nil, HintHidden},

		// Row 3: strict + impossible/notable + good candidate → device_rule.
		{"none/strict/impossible/off", nil, PolicyStrict, VerdictImpossible, true, false, false, ActionSet, setRule, HintNone},
		{"none/strict/notable", nil, PolicyStrict, VerdictNotable, true, false, false, ActionSet, setRule, HintNone},
		{"auto/strict/impossible", auto, PolicyStrict, VerdictImpossible, true, true, false, ActionSet, setRule, HintNone},
		{"rule/strict/notable", rule, PolicyStrict, VerdictNotable, true, false, false, ActionSet, setRule, HintNone},

		// Row 4: strict + candidate not good → file, hint.
		{"none/strict/unverified", nil, PolicyStrict, VerdictImpossibleUnverified, false, true, false, ActionNone, nil, HintShown},
		{"none/strict/notable/not good", nil, PolicyStrict, VerdictNotable, false, false, false, ActionNone, nil, HintShown},
		{"rule/strict/notable/not good", rule, PolicyStrict, VerdictNotable, false, false, false, ActionRemove, nil, HintShown},

		// Row 5: no policy + impossible + switch on → auto.
		{"none/none/impossible/on", nil, PolicyNone, VerdictImpossible, true, true, false, ActionSet, setAuto, HintNone},
		{"auto/none/impossible/on", auto, PolicyNone, VerdictImpossible, true, true, false, ActionSet, setAuto, HintNone},

		// Row 6: no policy + impossible + switch off → file, hint.
		{"none/none/impossible/off", nil, PolicyNone, VerdictImpossible, true, false, false, ActionNone, nil, HintShown},
		{"auto/none/impossible/off", auto, PolicyNone, VerdictImpossible, true, false, false, ActionRemove, nil, HintShown},

		// Row 7: no policy + impossible_unverified / notable → file, hint.
		{"none/none/unverified", nil, PolicyNone, VerdictImpossibleUnverified, false, true, false, ActionNone, nil, HintShown},
		{"none/none/notable/on", nil, PolicyNone, VerdictNotable, true, true, false, ActionNone, nil, HintShown},
		{"auto/none/notable", auto, PolicyNone, VerdictNotable, true, true, false, ActionRemove, nil, HintShown},
		{"rule/none/unverified", rule, PolicyNone, VerdictImpossibleUnverified, false, true, false, ActionRemove, nil, HintShown},

		// Row 8: auto / device_rule + plausible / unknown → decision removed.
		{"auto/none/plausible", auto, PolicyNone, VerdictPlausible, true, true, false, ActionRemove, nil, HintNone},
		{"rule/strict/plausible", rule, PolicyStrict, VerdictPlausible, true, true, false, ActionRemove, nil, HintNone},
		{"auto/trust/unknown", auto, PolicyTrust, VerdictUnknown, false, false, false, ActionRemove, nil, HintNone},
		{"rule/none/unknown", rule, PolicyNone, VerdictUnknown, false, true, false, ActionRemove, nil, HintNone},
		{"none/strict/plausible", nil, PolicyStrict, VerdictPlausible, true, true, false, ActionNone, nil, HintNone},

		// Hint-only metrics are never corrected automatically.
		{"hint-only/strict/notable", nil, PolicyStrict, VerdictNotable, true, true, true, ActionNone, nil, HintShown},
		{"hint-only/none/impossible/on", nil, PolicyNone, VerdictImpossible, true, true, true, ActionNone, nil, HintShown},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			in := SelectionInput{
				Existing:      r.existing,
				Policy:        r.policy,
				Verdict:       r.verdict,
				Candidate:     SourceGPS,
				CandidateGood: r.good,
				GlobalSwitch:  r.global,
				HintOnly:      r.hintOnly,
			}
			got := Select(in)
			if got.Action != r.action || got.Hint != r.hint {
				t.Fatalf("Select = %+v, want action %s hint %s", got, r.action, r.hint)
			}
			switch {
			case r.set == nil && got.Set != nil:
				t.Fatalf("set = %+v, want none", *got.Set)
			case r.set != nil && (got.Set == nil || *got.Set != *r.set):
				t.Fatalf("set = %+v, want %+v", got.Set, *r.set)
			}
		})
	}
}
