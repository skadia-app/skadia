package agent

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// callSink numbers events independently of the provider's pairing key.
// Confirmations and audit reservations still use the original ID.
type callSink struct {
	SSESink
	index int
}

func (s callSink) Send(e SSEEvent) error {
	e.CallIndex = s.index
	return s.SSESink.Send(e)
}

type toolTurn struct {
	sqlFailures int
	failedSQL   string
	limit       int
	index       int
}

func (a *Agent) executeToolCall(ctx context.Context, req ChatRequest, call pendingToolCall, step int, sink SSESink, exposure *exposureState, trust *WriteTrustTurn, turn *toolTurn, overLimit bool) (conversationMessage, string, error) {
	turn.index++
	sink = callSink{sink, turn.index}
	args := json.RawMessage(call.Args)
	if strings.TrimSpace(string(args)) == "" {
		args = json.RawMessage(`{}`)
	}
	allowed := exposure.allowedNames()
	loaded := slices.Contains(allowed, call.Name)
	replay := json.Valid(args) && exposure.replayAllowed(call.Name, args)
	event := SSEEvent{ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name, ToolStep: step}
	if replay {
		event.ModelArgs = args
	}
	if loaded || overLimit {
		start := event
		start.Type = EventToolCall
		if call.Name == "dry_run_rule" {
			start.Args = PublicRulePreviewArgs(args)
		} else if json.Valid(args) {
			start.Args = model.WithoutRouteKeys(a.publicToolCallArgs(call.Name, args))
		}
		if err := sink.Send(start); err != nil {
			return conversationMessage{}, "", err
		}
	}
	var result ToolRuntimeResult
	var err error
	var skipSQL string
	if call.Name == "run_sql" && loaded && !overLimit {
		if turn.sqlFailures >= 2 {
			skipSQL = "sql_limit"
		} else if turn.failedSQL != "" && SQLInputHash(args) == turn.failedSQL {
			turn.sqlFailures++
			skipSQL = "sql_repeat"
		}
	}
	switch {
	case overLimit:
		result = skippedResult("per_step_limit", notExecutedToolResult)
	case skipSQL == "sql_limit":
		result = skippedResult(skipSQL, "SQL is paused for this message. Use a dedicated tool.")
	case skipSQL == "sql_repeat":
		result = skippedResult(skipSQL, "Repeated invalid query skipped. Use a dedicated tool.")
	case !loaded:
		result = skippedResult("unavailable", exposure.notLoadedMessage(call.Name))
	default:
		result, err = a.tools.Execute(ctx, ToolRuntimeRequest{
			UserID: req.UserID, SessionID: req.SessionID, MessageID: req.MessageID,
			ToolCallID: call.ID, ToolName: call.Name, Args: args,
			AllowedTools: allowed, EnforceTools: true, IsAdmin: req.IsAdmin,
			ChoiceStep: exposure.choosing, WriteTrust: trust,
		}, sink)
		// Foreign content is independent of success, visibility and replay.
		if !result.NoForeignText {
			trust.MarkForeignContent(ctx)
		}
		if result.AskUser {
			if result.Question == "" {
				result.Question = "Should I create the missing item first?"
			}
			return conversationMessage{}, "", sink.Send(SSEEvent{
				Type: EventUserQuestion, ID: req.MessageID, ToolCallID: call.ID, Tool: call.Name,
				Code: result.QuestionCode, Params: result.QuestionParams, Question: result.Question,
			})
		}
	}
	if ctx.Err() != nil {
		return conversationMessage{}, "", ctx.Err()
	}
	if err != nil {
		slog.Warn("agent tool execution failed", "tool", call.Name, "error", err)
		// The core finishes its results. A runtime that returns a bare error
		// gets the same translation.
		if result.Outcome == "" {
			result = FailedCall(Assistant(), call.Name, err)
		}
		if call.Name == runSQLTool && result.Outcome == OutcomeFailed {
			if code, _, deterministic := SQLDiagnostic(err); deterministic {
				turn.sqlFailures++
				if code != string(ErrSQLArguments) {
					turn.failedSQL = SQLInputHash(args)
				}
			}
		}
	}
	if result.Summary == "" {
		result.Summary = marshalResult(result.Result)
	}
	info, known := exposure.catalog.lookup(call.Name)
	result.PreviewOnly = result.PreviewOnly || info.Preview || exposure.catalog.PreviewTools[call.Name]
	p := newProjection(call.Name, result.Summary, result.ResultStatus)
	seen := p.fitBudget(call.Name, turn.limit)
	card := p.resultCard(call.Name, seen)
	event.Type = EventToolResult
	event.ResultStatus = card.ResultStatus
	event.NotExecuted = overLimit || !loaded || skipSQL != ""
	event.NoForeignText = result.NoForeignText
	event.Summary = model.WithoutRouteKeys(card.cardText())
	if err := sink.Send(event); err != nil {
		return conversationMessage{}, "", err
	}
	msg := conversationMessage{
		Role: "tool", ToolCallID: call.ID, tool: call.Name,
		projection: &seen, Content: marshalReplay(seen), IsError: seen.failed(),
	}
	if replay {
		msg.replayIndex = turn.index
	}
	switch call.Name {
	case "find_gear", "resolve_entity", "get_agent_capability_manifest", "get_agent_service_status":
		msg.auxiliary = true
	case "run_sql":
		msg.auxiliary = p.Outcome == OutcomeSucceeded && !SQLHasTables(args)
		msg.read = !msg.auxiliary
	default:
		msg.read = !result.PreviewOnly && (known && !info.Write || exposure.catalog.ReadTools[call.Name])
	}
	return msg, result.Summary, nil
}

