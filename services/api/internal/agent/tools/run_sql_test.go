package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRunSQLToolSchemaValid(t *testing.T) {
	reg := NewRegistry()
	reg.Register(RunSQLTool())
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("ValidateSchemas: %v", err)
	}
	if !offers(reg.Catalog(agent.ToolCatalogRequest{SQLEnabled: true}, defaultRights(), nil), "run_sql") {
		t.Fatal("run_sql is not offered")
	}
}

func TestRunSQLRequiresSQLAgent(t *testing.T) {
	_, err := executeRunSQL(context.Background(), &Deps{}, "user-1", json.RawMessage(`{"sql":"SELECT 1"}`))
	if err == nil {
		t.Fatal("executeRunSQL returned nil error, want SQLAgent error")
	}
}

func TestRunSQLRowLimits(t *testing.T) {
	deps := &Deps{SQLAgent: agent.NewSQLAgent(openRunSQLTestDB(t))}
	for _, tc := range []struct {
		query string
		count int
		more  bool
	}{
		{"SELECT 1 WHERE false", 0, false},
		{"SELECT generate_series(1, 99) AS n", 99, false},
		{"SELECT generate_series(1, 100) AS n", 100, false},
		{"SELECT generate_series(1, 101) AS n", 100, true},
		{"SELECT generate_series(1, 101) AS n LIMIT 100", 100, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			args, _ := json.Marshal(map[string]string{"sql": tc.query})
			got, err := executeRunSQL(t.Context(), deps, uuid.NewString(), args)
			if err != nil {
				t.Fatal(err)
			}
			result := got.(map[string]any)
			rows := result["rows"].([]map[string]any)
			if rows == nil || len(rows) != tc.count || result["count"] != tc.count ||
				result["visible_count"] != tc.count || result["has_more"] != tc.more {
				t.Fatalf("got rows=%d, count=%v, visible_count=%v, has_more=%v",
					len(rows), result["count"], result["visible_count"], result["has_more"])
			}
		})
	}
}

func TestRunSQLArgumentErrors(t *testing.T) {
	tool := RunSQLTool()
	reg := NewRegistry()
	reg.Register(tool)
	gateway := NewGateway(reg, &Deps{Access: grantedAccess()})
	for _, input := range []string{`{}`, `{"sql":null}`, `{"sql":123}`, `{"sql":`, `{"sql":"SELECT 1","extra":3}`} {
		args := json.RawMessage(input)
		_, err := gateway.Read(t.Context(), ReadRequest{UserID: uuid.NewString(), ToolName: tool.Name, Args: args})
		for _, failure := range []error{ValidateToolArgs(tool, args), err} {
			if code, _, counts := agent.SQLDiagnostic(failure); code != "sql_arguments" || !counts {
				t.Fatalf("%s: wrong argument failure %v (%s)", input, failure, code)
			}
		}
	}
}

func TestRunSQLAuditUsesNormalizedInput(t *testing.T) {
	args := json.RawMessage(`{"sql":"SELECT duration_s FROM activities"}`)
	normalized := json.RawMessage(`{"sql":"SELECT elapsed_time_s FROM activities"}`)
	want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("SELECT elapsed_time_s FROM activities")))
	raw, tables := runSQLAuditArgs(args)
	if len(tables) != 1 || tables[0] != "activities" || !strings.Contains(string(raw), want) ||
		agent.SQLInputHash(args) != want || agent.SQLInputHash(normalized) != want || !agent.SQLHasTables(args) {
		t.Fatalf("audit and execution metadata disagree: %s, %v", raw, tables)
	}
	for _, missing := range []string{`{}`, `{"sql":`, `{"sql":123}`, `{"sql":"  "}`} {
		if got := agent.SQLInputHash(json.RawMessage(missing)); got != "" {
			t.Errorf("missing SQL returned a hash: %q", got)
		}
	}
	if agent.SQLHasTables(json.RawMessage(`{"sql":"WITH x AS (SELECT 1) SELECT * FROM x"}`)) {
		t.Fatal("constant CTE classified as a database read")
	}
}

