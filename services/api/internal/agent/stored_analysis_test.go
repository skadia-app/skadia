package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// storedAnalysis mirrors the result of get_analytics for stored clusters and
// correlations.
func storedAnalysis(key string, rows int) string {
	list := make([]any, rows)
	for i := range list {
		list[i] = map[string]any{"feature_a": "sleep_score", "feature_b": "hrv_rmssd", "b_days_after_a": i, "pearson_r": -0.25, "n": 30}
	}
	raw, _ := json.Marshal(map[string]any{
		"analysis": "correlations", "version": StoredAnalysisVersion, "state": "expired", "note": "Expired: a past state, not a current one.",
		"as_of": "2026-04-10T12:00:00.123456Z", "computed_at": "2026-04-09T12:00:00.123456Z", "expires_at": "2026-04-09T13:00:00.123456Z",
		"total": rows, key: list,
	})
	return string(raw)
}

func TestStoredAnalysisKeepsStateWithValues(t *testing.T) {
	succeeded := ResultStatus{Outcome: OutcomeSucceeded}
	p := newProjection("get_analytics", storedAnalysis("pairs", 5), succeeded)
	if p.DetailsLimited {
		t.Error("a complete list is marked as limited")
	}
	more := strings.Replace(storedAnalysis("pairs", 5), `"total":5`, `"total":9`, 1)
	if !newProjection("get_analytics", more, succeeded).DetailsLimited {
		t.Error("a longer stored list is not marked")
	}

	previous := p
	for _, budget := range []int{4096, 700, 500, 400, 260, 200, 150, 100} {
		fitted := previous.fitBudget("get_analytics", budget)
		text := marshalReplay(fitted)
		if utf8.RuneCountInString(text) > budget {
			t.Fatalf("%d: %s", budget, text)
		}
		data, _ := fitted.Data.(map[string]any)
		if budget < 4096 && !fitted.DetailsLimited {
			t.Errorf("%d: shortened without a mark: %s", budget, text)
		}
		if data != nil {
			if data["state"] != "expired" || resultCount(data["version"]) != StoredAnalysisVersion || data["analysis"] != "correlations" {
				t.Errorf("%d: values without their state: %s", budget, text)
			}
			if rows, ok := data["pairs"].([]any); ok && (len(rows) == 0 || data["total"] == nil || data["computed_at"] == nil) {
				t.Errorf("%d: %s", budget, text)
			}
		}
		if before, ok := previous.Data.(map[string]any); data != nil && (!ok || len(data) > len(before)) {
			t.Errorf("%d: details came back: %s", budget, text)
		}
		previous = fitted
	}
	if previous.Data != nil || previous.Coverage != "unknown" {
		t.Errorf("no room: %s", marshalReplay(previous))
	}
	// Kind and state stay readable at the smallest budget of a live result.
	small := marshalReplay(p.fitBudget("get_analytics", 200))
	if !strings.Contains(small, `"state":"expired"`) || strings.Contains(small, `"pairs"`) {
		t.Errorf("200 runes: %s", small)
	}
	if page := marshalReplay(p.fitBudget("get_analytics", 500)); !strings.Contains(page, `"pairs"`) || !strings.Contains(page, `"state":"expired"`) {
		t.Errorf("500 runes: %s", page)
	}
}