func skippedResult(reason, summary string) ToolRuntimeResult {
	return ToolRuntimeResult{Outcome: OutcomeSkipped, ReasonCode: reason, Summary: summary}
}

// Workshop entries can exceed the card budget individually. Summarize
// the page seen by the model without turning a successful call into an error.
func (p toolProjection) resultCard(tool string, seen toolProjection) toolProjection {
	if !IsWorkshopRead(tool) || seen.Outcome != OutcomeSucceeded {
		return p.fitBudget(tool, 500)
	}
	page, _ := seen.Data.(map[string]any)
	if _, ok := page["entries"].([]any); !ok {
		return seen.fitBudget(tool, 500)
	}
	summary := map[string]any{}
	for _, key := range []string{"total", "offset", "count", "next_offset", "zone", "from", "through", "revision"} {
		if v, ok := page[key]; ok {
			summary[key] = v
		}
	}
	seen.Data = summary
	return seen
}

func (p toolProjection) cardText() string {
	if p.Data == nil {
		return ""
	}
	if s, ok := p.Data.(string); ok {
		return s
	}
	return marshalReplay(p.Data)
}

func (p toolProjection) failed() bool {
	switch p.Outcome {
	case OutcomeFailed, OutcomeSkipped, OutcomeBlocked, OutcomeDeclined:
		return true
	}
	return false
}

func (m conversationMessage) usable() bool {
	p := m.projection
	if p == nil || p.Outcome != OutcomeSucceeded || p.Source != SourceLive || p.Data == nil {
		return false
	}
	if m.tool == "run_sql" {
		return usableSQL(p.Data)
	}
	switch d := p.Data.(type) {
	case map[string]any:
		if IsWorkshopRead(m.tool) && d["status"] == "result_too_large" {
			return false
		}
		if m.tool == weatherTool && weatherValuesOmitted(d) {
			return false
		}
		return len(d) > 0
	case string:
		return strings.TrimSpace(d) != ""
	case json.RawMessage:
		return false
	}
	return true
}

// A stringified row or a positive count without visible rows is not evidence.
func usableSQL(data any) bool {
	page, _ := data.(map[string]any)
	rows, ok := page["rows"].([]any)
	more, hasMore := page["has_more"].(bool)
	count, hasCount := page["count"].(json.Number)
	if !ok || !hasMore || !hasCount {
		return false
	}
	total, err := count.Int64()
	if err != nil || total < int64(len(rows)) {
		return false
	}
	switch visible := page["visible_count"].(type) {
	case int: // A projection shortened in this request.
		if visible != len(rows) {
			return false
		}
	case json.Number:
		n, err := visible.Int64()
		if err != nil || n != int64(len(rows)) {
			return false
		}
	default:
		return false
	}
	if len(rows) == 0 {
		return total == 0 && !more
	}
	for _, row := range rows {
		if _, ok := row.(map[string]any); !ok {
			return false
		}
	}
	return true
}

type readAssessment struct {
	status              string
	auxiliary, declined bool
}

// Assess only live attempts, after all reductions for this request. A
// successful card alone cannot vouch for data the model can no longer see.
func assessReads(messages []conversationMessage) readAssessment {
	var failed, usable, unclear bool
	a := readAssessment{}
	for _, msg := range messages {
		if msg.IsReplay {
			continue
		}
		a.auxiliary = a.auxiliary || msg.auxiliary || msg.IsMeta
		if !msg.read {
			continue
		}
		switch {
		case msg.projection != nil && msg.projection.failed():
			failed = true
			a.declined = a.declined || msg.projection.Outcome == OutcomeDeclined
		case msg.usable():
			usable = true
		default:
			unclear = true
		}
	}
	switch {
	case failed && usable:
		a.status = "mixed"
	case failed:
		a.status = "failed"
	case unclear:
		a.status = "unknown"
	case usable:
		a.status = "available"
	default:
		a.status = "none"
	}
	return a
}

func (m *conversationMessage) reduce(budget int) {
	if utf8.RuneCountInString(m.Content) <= budget {
		return
	}
	p := m.projection
	if p == nil {
		legacy := newProjection(m.tool, m.Content, ResultStatus{})
		p = &legacy
	}
	reduced := p.fitBudget(m.tool, budget)
	m.Content = marshalReplay(reduced)
	m.projection = &reduced
}
