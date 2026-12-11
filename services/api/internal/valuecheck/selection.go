package valuecheck

// Source is the key of a candidate value.
type Source string

// Candidate sources.
const (
	SourceFile      Source = "file"
	SourceGPS       Source = "gps"
	SourceRecording Source = "recording"
	SourceDEM       Source = "dem"
	SourceGroup     Source = "group"
)

// DecisionOrigin says who made a decision.
type DecisionOrigin string

// Decision origins.
const (
	OriginUser       DecisionOrigin = "user"
	OriginDeviceRule DecisionOrigin = "device_rule"
	OriginAuto       DecisionOrigin = "auto"
)

// Decision is the effective source of one metric and who chose it.
type Decision struct {
	Origin DecisionOrigin `json:"origin"`
	Source Source         `json:"source"`
}

// DevicePolicy is the device rule for one metric.
type DevicePolicy string

// Device policies. The zero value is no rule.
const (
	PolicyNone   DevicePolicy = ""
	PolicyStrict DevicePolicy = "strict"
	PolicyTrust  DevicePolicy = "trust"
)

// SelectionInput holds everything the selection of the effective value
// depends on, for one metric.
type SelectionInput struct {
	// Existing is the current decision; nil when the file value is in
	// effect without a decision.
	Existing *Decision
	Policy   DevicePolicy
	Verdict  Verdict
	// Candidate is the replacement source (gps for distance, recording for
	// elevation and moving time; never group, never dem) and CandidateGood
	// whether it is good.
	Candidate     Source
	CandidateGood bool
	// Uncorroborated: the candidate has no second source where the metric
	// needs one (MetricResult.Uncorroborated); it is never applied without
	// the user.
	Uncorroborated bool
	// GlobalSwitch is the user's switch for automatic corrections.
	GlobalSwitch bool
	// HintOnly marks a metric that is never corrected automatically
	// (eligibility hint_only).
	HintOnly bool
}

// SelectionAction says what happens to the stored decision.
type SelectionAction string

// Selection actions.
const (
	// ActionKeep: keep the existing (user) decision.
	ActionKeep SelectionAction = "keep"
	// ActionSet: store Selection.Set as the decision.
	ActionSet SelectionAction = "set"
	// ActionRemove: delete the existing decision; the file value applies.
	ActionRemove SelectionAction = "remove"
	// ActionNone: no decision exists and none is made; the file value
	// applies.
	ActionNone SelectionAction = "none"
)

// HintVisibility says whether a hint is shown for the metric.
type HintVisibility string

// Hint visibilities.
const (
	HintNone   HintVisibility = "none"
	HintShown  HintVisibility = "shown"
	HintHidden HintVisibility = "hidden"
)

// Selection is the outcome of Select.
type Selection struct {
	Action SelectionAction
	// Set is the decision to store for ActionSet.
	Set  *Decision
	Hint HintVisibility
}

// Select picks the effective value for one metric:
//
//   - a user decision is kept;
//   - with a trust rule the file value applies; impossible verdicts show a
//     hint, notable hints are hidden;
//   - plausible or unknown verdicts remove automatic and device-rule
//     decisions and show nothing;
//   - with a strict rule, impossible or notable verdicts with a good
//     candidate set a device_rule decision (independent of the global
//     switch); otherwise the file value applies with a hint;
//   - without a rule, an impossible verdict sets an auto decision when the
//     global switch is on; every other verdict keeps the file value with a
//     hint.
//
// Hint-only metrics and uncorroborated candidates never get an automatic
// or device-rule decision. When the file value applies, an existing
// automatic or device-rule decision is removed.
func Select(in SelectionInput) Selection {
	if in.Existing != nil && in.Existing.Origin == OriginUser {
		return Selection{Action: ActionKeep, Hint: HintNone}
	}
	file := func(h HintVisibility) Selection {
		if in.Existing != nil {
			return Selection{Action: ActionRemove, Hint: h}
		}
		return Selection{Action: ActionNone, Hint: h}
	}
	set := func(o DecisionOrigin) Selection {
		return Selection{Action: ActionSet, Set: &Decision{Origin: o, Source: in.Candidate}, Hint: HintNone}
	}

	impossibleAny := in.Verdict == VerdictImpossible || in.Verdict == VerdictImpossibleUnverified
	switch {
	case in.Verdict == VerdictPlausible || in.Verdict == VerdictUnknown:
		return file(HintNone)
	case in.Policy == PolicyTrust:
		if impossibleAny {
			return file(HintShown)
		}
		return file(HintHidden)
	case in.HintOnly || !in.CandidateGood || in.Candidate == "" || in.Uncorroborated:
		return file(HintShown)
	case in.Policy == PolicyStrict:
		if in.Verdict == VerdictImpossible || in.Verdict == VerdictNotable {
			return set(OriginDeviceRule)
		}
		return file(HintShown)
	case in.Verdict == VerdictImpossible && in.GlobalSwitch:
		return set(OriginAuto)
	default:
		return file(HintShown)
	}
}