func TestReplayLeavesOutUnjudgedAnalyses(t *testing.T) {
	structured := func(result string) string {
		return marshalReplay(newProjection("get_analytics", result, ResultStatus{Outcome: OutcomeSucceeded}))
	}
	call := func(analysis, result string, isStructured bool) HistoryToolCall {
		return HistoryToolCall{Tool: "get_analytics", Args: json.RawMessage(`{"analysis":"` + analysis + `"}`), Result: result, Structured: isStructured}
	}
	old := `{"analysis":"clustering","computed_at":"2026-04-09 12:00:00","data":[{"id":0,"count":3,"activity_ids":["a"]}]}`
	current := storedAnalysis("groups", 1)
	other := HistoryToolCall{Tool: "gear_list", Args: json.RawMessage(`{}`), Result: `{"count":1}`}
	allow := func(string, json.RawMessage) bool { return true }
	for _, tc := range []struct {
		name string
		step []HistoryToolCall
		want bool
	}{
		{"judged clusters", []HistoryToolCall{call("clustering", structured(current), true)}, true},
		{"judged correlations", []HistoryToolCall{call("correlations", structured(current), true), other}, true},
		{"old clusters", []HistoryToolCall{call("clustering", structured(old), true)}, false},
		{"old correlations beside another call", []HistoryToolCall{other, call("correlations", structured(old), true)}, false},
		{"opaque legacy text", []HistoryToolCall{call("clustering", current, false)}, false},
		{"failed read beside another call", []HistoryToolCall{other, call("clustering", `{"outcome":"failed","data":"Error: tool execution failed"}`, true)}, true},
		{"call that did not run", []HistoryToolCall{other, call("correlations", `{"outcome":"not_executed","data":"limit reached"}`, true)}, true},
		{"old failure without a status", []HistoryToolCall{call("clustering", "Error: tool execution failed", false)}, false},
		{"nothing fitted", []HistoryToolCall{call("clustering", `{"outcome":"succeeded","details_limited":true}`, true)}, false},
		{"unreadable arguments", []HistoryToolCall{{Tool: "get_analytics", Args: json.RawMessage(`[`), Result: structured(current), Structured: true}}, false},
		{"readiness keeps its form", []HistoryToolCall{call("readiness", `{"analysis":"readiness","data":{"score":1}}`, false)}, true},
	} {
		got := replayedSteps(1, [][]HistoryToolCall{tc.step}, allow)
		if (len(got) > 0) != tc.want {
			t.Errorf("%s: replayed %d messages, want %t", tc.name, len(got), tc.want)
		}
		if tc.want && !strings.Contains(got[1].Content, `"source":"replay"`) {
			t.Errorf("%s: not marked as an earlier result: %s", tc.name, got[1].Content)
		}
	}
}

// Maintenance stored before its dates named estimates, or in a form that
// cannot be read, is not shown again. A failed call keeps its step.
func TestReplayLeavesOutUnmarkedMaintenance(t *testing.T) {
	allow := func(string, json.RawMessage) bool { return true }
	marked := sampleMaintenance()
	old := sampleMaintenance()
	delete(old.Data.(map[string]any), "version")
	for name, tc := range map[string]struct {
		result     string
		structured bool
		want       bool
	}{
		"marked":                        {marshalReplay(marked), true, true},
		"shortened":                     {marshalReplay(marked.fitBudget(maintenanceTool, 400)), true, true},
		"unmarked":                      {marshalReplay(old), true, false},
		"opaque":                        {marshalReplay(marked.Data), false, false},
		"unreadable":                    {`{"outcome":"succeeded","data":`, true, false},
		"failed":                        {`{"outcome":"failed","data":"Error: tool execution failed"}`, true, true},
		"cut off":                       {marshalReplay(marked) + "x", true, false},
		"failed but with unmarked data": {`{"outcome":"failed","data":{"components":[]}}`, true, false},
		"no space for data":             {marshalReplay(marked.fitBudget(maintenanceTool, 150)), true, true},
	} {
		step := []HistoryToolCall{{Tool: maintenanceTool, Args: json.RawMessage(`{}`), Result: tc.result, Structured: tc.structured}}
		if got := replayedSteps(1, [][]HistoryToolCall{step}, allow); (len(got) > 0) != tc.want {
			t.Errorf("%s: replayed %d messages, want %t", name, len(got), tc.want)
		}
	}
}

