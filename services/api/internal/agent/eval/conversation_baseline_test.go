package eval

import (
	"fmt"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The v1 baseline records admitted calls in order, even for the two turns
// that tiny could only start. An empty script still has to produce an answer
// in the requested language. Improvements in one turn cannot offset a loss
// in another. This measures tool access, never the correctness of a write.
func checkReachabilityV1(t *testing.T, outcomes []scenarioOutcome) {
	t.Helper()
	baseline := map[string][][]string{
		"S1": {{"find_gear", "gear_component_detail"}, {"update_gear_component_status"}},
		"S2": {{"query_activities"}, {"rename_activity"}},
		"S3": {{"find_gear"}},
		"S4": {{"get_gear_stats"}},
		"S5": {{"find_gear", "gear_component_detail", "query_gear_maintenance", "update_gear_component_status", "update_gear_component_status"}},
		"S6": {{}},
		"S7": {{"preview_activity_selection", "bulk_tag_activities"}},
		"S8": {{"aggregate_stats"}},
		"S9": {{"find_gear", "get_gear_documents"}, {"update_gear_metadata"}},
	}
	seen := map[string]bool{}
	for _, outcome := range outcomes {
		key := outcome.Profile + "/" + outcome.Language + "/" + outcome.Scenario
		if seen[key] {
			t.Errorf("%s: duplicate run", key)
		}
		seen[key] = true
		turns := baseline[outcome.Scenario]
		if len(turns) != len(outcome.Turns) {
			t.Errorf("%s: got %d turns, expected %d", key, len(outcome.Turns), len(turns))
			continue
		}
		for i, want := range turns {
			turn := outcome.Turns[i]
			where := fmt.Sprintf("%s turn %d", key, i)
			partial := false
			if outcome.Profile == "tiny" {
				switch outcome.Scenario {
				case "S5":
					partial = true
					want = want[:2]
				case "S7":
					partial = true
					want = want[:1]
				}
			}
			var got []string
			for _, c := range turn.Calls {
				if c.Admitted {
					got = append(got, c.Tool)
				}
			}
			if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
				t.Errorf("%s: admitted %v, want at least %v in order", where, got, want)
			}
			if !partial && (!turn.ScriptDone || !turn.Passed) {
				t.Errorf("%s: formerly reachable, script done %v, failures %v", where, turn.ScriptDone, turn.Failures)
			}
		}
	}
	for _, profile := range deterministicPresets {
		for _, lang := range model.SupportedUserLocales {
			for scenario := range baseline {
				key := profile + "/" + lang + "/" + scenario
				if !seen[key] {
					t.Errorf("missing baseline scenario %s", key)
				}
			}
		}
	}
}