func TestRunSQLValidatorFailure(t *testing.T) {
	ctx := context.Background()
	db := openRunSQLTestDB(t)
	sqlAgent := agent.NewSQLAgent(db)

	_, err := executeRunSQL(ctx, &Deps{SQLAgent: sqlAgent}, "00000000-0000-0000-0000-000000000123", json.RawMessage(`{"sql":"SELECT * FROM users"}`))
	if err == nil {
		t.Fatal("executeRunSQL returned nil error, want validator failure")
	}
}

func newRunSQLTestRuntime(t *testing.T) (*AgentToolRuntime, string) {
	t.Helper()
	ctx := context.Background()
	db := openRunSQLTestDB(t)
	userID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "run-sql-audit-"+userID[:8], "run-sql-audit-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })
	reg := NewRegistry()
	reg.Register(RunSQLTool())
	runtime := NewAgentToolRuntime(NewGateway(reg, &Deps{
		DB:       db,
		SQLAgent: agent.NewSQLAgent(db),
		Audit:    agent.NewAuditWriter(db),
		Access:   grantedAccess(),
	}))
	return runtime, userID
}

func TestRunSQLRuntimeRejectsNonJSONRowsBeforeAuditCompletion(t *testing.T) {
	runtime, userID := newRunSQLTestRuntime(t)
	for _, value := range []string{"'NaN'::float8", "'Infinity'::float4", "'-Infinity'::float8", "'10000-01-01'::timestamp"} {
		t.Run(value, func(t *testing.T) {
			args, _ := json.Marshal(map[string]string{"sql": "SELECT " + value + " AS sample, 'private' AS other"})
			req := agent.ToolRuntimeRequest{
				UserID: userID, SessionID: uuid.NewString(), ToolCallID: uuid.NewString(),
				ToolName: "run_sql", Args: args,
			}
			result, err := runtime.Execute(t.Context(), req, nil)
			if !errors.Is(err, errSQLResultEncoding) || result.Result != nil || result.Summary != "" {
				t.Fatalf("non-JSON result = %+v, err = %v", result, err)
			}
			if _, _, deterministic := agent.SQLDiagnostic(err); deterministic {
				t.Fatal("result encoding error consumed a SQL retry")
			}
			var status, detail string
			err = runtime.Deps.DB.Pool.QueryRow(t.Context(), `
				SELECT result_status, result_detail::text FROM agent_audit_log
				WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3
			`, req.UserID, req.SessionID, req.ToolCallID).Scan(&status, &detail)
			if err != nil || status != "error" || !strings.Contains(detail, "execution_failed") || strings.Contains(detail, "private") {
				t.Fatalf("audit = %s %s, err = %v", status, detail, err)
			}
		})
	}
}

func TestRunSQLRuntimeAuditsSensitiveReadWithoutResultRows(t *testing.T) {
	ctx := t.Context()
	runtime, userID := newRunSQLTestRuntime(t)
	db := runtime.Deps.DB

	result, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{
		UserID:     userID,
		SessionID:  "00000000-0000-0000-0000-000000000456",
		MessageID:  "msg-1",
		ToolCallID: "call-sql-audit",
		ToolName:   "run_sql",
		Args:       json.RawMessage(`{"sql":"SELECT count(*) AS total FROM activities"}`),
	}, nil)
	if err != nil {
		t.Fatalf("runtime Execute run_sql: %v", err)
	}
	if result.Result == nil {
		t.Fatal("runtime Execute returned nil result")
	}

	var toolName, status, argsText, detailText string
	err = db.Pool.QueryRow(ctx, `
		SELECT tool_name, result_status, args::text, COALESCE(result_detail::text, '')
		FROM agent_audit_log
		WHERE user_id = $1 AND tool_call_id = $2
	`, userID, "call-sql-audit").Scan(&toolName, &status, &argsText, &detailText)
	if err != nil {
		t.Fatalf("select audit row: %v", err)
	}
	if toolName != "run_sql" || status != "executed" {
		t.Fatalf("audit tool/status = %s/%s, want run_sql/executed", toolName, status)
	}
	for _, forbidden := range []string{"SELECT count(*)", `"rows"`, `"total"`} {
		if strings.Contains(argsText, forbidden) || strings.Contains(detailText, forbidden) {
			t.Fatalf("audit leaked %q in args=%s detail=%s", forbidden, argsText, detailText)
		}
	}
	for _, required := range []string{"sql_hash", "activities", "row_count"} {
		if !strings.Contains(argsText+detailText, required) {
			t.Fatalf("audit missing %q in args=%s detail=%s", required, argsText, detailText)
		}
	}
}

