package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProjectionKeepsShortResults(t *testing.T) {
	in := `{"status":"ok","id":"a1"}`
	if got := marshalReplay(newProjection("other", in, ResultStatus{}).fitBudget("other", replayResultMaxRunes).Data); got != `{"id":"a1","status":"ok"}` {
		t.Fatalf("projection changed a short result: %s", got)
	}
}

func TestReplayProjectionShortensListsFromTheEnd(t *testing.T) {
	items := make([]map[string]any, 200)
	for i := range items {
		items[i] = map[string]any{
			"activity_id": fmt.Sprintf("44444444-4444-4444-8444-%012d", i+1),
			"title":       strings.Repeat("Morning ride ", 4),
			"distance_km": 42.3,
		}
	}
	raw, _ := json.Marshal(map[string]any{"activities": items, "count": len(items)})
	got := marshalReplay(newProjection("other", string(raw), ResultStatus{}).fitBudget("other", replayResultMaxRunes).Data)
	if n := utf8.RuneCountInString(got); n > replayResultMaxRunes {
		t.Fatalf("condensed result has %d runes", n)
	}
	var decoded struct {
		Activities []map[string]any `json:"activities"`
		Count      int              `json:"count"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("condensed result is not valid JSON: %v\n%s", err, got)
	}
	if decoded.Count != 200 || len(decoded.Activities) < 3 {
		t.Fatalf("decoded = %+v", decoded)
	}
	if id := decoded.Activities[0]["activity_id"]; id != "44444444-4444-4444-8444-000000000001" {
		t.Fatalf("first id = %v, want it complete", id)
	}
	if len(decoded.Activities) >= 200 {
		t.Fatal("expected a bounded prefix")
	}
}

func TestReplayProjectionShortensLongStrings(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"id": "doc-1", "text": strings.Repeat("ä", 20000)})
	got := marshalReplay(newProjection("other", string(raw), ResultStatus{}).fitBudget("other", replayResultMaxRunes).Data)
	if n := utf8.RuneCountInString(got); n > replayResultMaxRunes {
		t.Fatalf("condensed result has %d runes", n)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded["id"] != "doc-1" {
		t.Fatalf("decoded = %v, err %v", decoded, err)
	}
}

func TestReplayProjectionKeepsWideObjectsValid(t *testing.T) {
	wide := map[string]any{}
	for i := range 400 {
		wide[fmt.Sprintf("field_%03d", i)] = strings.Repeat("x", 60)
	}
	raw, _ := json.Marshal(wide)
	got := marshalReplay(newProjection("other", string(raw), ResultStatus{}).fitBudget("other", replayResultMaxRunes).Data)
	if n := utf8.RuneCountInString(got); n > replayResultMaxRunes {
		t.Fatalf("condensed result has %d runes", n)
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("condensed result is not valid JSON: %s", got)
	}
}

func TestReplayProjectionTruncatesPlainText(t *testing.T) {
	got := marshalReplay(newProjection("other", strings.Repeat("Error: something ", 1000), ResultStatus{}).fitBudget("other", replayResultMaxRunes))
	if n := utf8.RuneCountInString(got); n > replayResultMaxRunes {
		t.Fatalf("condensed text has %d runes", n)
	}
}

func TestBuildConversationReplaysCompleteStepsOfLastTurns(t *testing.T) {
	step := func(tool, result string) []HistoryToolCall {
		return []HistoryToolCall{{Tool: tool, Args: json.RawMessage(`{"q":1}`), Result: result}}
	}
	history := []ChatHistoryMessage{
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1", ToolSteps: [][]HistoryToolCall{step("query_activities", `{"old":true}`)}},
		{Role: "user", Content: "u2"},
		{Role: "assistant", Content: "a2", ToolSteps: [][]HistoryToolCall{
			step("query_activities", `{"r":2}`),
			step("gear_list", ""),                 // no result: user question or abort
			step("get_gear_documents", `{"d":1}`), // not allowed
			{{Tool: "gear_list", Result: `{"g":1}`}, {Tool: "find_gear", Result: `{"f":1}`}},
			// One long call takes the whole step along.
			{{Tool: "gear_list", Result: `{"g":2}`}, {Tool: "preview_activity_selection", Args: json.RawMessage(`{"long":true}`), Result: `{"count":60}`}},
		}},
		{Role: "user", Content: "u3"},
		{Role: "assistant", Content: "a3", ToolSteps: [][]HistoryToolCall{step("aggregate_stats", `{"s":3}`)}},
	}
	allowed := func(name string, args json.RawMessage) bool {
		return name != "get_gear_documents" && !strings.Contains(string(args), "long")
	}
	msgs := buildConversation("sys", history, "now", 20, replayOptions{Turns: 2, Allowed: allowed})

	var got []string
	for _, m := range msgs {
		switch {
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			names := []string{}
			for _, c := range m.ToolCalls {
				names = append(names, c.Name+"#"+c.ID+"("+c.Args+")")
			}
			got = append(got, "calls:"+strings.Join(names, ","))
		case m.Role == "tool":
			var historical struct {
				Source   string
				Outcome  string
				Coverage string
				Data     json.RawMessage
			}
			if err := json.Unmarshal([]byte(m.Content), &historical); err != nil || historical.Source != "replay" || historical.Coverage != "unknown" || historical.Outcome != "unknown" {
				t.Fatalf("legacy result %s: %v", m.Content, err)
			}
			got = append(got, "result:"+m.ToolCallID+"="+string(historical.Data))
		default:
			got = append(got, m.Role+":"+m.Content)
		}
	}
	want := []string{
		"system:sys",
		"user:u1",
		"assistant:a1",
		"user:u2",
		`calls:query_activities#replay_3_1_1({"q":1})`,
		`result:replay_3_1_1={"r":2}`,
		"calls:gear_list#replay_3_4_1({}),find_gear#replay_3_4_2({})",
		`result:replay_3_4_1={"g":1}`,
		`result:replay_3_4_2={"f":1}`,
		"assistant:a2",
		"user:u3",
		`calls:aggregate_stats#replay_5_1_1({"q":1})`,
		`result:replay_5_1_1={"s":3}`,
		"assistant:a3",
		"user:now",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("conversation:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, m := range msgs {
		if (len(m.ToolCalls) > 0 || m.Role == "tool") && !m.IsReplay {
			t.Fatalf("replayed message not marked: %+v", m)
		}
	}
}

func TestBuildConversationWithoutReplayTurns(t *testing.T) {
	history := []ChatHistoryMessage{
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1", ToolSteps: [][]HistoryToolCall{{{Tool: "gear_list", Result: "{}"}}}},
	}
	msgs := buildConversation("sys", history, "now", 20, replayOptions{Turns: 0, Allowed: func(string, json.RawMessage) bool { return true }})
	for _, m := range msgs {
		if len(m.ToolCalls) > 0 || m.Role == "tool" {
			t.Fatalf("replayed although Turns is 0: %+v", msgs)
		}
	}
}

func TestTrimReplayToContextDropsReplayBeforeHistory(t *testing.T) {
	big := strings.Repeat("r", 3000)
	history := []ChatHistoryMessage{
		{Role: "user", Content: "u1"},
		{Role: "assistant", Content: "a1", ToolSteps: [][]HistoryToolCall{{{Tool: "gear_list", Result: big}}, {{Tool: "find_gear", Result: big}}}},
	}
	msgs := buildConversation("sys", history, "now", 20, replayOptions{Turns: 1, Allowed: func(string, json.RawMessage) bool { return true }})
	full := estimatedRequestTokens(msgs, nil, 0)
	// Room for everything but one replayed step.
	trimmed := trimReplayToContext(msgs, nil, 0, full-500)
	calls := 0
	for _, m := range trimmed {
		if len(m.ToolCalls) > 0 {
			calls++
			if m.ToolCalls[0].Name != "find_gear" {
				t.Fatalf("kept %s, want the newer step", m.ToolCalls[0].Name)
			}
		}
	}
	if calls != 1 {
		t.Fatalf("replayed steps after trim = %d, want 1", calls)
	}
	for _, want := range []string{"u1", "a1", "now"} {
		found := false
		for _, m := range trimmed {
			found = found || m.Content == want
		}
		if !found {
			t.Fatalf("history message %q dropped before the replay", want)
		}
	}
	for idx, m := range trimmed {
		if m.Role == "tool" && (idx == 0 || (trimmed[idx-1].Role != "assistant" && trimmed[idx-1].Role != "tool")) {
			t.Fatalf("orphaned tool result at %d", idx)
		}
	}
}

func TestCompressOldToolResultsIgnoresReplayedPairs(t *testing.T) {
	long := strings.Repeat("x", 1000)
	msgs := []conversationMessage{
		{Role: "system", Content: "sys"},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "replay_1_1_1", Name: "gear_list"}}, IsReplay: true},
		{Role: "tool", Content: long, ToolCallID: "replay_1_1_1", IsReplay: true},
		{Role: "user", Content: "now"},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "c1", Name: "gear_list"}}},
		{Role: "tool", Content: long, ToolCallID: "c1"},
		{Role: "assistant", ToolCalls: []pendingToolCall{{ID: "c2", Name: "gear_list"}}},
		{Role: "tool", Content: long, ToolCallID: "c2"},
	}
	compressOldToolResults(msgs)
	for _, m := range msgs {
		if m.Role == "tool" && m.Content != long {
			t.Fatalf("compressed %s although only two running-turn steps exist", m.ToolCallID)
		}
	}
}