// The state has to survive the way a result is really stored and read back.
func TestStoredAnalysisReplaysAsStored(t *testing.T) {
	p := newProjection("get_analytics", storedAnalysis("groups", 2), ResultStatus{Outcome: OutcomeSucceeded})
	msg := conversationMessage{tool: "get_analytics", Content: marshalReplay(p), projection: &p, replayIndex: 1}
	args := json.RawMessage(`{"analysis":"clustering"}`)
	sink := &captureSink{events: []SSEEvent{{Type: EventToolResult, CallIndex: 1, Tool: "get_analytics", ModelArgs: args, ToolStep: 1, ResultStatus: p.ResultStatus}}}
	storeFirstProjections(sink, []conversationMessage{msg})
	replay := replayedSteps(1, StoredToolSteps(StoreToolEvent(nil, sink.events[0])), func(string, json.RawMessage) bool { return true })
	if len(replay) != 2 || !strings.Contains(replay[1].Content, `"state":"expired"`) || !strings.Contains(replay[1].Content, `"source":"replay"`) {
		t.Fatalf("replay = %+v", replay)
	}
}

func TestShortenedEmptyAndUnreadableAnalyses(t *testing.T) {
	for name, tc := range map[string]struct {
		result string
		want   []string
	}{
		"empty": {`{"analysis":"clustering","version":2,"state":"no_expiry","note":"` + strings.Repeat("x", 120) + `","as_of":"2026-04-10T12:00:00.123456Z","computed_at":"2026-04-09T12:00:00.123456Z","total":0,"groups":[]}`,
			[]string{`"state":"no_expiry"`, `"total":0`}},
		"unreadable": {`{"analysis":"clustering","version":2,"state":"unreadable","note":"` + strings.Repeat("x", 120) + `","as_of":"2026-04-10T12:00:00.123456Z","computed_at":"2026-04-09T12:00:00.123456Z"}`,
			[]string{`"state":"unreadable"`}},
		"groups": {storedAnalysis("groups", 5), []string{`"state":"expired"`, `"computed_at"`}},
	} {
		got := marshalReplay(newProjection("get_analytics", tc.result, ResultStatus{Outcome: OutcomeSucceeded}).fitBudget("get_analytics", 200))
		if utf8.RuneCountInString(got) > 200 {
			t.Errorf("%s: %s", name, got)
		}
		for _, part := range tc.want {
			if !strings.Contains(got, part) {
				t.Errorf("%s: %s lacks %s", name, got, part)
			}
		}
	}
}

func TestStoredAnalysisKeepsEmptyCountAcrossFits(t *testing.T) {
	for _, tc := range []struct{ analysis, key string }{
		{"clustering", "groups"},
		{"correlations", "pairs"},
	} {
		t.Run(tc.analysis, func(t *testing.T) {
			raw := marshalReplay(map[string]any{
				"analysis": tc.analysis, "version": StoredAnalysisVersion, "state": "no_expiry",
				"note": "An empty stored analysis.", "total": 0, tc.key: []any{},
				"as_of": "2026-04-10T12:00:00.123456Z", "computed_at": "2026-04-09T12:00:00.123456Z",
			})
			p := newProjection("get_analytics", raw, ResultStatus{Outcome: OutcomeSucceeded})
			for _, budget := range []int{220, 200} {
				p = p.fitBudget("get_analytics", budget)
				text := marshalReplay(p)
				if utf8.RuneCountInString(text) > budget {
					t.Fatalf("%d: %s", budget, text)
				}
				data, ok := p.Data.(map[string]any)
				if !ok || data["analysis"] != tc.analysis || data["state"] != "no_expiry" || data["total"] != json.Number("0") {
					t.Fatalf("%d: known empty result lost: %s", budget, text)
				}
				if _, present := data[tc.key]; present || !p.DetailsLimited {
					t.Fatalf("%d: expected the shortened result without its list: %s", budget, text)
				}
				if _, present := data["computed_at"]; present != (budget == 220) {
					t.Fatalf("%d: unexpected computation time: %s", budget, text)
				}
			}
		})
	}
}
