package agent

import (
	"fmt"
	"strings"
	"testing"
)

// A tool that cannot read because the installation has no read-only database
// access tells the model so in fixed words: no setting name, and the hint
// that a retry does not help.
func TestExecuteToolCallReportsMissingReadAccess(t *testing.T) {
	a := &Agent{tools: registryClassifyingRuntime{
		own: map[string]bool{"query_activities": true},
		err: fmt.Errorf("query activities: %w", ReaderUnavailableError{}),
	}}
	exposure := &exposureState{loaded: []string{"query_activities"}}
	sink := &captureSink{}
	msg, summary, err := a.executeToolCall(t.Context(), ChatRequest{UserID: "u1", SessionID: "s1", MessageID: "m1"},
		pendingToolCall{ID: "c1", Name: "query_activities", Args: `{}`}, 1, sink, exposure, nil, &toolTurn{limit: 1000}, false)
	if err != nil {
		t.Fatalf("executeToolCall: %v", err)
	}
	if summary != readerUnavailableMessage(Assistant()) {
		t.Fatalf("summary = %q, want the fixed sentence %q", summary, readerUnavailableMessage(Assistant()))
	}
	if !strings.Contains(msg.Content, "read access") || strings.Contains(msg.Content, "READONLY_DATABASE_URL") {
		t.Fatalf("model content = %q, want the sentence without the setting name", msg.Content)
	}
	if msg.projection == nil || msg.projection.Outcome != OutcomeBlocked || !msg.IsError {
		t.Fatalf("projection = %+v, want a blocked call", msg.projection)
	}
}

func TestExecuteSQLWithoutReaderIsUnavailable(t *testing.T) {
	_, _, err := (&SQLAgent{}).ExecuteSQL(t.Context(), "SELECT 1", "u1", nil, 10)
	if _, ok := err.(ReaderUnavailableError); !ok {
		t.Fatalf("ExecuteSQL without a reader = %v, want ReaderUnavailableError", err)
	}
}