func TestExposureReplayAllowedFollowsCatalog(t *testing.T) {
	state := &exposureState{catalog: ToolCatalog{Visible: []ToolInfo{
		{Name: "gear_list"},
		{Name: "get_gear_documents", NoReplay: true},
		{Name: "resolve_entity", ReplayCall: func(json.RawMessage) bool { return false }},
	}}}
	for name, want := range map[string]bool{"gear_list": true, "get_gear_documents": false, "resolve_entity": false, "hidden_tool": false} {
		if got := state.replayAllowed(name, json.RawMessage(`{}`)); got != want {
			t.Errorf("replayAllowed(%s) = %v, want %v", name, got, want)
		}
	}
}

// Exercise the first projection saved after context fitting and the actual
// follow-up message. A replay must never recover discarded rows.
func TestActivityCalendarReplayBudgets(t *testing.T) {
	var rows []any
	for day := 1; day <= 30; day++ {
		rows = append(rows, map[string]any{"period": fmt.Sprintf("2026-04-%02d", day), "activity_count": 1, "value": day})
	}
	for _, tc := range []struct {
		name, tool string
		data       map[string]any
	}{
		{"series", "aggregate_time_series", map[string]any{
			"metric": "count", "unit": "activities", "bucket": "day", "criteria": map[string]any{"days": 30, "sport_type": "running"},
			"effective_range": map[string]any{"from": "2026-04-01", "to": "2026-04-30"}, "data": rows}},
		{"empty intersection", "aggregate_stats", map[string]any{
			"metric": "count", "unit": "activities", "group_by": "none", "criteria": map[string]any{"days": 1, "date_to": "2026-04-29"},
			"effective_range": nil, "data": []any{map[string]any{"activity_count": 0, "value": 0}}}},
		{"comparison", "compare_periods", map[string]any{
			"criteria": map[string]any{"sport_type": "running"},
			"period1":  map[string]any{"range": "2026-04-01 - 2026-04-30", "count": 30, "avg_heart_rate": nil, "total_duration_s": 2000, "total_distance_km": 7, "total_elevation_m": 20},
			"period2":  map[string]any{"range": "2025-04-01 - 2025-04-30", "count": 0, "avg_heart_rate": nil, "total_duration_s": 0, "total_distance_km": 0, "total_elevation_m": 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, budget := range []int{1000, 500, 400, 200} {
				p := newProjection(tc.tool, marshalReplay(tc.data), ResultStatus{Outcome: OutcomeSucceeded})
				msg := conversationMessage{tool: tc.tool, Content: marshalReplay(p), projection: &p, replayIndex: 1}
				msg.reduce(budget)
				sink := &captureSink{events: []SSEEvent{{Type: EventToolResult, CallIndex: 1, Tool: tc.tool, ToolStep: 1, ResultStatus: p.ResultStatus}}}
				storeFirstProjections(sink, []conversationMessage{msg})
				steps := StoredToolSteps(StoreToolEvent(nil, sink.events[0]))
				replay := replayedSteps(1, steps, func(string, json.RawMessage) bool { return true })
				if len(replay) != 2 {
					t.Fatalf("%d: missing replay", budget)
				}
				checkCalendarProjection(t, budget, tc.data, msg.Content, replay[1].Content)
			}
		})
	}
}

func checkCalendarProjection(t *testing.T, budget int, full map[string]any, live, replay string) {
	t.Helper()
	var result toolProjection
	if json.Unmarshal([]byte(live), &result) != nil || result.Source != SourceLive || utf8.RuneCountInString(live) > budget {
		t.Fatalf("%d: invalid live result %s", budget, live)
	}
	result.Source = SourceReplay
	if replay != marshalReplay(result) || utf8.RuneCountInString(replay) > budget {
		t.Fatalf("%d: replay changed content: %s vs %s", budget, live, replay)
	}
	if result.Data == nil {
		if !result.DetailsLimited || result.Coverage != "unknown" || budget >= 500 {
			t.Errorf("%d: unexpected omission %s", budget, live)
		}
		return
	}
	want := maps.Clone(full)
	all, _ := full["data"].([]any)
	part, _ := result.Data.(map[string]any)["data"].([]any)
	if len(all) > 0 {
		if len(part) == 0 || len(part) > len(all) {
			t.Fatalf("%d: bad prefix %s", budget, live)
		}
		want["data"] = all[:len(part)]
	}
	if result.DetailsLimited != (len(part) < len(all)) || marshalReplay(want) != marshalReplay(result.Data) {
		t.Errorf("%d: lost calendar context or partial row: %s", budget, live)
	}
}
