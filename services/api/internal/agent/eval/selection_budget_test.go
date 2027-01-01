package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agent/tools"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A change to many recordings takes two tools, each loaded on its own. Both have
// to fit into the smallest profiles next to a preview with ten examples, and the
// request that calls the change must still show the reference.
func TestSelectionThenChangeFitsSmallContexts(t *testing.T) {
	const preview, id = "preview_activity_selection", "44444444-4444-4444-8444-0000000000%02d"
	samples := make([]map[string]any, 10)
	for i := range samples {
		samples[i] = map[string]any{"id": fmt.Sprintf(id, i), "date": "2025-04-12", "title": "Ride along the river", "sport": "cycling",
			"km": 61.2, "elevation_m": 420, "duration": "2h31min", "duration_s": 9060, "hr": 131, "speed_kmh": 24.3, "city": "Sample Town", "is_commute": false}
	}
	result := func(count, shown int, criteria map[string]any) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"count": count, "executable": true, "selection_ref": "s1:4711", "note": tools.SelectionNote, "sample_count": shown, "truncated": count > shown,
			"sample_activities": samples[:shown], "cap": map[string]any{"sample_limit": 10, "write_limit": 5000}, "criteria": criteria})
		return raw
	}
	filter := map[string]any{"sport_query": "cycling", "sport_type": "cycling", "date_from": "2025-01-01", "date_to": "2025-12-31"}
	load := func(name string) []scriptedCall {
		return []scriptedCall{{Tool: agent.MetaToolLoadTools, Args: fmt.Appendf(nil, `{"names":[%q]}`, name)}}
	}
	for _, tc := range []struct {
		tool, message, selection, args string
		result                         json.RawMessage
		count                          int
	}{
		{"bulk_tag_activities", "Markiere alle Radfahrten aus 2025 mit Saison-2025.", `{"sport_query":"cycling","date_from":"2025-01-01","date_to":"2025-12-31"}`,
			`{"selection_ref":"s1:4711","tag_name":"Saison-2025","mode":"add"}`, result(42, 10, filter), 42},
		{"batch_set_activity_gear", "Ordne allen Radfahrten aus 2025 mein Rad zu.", `{"sport_query":"cycling","date_from":"2025-01-01","date_to":"2025-12-31"}`,
			`{"selection_ref":"s1:4711","gear_id":"11111111-1111-4111-8111-000000000001","role_key":"primary"}`, result(42, 10, filter), 42},
		{"start_recompute_activities", "Berechne diese Fahrt neu.", `{"activity_ids":["` + fmt.Sprintf(id, 0) + `"]}`,
			`{"selection_ref":"s1:4711"}`, result(1, 1, map[string]any{"activity_ids": []string{fmt.Sprintf(id, 0)}}), 1},
	} {
		scenario := conversationScenario{ID: tc.tool, WriteTools: "all", ToolResults: map[string]json.RawMessage{preview: tc.result}, Turns: []conversationTurn{{
			Messages: map[string]string{},
			Script:   [][]scriptedCall{load(preview), {{Tool: preview, Args: json.RawMessage(tc.selection)}}, load(tc.tool), {{Tool: tc.tool, Args: json.RawMessage(tc.args)}}},
		}}}
		for _, lang := range model.SupportedUserLocales {
			scenario.Turns[0].Messages[lang] = tc.message
		}
		for profile, window := range map[string]int{"tiny": 4096, "small": 12000} {
			for _, lang := range model.SupportedUserLocales {
				t.Run(tc.tool+"/"+profile+"/"+lang, func(t *testing.T) {
					run := replayRun(t, profile, scenario)
					run.Connection.ContextWindow = window
					run.Runtime = newFixtureToolRuntime(newFixtureRegistry(), scenario.resultsWith(loadConversationSuite(t)))
					turn := runScenario(context.Background(), run, scenario, lang).Turns[0]
					calls := writeCalls(turn, tc.tool)
					if !turn.ScriptDone || len(calls) != 1 {
						t.Fatalf("the change was not reached: missing %v, calls %+v", turn.Missing, turn.Calls)
					}
					last := len(turn.Requests) - 1
					at := slices.IndexFunc(turn.Requests, func(r modelRequest) bool { return slices.Contains(r.Called, tc.tool) })
					if at < 0 || at == last {
						t.Fatalf("no request after the change: %d of %d", at, last)
					}
					seen := false
					for _, raw := range turn.Requests[at].Results {
						if !strings.Contains(raw, "s1:4711") {
							continue
						}
						var got struct {
							Data struct {
								Count      int
								Note       string
								Executable bool
								Shown      int              `json:"sample_count"`
								Samples    []map[string]any `json:"sample_activities"`
								Criteria   map[string]any
							}
						}
						if err := json.Unmarshal([]byte(raw), &got); err != nil {
							t.Fatal(err)
						}
						seen = got.Data.Note == tools.SelectionNote && got.Data.Count == tc.count && got.Data.Executable && got.Data.Shown == len(got.Data.Samples) && len(got.Data.Criteria) > 0
						for _, s := range got.Data.Samples {
							// A limited answer has the time as text only.
							delete(s, "duration_s")
							seen = seen && len(s) == len(samples[0])-1 && s["duration"] != nil
						}
						if !seen {
							t.Errorf("shown before the change: %s", raw)
						}
					}
					if !seen {
						t.Error("the reference was not in the request that made the change")
					}
				})
			}
		}
	}
}

func (s conversationScenario) resultsWith(suite conversationSuite) map[string]json.RawMessage {
	return suite.resultsFor(s)
}

// The descriptions are what a small model pays before it can do anything.
func TestSelectionToolDescriptionsAreShort(t *testing.T) {
	for _, tool := range []*tools.Tool{tools.PreviewActivitySelectionTool(), tools.BulkTagActivitiesTool(), tools.BatchSetActivityGearTool(), tools.StartRecomputeActivitiesTool()} {
		if len(tool.Description) > 45 || strings.Contains(string(tool.InputSchema), "description") {
			t.Errorf("%s: %q", tool.Name, tool.Description)
		}
	}
}
