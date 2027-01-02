package agent

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Card events are sent immediately. Persist replay content only after the
// next request fits its context window. A call followed by an interruption
// before that request has no replay partner.
func storeFirstProjections(sink SSESink, messages []conversationMessage) {
	recorder, ok := sink.(interface{ StoreModelResult(int, string) })
	if !ok {
		return
	}
	for i := range messages {
		m := &messages[i]
		if m.replayIndex == 0 {
			continue
		}
		first := m.projection.fitBudget(m.tool, replayResultMaxRunes)
		recorder.StoreModelResult(m.replayIndex, marshalReplay(first))
		m.replayIndex = 0
	}
}

// StoredToolCall includes internal replay fields. Never expose it directly.
type StoredToolCall struct {
	ResultStatus
	CallIndex int             `json:"call_index,omitempty"`
	ID        string          `json:"id,omitempty"`
	Tool      string          `json:"tool"`
	Args      json.RawMessage `json:"args,omitempty"`
	Result    string          `json:"result,omitempty"`
	// Step numbers the turn's steps with tool calls from 1; calls stored
	// before steps were recorded have none and are never replayed.
	Step int `json:"step,omitempty"`
	// ModelArgs and ModelResult are what the model sent and saw (result
	// condensed to at most 4096 runes). They are replayed in later turns and
	// are removed from the messages API (see clientToolCalls).
	ModelArgs   json.RawMessage `json:"model_args,omitempty"`
	ModelResult string          `json:"model_result,omitempty"`
	// NotExecuted marks a call that never reached the tool runtime (see
	// agent.SSEEvent.NotExecuted); the write-trust check skips it. Removed
	// from the messages API like the replay fields.
	NotExecuted bool `json:"not_executed,omitempty"`
	// NoForeignText says that the whole result had no third-party text. The
	// write-trust check reads it. Removed from the messages API as well.
	NoForeignText bool `json:"no_foreign_text,omitempty"`
}

// StoreToolEvent is shared by persistence and offline conversations. A
// result without its own start must never replace a completed earlier call.
func StoreToolEvent(calls []StoredToolCall, e SSEEvent) []StoredToolCall {
	if e.Type != EventToolCall && e.Type != EventToolResult {
		return calls
	}
	call := StoredToolCall{ID: e.ToolCallID, CallIndex: e.CallIndex, Tool: e.Tool, Args: slices.Clone(e.Args), Step: e.ToolStep, ModelArgs: slices.Clone(e.ModelArgs)}
	if call.Tool == "dry_run_rule" {
		call.Args = PublicRulePreviewArgs(call.Args)
		call.ModelArgs = nil
		e.ModelResult = ""
	}
	if e.Type == EventToolCall {
		return append(calls, call)
	}
	call.ResultStatus = e.ResultStatus
	call.Result = sanitizePersistedToolSummary(e.Summary)
	call.ModelResult = sanitizePersistedToolSummary(e.ModelResult)
	call.NotExecuted = e.NotExecuted
	identified := e.ToolCallID != "" || e.CallIndex != 0
	call.NoForeignText = e.NoForeignText && identified
	for i := len(calls) - 1; i >= 0; i-- {
		c := &calls[i]
		if c.CallIndex != e.CallIndex || c.Tool != e.Tool || c.ID != e.ToolCallID {
			continue
		}
		if c.Outcome != "" || c.Result != "" || c.ModelResult != "" {
			break
		}
		c.ResultStatus, c.Result, c.ModelResult = call.ResultStatus, call.Result, call.ModelResult
		c.NotExecuted = e.NotExecuted && identified
		c.NoForeignText = call.NoForeignText
		return calls
	}
	return append(calls, call)
}

// StoredToolSteps retains incomplete partners for all-or-nothing replay.
func StoredToolSteps(calls []StoredToolCall) [][]HistoryToolCall {
	byStep := map[int][]HistoryToolCall{}
	steps := []int{}
	for _, call := range calls {
		if call.Tool == "dry_run_rule" {
			call.ModelArgs = nil
			call.ModelResult = ""
		}
		if call.Step <= 0 {
			continue
		}
		if _, seen := byStep[call.Step]; !seen {
			steps = append(steps, call.Step)
		}
		byStep[call.Step] = append(byStep[call.Step], HistoryToolCall{Structured: call.Outcome != "", Tool: call.Tool, Args: call.ModelArgs, Result: call.ModelResult, NotExecuted: call.NotExecuted, NoForeignText: call.NoForeignText})
	}
	slices.Sort(steps)
	out := make([][]HistoryToolCall, 0, len(steps))
	for _, step := range steps {
		out = append(out, byStep[step])
	}
	return out
}

