package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
)

func TestFreeQueryPages(t *testing.T) {
	runtime, user := newRunSQLTestRuntime(t)
	outside := storedAccess(t, user, "sql")
	query := func(access agent.AccessRef, sql string) agent.ToolRuntimeResult {
		t.Helper()
		args, _ := json.Marshal(map[string]string{"sql": sql})
		out, _ := runtime.Read(t.Context(), ReadRequest{Access: access, UserID: user, SessionID: uuid.NewString(), ToolCallID: "query", ToolName: "run_sql", Args: args})
		return out.Result
	}
	for _, tc := range []struct {
		sql   string
		count int
		more  bool
	}{
		{"SELECT repeat('a', CASE WHEN n = 2 THEN 17000000 ELSE 1 END) AS label FROM generate_series(1,2) n", 1, true},
		{"SELECT generate_series(1,2000) AS n", 2000, false},
		{"SELECT generate_series(1,2001) AS n", 2000, true},
		{"SELECT repeat('ä', 190000) AS label FROM generate_series(1,4)", 2, true},
		{"SELECT repeat('<', 40000) AS label FROM generate_series(1,4)", 1, true},
		{"SELECT repeat('a', CASE WHEN n > 2000 THEN 17000000 ELSE 1 END) AS label FROM generate_series(1,2001) n", 2000, true},
		{"SELECT repeat('a', CASE WHEN n > 2 THEN 17000000 ELSE 210000 END) AS label FROM generate_series(1,3) n", 1, true},
	} {
		got := query(outside, tc.sql)
		var page struct {
			Count   int
			Visible int  `json:"visible_count"`
			More    bool `json:"has_more"`
			Rows    []json.RawMessage
		}
		if got.Outcome != agent.OutcomeSucceeded || utf8.RuneCountInString(got.Summary) > 400000 || json.Unmarshal([]byte(got.Summary), &page) != nil || page.Count != tc.count || page.Visible != tc.count || len(page.Rows) != tc.count || page.More != tc.more {
			t.Errorf("%s: %.120s, count=%d, visible=%d, length=%d, more=%t", tc.sql, got.Summary, page.Count, page.Visible, len(page.Rows), page.More)
		}
	}
	for _, access := range []agent.AccessRef{outside, agent.Assistant()} {
		got := query(access, "SELECT repeat('private', 2500000) AS hidden")
		if got.Outcome != agent.OutcomeFailed || !strings.Contains(got.Summary, "16 MiB") || strings.Contains(got.Summary, "private") {
			t.Errorf("driver limit: %.100s", got.Summary)
		}
		if got := query(access, "SELECT 1 AS n"); got.Outcome != agent.OutcomeSucceeded {
			t.Errorf("after limit: %s", got.Summary)
		}
	}
	if got := query(agent.Assistant(), "SELECT repeat('a', CASE WHEN n = 101 THEN 17000000 ELSE 1 END) AS label FROM generate_series(1,101) n"); got.Outcome != agent.OutcomeSucceeded || !strings.Contains(got.Summary, `"count":100`) || !strings.Contains(got.Summary, `"has_more":true`) {
		t.Errorf("assistant lookahead: %.120s", got.Summary)
	}

	empty := query(outside, "SELECT '' AS label")
	room := 400000 - utf8.RuneCountInString(empty.Summary)
	exact := query(outside, fmt.Sprintf("SELECT repeat('ä', %d) AS label", room))
	if exact.Outcome != agent.OutcomeSucceeded || utf8.RuneCountInString(exact.Summary) != 400000 {
		t.Errorf("at limit: %.120s", exact.Summary)
	}
	over := query(outside, fmt.Sprintf("SELECT repeat('ä', %d) AS label", room+1))
	if over.Outcome != agent.OutcomeFailed || !strings.Contains(over.Summary, "column 1") {
		t.Errorf("over limit: %.120s", over.Summary)
	}
	many := query(outside, "SELECT repeat('a', 450000) AS first_value, repeat('b', 500000) AS second_value")
	if many.Outcome != agent.OutcomeFailed || !strings.Contains(many.Summary, "column 1") || !strings.Contains(many.Summary, "column 2") {
		t.Errorf("multiple large columns: %.160s", many.Summary)
	}
	const wide = "SELECT 1 AS n, repeat('private', 60000) AS hidden"
	if got := query(outside, wide); got.Outcome != agent.OutcomeFailed || !strings.Contains(got.Summary, "column 2") || strings.Contains(got.Summary, "private") || strings.Contains(got.Summary, "hidden") {
		t.Errorf("first row: %.150s", got.Summary)
	}
	if got := query(agent.Assistant(), wide); got.Outcome != agent.OutcomeSucceeded {
		t.Errorf("assistant: %.150s", got.Summary)
	}
}

func TestReaderLimitOutsideFreeQueries(t *testing.T) {
	runtime, user := newRunSQLTestRuntime(t)
	tool := countedRead("large_read", new(int))
	tool.ExecuteRead = func(ctx context.Context, deps *Deps, userID string, _ json.RawMessage) (any, error) {
		return queryRowsForUser(ctx, deps, userID, "SELECT repeat('x', 17000000) AS label")
	}
	runtime.Registry.Register(tool)
	got, err := runtime.Read(t.Context(), ReadRequest{UserID: user, Access: agent.Assistant(), ToolName: tool.Name, Args: json.RawMessage(`{}`)})
	if err == nil || got.Result.Outcome != agent.OutcomeFailed || !strings.Contains(got.Result.Summary, "16 MiB") {
		t.Errorf("reader error: %.120s, %v", got.Result.Summary, err)
	}
}
