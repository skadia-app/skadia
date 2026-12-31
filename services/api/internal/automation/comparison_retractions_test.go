package automation

import (
	"maps"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func TestPreviewSummaryIncludesExecutableSystemRetractions(t *testing.T) {
	systemType := "round_trip"
	rule := model.AutomationRule{IsSystem: true, SystemType: &systemType}
	for _, tc := range []struct {
		name, assigned, status, reason string
		flag                           bool
		want                           []string
	}{
		{name: "tag and flag", assigned: "rule", status: "no_match", flag: true, want: []string{"remove_tag", "set_field"}},
		{name: "tag only", assigned: "enrichment", status: "no_match", want: []string{"remove_tag"}},
		{name: "flag only", status: "no_match", flag: true, want: []string{"set_field"}},
		{name: "manually assigned", assigned: "manual", status: "no_match", flag: true},
		{name: "no previous effect", status: "no_match"},
		{name: "not evaluated", assigned: "rule", status: "skipped", reason: "source_unavailable", flag: true},
		{name: "stopped by earlier match", assigned: "rule", status: "no_match", reason: "stop_on_match", flag: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tagID = "round-trip-tag"
			g := RuleEvalState{
				lookup:   StateLookup{tags: map[string]tagInfo{tagID: {name: "Round trip", system: true, systemCode: systemType}}},
				assigned: map[string]string{tagID: tc.assigned},
				values:   map[string]any{"is_round_trip": tc.flag},
			}
			s := g.state(rule, rules.Decision{Status: tc.status, Reason: tc.reason, BranchIndex: -1}, nil)
			var actions []string
			for _, effect := range s.Effects {
				if s.includesInSummary(effect) {
					actions = append(actions, effect.Action)
				}
			}
			if !slices.Equal(actions, tc.want) {
				t.Fatalf("preview reports %v, want %v; effects: %+v", actions, tc.want, s.Effects)
			}
		})
	}
}

func TestPreviewSummaryKeepsSuppressedMatches(t *testing.T) {
	s := previewState{Status: "matched"}
	if !s.includesInSummary(previewEffect{Type: "action", Reason: "removed_by_user"}) {
		t.Fatal("an existing match with a suppressed action should still be summarized")
	}
}

func TestPreviewSummaryNamesOnlyWhitelistedRetractedFields(t *testing.T) {
	for _, tc := range []struct {
		name, kind, target, retractedField string
	}{
		{name: "canonical flag", kind: "retraction", target: "is_round_trip", retractedField: "is_round_trip"},
		{name: "other field", kind: "retraction", target: "title"},
		{name: "ordinary action", kind: "action", target: "is_round_trip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			effect := previewEffect{Type: tc.kind, Action: "set_field", Target: tc.target, Executable: true, value: "private operand"}
			want := map[string]any{"rule_name": "Test rule", "action": "set_field", "suppressed": false}
			if tc.retractedField != "" {
				want["retracted_field"] = tc.retractedField
			}
			if got := effect.describe(nil).hit("Test rule"); !maps.Equal(got, want) {
				t.Fatalf("summary = %v, want %v", got, want)
			}
		})
	}
}