func sanitizePersistedToolSummary(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "Error:") {
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "sqlstate"),
			strings.Contains(lower, "pgx"),
			strings.Contains(lower, "dial tcp"),
			strings.Contains(lower, "connection refused"),
			strings.Contains(lower, "pq:"),
			strings.Contains(lower, "stack"):
			return "Error: tool execution failed"
		}
	}
	return value
}

// The views of a rule preview. An omitted view checks the conditions.
const (
	RuleViewConditions = "conditions"
	RuleViewEffects    = "effects"
)

// RuleEffectsCheck marks a result of the effects view.
const RuleEffectsCheck = "saved_rule_effects"

// RulePreviewArgs carries a raw draft only until the creation schema is checked.
type RulePreviewArgs struct {
	RuleID     string          `json:"rule_id,omitempty"`
	RuleBody   json.RawMessage `json:"rule_body,omitempty"`
	View       string          `json:"view,omitempty"`
	SampleSize int             `json:"sample_size,omitempty"`
	Limit      int             `json:"limit,omitempty"`
	Offset     int             `json:"offset,omitempty"`
	Filter     struct {
		SportType string `json:"sport_type,omitempty"`
		Since     string `json:"since,omitempty"`
		Until     string `json:"until,omitempty"`
	} `json:"filter,omitzero"`
}

// ParseRulePreviewArgs checks the selection shared by execution, cards and
// history. Defaults apply only during execution. JSON null cannot stand in
// for an omitted source, date or limit.
func ParseRulePreviewArgs(raw json.RawMessage) (RulePreviewArgs, database.ActivityRuleFilter, error) {
	var in RulePreviewArgs
	var filter database.ActivityRuleFilter
	const invalid = ToolInputError("use a valid rule selection, inclusive UTC dates and integer limits")
	if !jsontext.Value(raw).IsValid() || jsonv2.Unmarshal(raw, &in, jsonv2.RejectUnknownMembers(true)) != nil || !validPreviewMembers(raw) {
		return in, filter, invalid
	}
	if (in.RuleID == "") == (in.RuleBody == nil) || in.RuleID != "" && !model.IsCanonicalUUID(in.RuleID) {
		return in, filter, ToolInputError("exactly one rule_id UUID or rule_body is required")
	}
	if in.View != "" && in.View != RuleViewConditions && in.View != RuleViewEffects {
		return in, filter, invalid
	}
	if in.View == RuleViewEffects && (in.RuleBody != nil || in.SampleSize != 0) {
		return in, filter, ToolInputError("view effects needs a stored rule_id without rule_body or sample_size")
	}
	if in.SampleSize < 0 || in.SampleSize > 500 || in.Limit < 0 || in.Limit > 10 || in.Offset < 0 {
		return in, filter, invalid
	}
	for _, day := range []string{in.Filter.Since, in.Filter.Until} {
		if day != "" && len(day) != len(time.DateOnly) {
			return in, filter, invalid
		}
	}
	filter, err := database.ParseActivityRuleFilter(in.Filter.Since, in.Filter.Until, in.Filter.SportType)
	if err != nil {
		return in, filter, invalid
	}
	return in, filter, nil
}

func validPreviewMembers(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for key, value := range fields {
		if string(value) == "null" || string(value) == `""` {
			return false
		}
		switch key {
		case "filter":
			if !validPreviewMembers(value) {
				return false
			}
		case "sample_size", "limit":
			if string(value) == "0" || string(value) == "-0" {
				return false
			}
		case "rule_body":
			if value[0] != '{' && string(value) != `"[draft]"` {
				return false
			}
		}
	}
	return true
}

// PublicRulePreviewArgs also protects historical cards. Only typed selection
// fields survive. A second pass over an already redacted card is harmless.
func PublicRulePreviewArgs(raw json.RawMessage) json.RawMessage {
	in, _, err := ParseRulePreviewArgs(raw)
	if err != nil {
		return json.RawMessage(`{"rule_body":"[draft]"}`)
	}
	if in.RuleBody != nil {
		in.RuleBody = json.RawMessage(`"[draft]"`)
	}
	out, _ := json.Marshal(in)
	return out
}