func TestRunSQLStopsAtClosedArea(t *testing.T) {
	runtime, userID := newRunSQLTestRuntime(t)
	access := &changingAccess{settings: defaultSettings()}
	access.revoke(agent.ScopeHealth, agent.ScopePhotos)
	runtime.Deps.Access = access.load
	run := func(t *testing.T, callID, sql string) (agent.ToolRuntimeResult, string, map[string]any, error) {
		t.Helper()
		args, _ := json.Marshal(map[string]string{"sql": sql})
		sessionID := uuid.NewString()
		result, err := runtime.Execute(t.Context(), agent.ToolRuntimeRequest{UserID: userID, SessionID: sessionID, ToolCallID: callID, ToolName: "run_sql", Args: args}, nil)
		var status string
		var detail map[string]any
		if scanErr := runtime.Deps.DB.Pool.QueryRow(t.Context(), `
			SELECT result_status, result_detail FROM agent_audit_log
			WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3`, userID, sessionID, callID).Scan(&status, &detail); scanErr != nil {
			t.Fatal(scanErr)
		}
		return result, status, detail, err
	}
	result, status, detail, err := run(t, "closed", `SELECT count(*) FROM activity_photos p, health_sleep h, activities a`)
	denied, ok := errors.AsType[*agent.AccessDeniedError](err)
	if !ok || !slices.Equal(denied.Areas, []agent.ReadScope{agent.ScopeHealth, agent.ScopePhotos}) || result.Outcome != agent.OutcomeBlocked || result.Result != nil {
		t.Errorf("query on closed areas = %+v, %v", result, err)
	}
	if blocked := fmt.Sprint(detail["blocked_areas"]); status != "error" || blocked != "[health photos]" {
		t.Errorf("audit = %s %v", status, detail)
	}
	if _, status, detail, err := run(t, "open", `SELECT count(*) FROM activities`); err != nil || status != "executed" || detail["blocked_areas"] != nil {
		t.Errorf("query on an open area: %v, audit %s %v", err, status, detail)
	}
	for i, sql := range []string{`SET app.sql_agent_areas = 'health'`, `SELECT set_config('app.sql_agent_areas', 'health', true)`} {
		if _, status, _, err := run(t, fmt.Sprint("setting-", i), sql); err == nil || status != "error" {
			t.Errorf("%s: %v, audit %s", sql, err, status)
		}
	}
}

func TestRunSQLAuditDetailDoesNotPersistRawErrorText(t *testing.T) {
	raw := runSQLAuditDetail([]string{"activities"}, 0, fmt.Errorf("invalid input syntax for type uuid: \"secret-literal\""))

	if strings.Contains(string(raw), "secret-literal") || strings.Contains(string(raw), "invalid input syntax") {
		t.Fatalf("audit detail leaked raw DB error text: %s", raw)
	}
	if !strings.Contains(string(raw), `"status":"error"`) {
		t.Fatalf("audit detail missing error status: %s", raw)
	}
}

func openRunSQLTestDB(t *testing.T) *database.DB {
	t.Helper()
	ctx := context.Background()
	dsn := testdb.RequireSafeDSN(t)
	roDSN := testdb.ReadonlyDSN(t)
	db, err := database.New(ctx, dsn)
	if err != nil {
		t.Fatalf("database.New: %v", err)
	}
	t.Cleanup(db.Close)
	if err := db.OpenReadonly(ctx, roDSN); err != nil {
		t.Fatalf("OpenReadonly: %v", err)
	}
	return db
}
