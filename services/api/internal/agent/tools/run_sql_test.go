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
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRunSQLToolSchemaValid(t *testing.T) {
	reg := NewRegistry()
	reg.Register(RunSQLTool())
	if err := reg.ValidateSchemas(); err != nil {
		t.Fatalf("ValidateSchemas: %v", err)
	}
	if !offers(reg.Catalog(agent.ToolCatalogRequest{Access: agent.Assistant(), SQLEnabled: true}, defaultRights(), nil), "run_sql") {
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
		_, err := gateway.Read(t.Context(), ReadRequest{Access: agent.Assistant(), UserID: uuid.NewString(), ToolName: tool.Name, Args: args})
		for _, failure := range []error{ValidateToolArgs(tool, args), err} {
			if code, _, counts := agent.SQLDiagnostic(failure); code != "sql_arguments" || !counts {
				t.Fatalf("%s: wrong argument failure %v (%s)", input, failure, code)
			}
		}
	}
}

// A corrected column is a new query, so the attempt after a failure still runs.
func TestRunSQLAuditUsesNormalizedInput(t *testing.T) {
	hash := func(sql string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(sql))) }
	for supplied, run := range map[string]string{
		"SELECT duration_s FROM activities":            "SELECT duration_s FROM activities",
		"SELECT elapsed_time_s FROM activities":        "SELECT elapsed_time_s FROM activities",
		"SELECT ROUND(distance_m, 1) FROM activities":  "SELECT ROUND((distance_m)::numeric, 1) FROM activities",
		"SELECT EXTRACT(YEAR FROM x) FROM activities ": "SELECT EXTRACT(YEAR FROM x) FROM activities ",
	} {
		args, _ := json.Marshal(map[string]string{"sql": supplied})
		raw, tables := runSQLAuditArgs(args)
		if !slices.Equal(tables, []string{"activities"}) || !strings.Contains(string(raw), hash(run)) ||
			agent.SQLInputHash(args) != hash(run) || !agent.SQLHasTables(args) {
			t.Errorf("%s: audit and execution metadata disagree: %s, %v", supplied, raw, tables)
		}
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
	db, userID := strictEnvelopeDB(t)
	if err := db.OpenReadonly(t.Context(), testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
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

// auditedQuery is what a query leaves behind besides its result.
type auditedQuery struct {
	status string
	tables []string
	rows   int
}

// runQuery sends a query through the whole tool and reads its audit entry.
func runQuery(t *testing.T, runtime *AgentToolRuntime, userID, sql string) (agent.ToolRuntimeResult, auditedQuery, error) {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"sql": sql})
	req := agent.ToolRuntimeRequest{UserID: userID, SessionID: uuid.NewString(), ToolCallID: "query", ToolName: "run_sql", Args: args}
	result, runErr := runtime.Execute(t.Context(), req, nil)
	var audit auditedQuery
	var detail struct {
		Tables   []string `json:"tables"`
		RowCount int      `json:"row_count"`
	}
	if err := runtime.Deps.DB.Pool.QueryRow(dbaccount.As(t.Context(), userID), `
		SELECT result_status, result_detail FROM agent_audit_log
		WHERE user_id = $1 AND session_id = $2 AND tool_call_id = $3`, userID, req.SessionID, req.ToolCallID).Scan(&audit.status, &detail); err != nil {
		t.Fatal(err)
	}
	audit.tables, audit.rows = detail.Tables, detail.RowCount
	return result, audit, runErr
}

// seedQuerySamples gives the user two activities with details, and another
// user one activity whose stop must never show up. It returns the activity and
// the tag that belong together.
func seedQuerySamples(t *testing.T, userID string) (ride, tag string) {
	t.Helper()
	pool := testdb.Open(t)
	_, other := executionEnvelopeTestDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	ride, tag = uuid.NewString(), uuid.NewString()
	hike, otherRide := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, sport_type, title, started_at, elapsed_time_s, moving_time_s) VALUES
		($1, $4, 'cycling', 'Ride to the copy shop', '2025-06-15 10:00Z', 5400, 5000),
		($2, $4, 'hiking', 'Lake Loop', '2026-06-15 10:00Z', 7200, 6000),
		($3, $5, 'cycling', 'Other copy shop', '2025-06-15 10:00Z', 100, 100)`, ride, hike, otherRide, userID, other)
	exec(`INSERT INTO activity_stops (activity_id, duration_s, location, started_at, ended_at)
		SELECT id, seconds, ST_SetSRID(ST_MakePoint(8, 49), 4326), now(), now()
		FROM (VALUES ($1::uuid, 900), ($1, 60), ($1, NULL), ($2, 700), ($3, 5000)) AS s(id, seconds)`, ride, hike, otherRide)
	exec(`INSERT INTO activity_intervals (activity_id, segment_num, start_time, end_time, duration_s, intensity) VALUES ($1, 1, now(), now(), 90, 'active')`, ride)
	exec(`INSERT INTO activity_photos (user_id, activity_id, original_filename, content_type, file_size_bytes, duration_s) VALUES
		($2, $1, 'a.mp4', 'video/mp4', 1, 12.5), ($2, $1, 'b.jpg', 'image/jpeg', 1, NULL)`, ride, userID)
	exec(`INSERT INTO activity_detected_laps (activity_id, lap_number, start_time, end_time, elapsed_time_s, avg_heart_rate) VALUES ($1, 1, now(), now(), 300, 140)`, ride)
	exec(`INSERT INTO activity_laps (activity_id, message_index, total_elapsed_time_s) VALUES ($1, 1, 301.5)`, ride)
	exec(`INSERT INTO activity_splits (activity_id, message_index, total_elapsed_time_s) VALUES ($1, 1, 45.5)`, ride)
	exec(`INSERT INTO activity_geo_tags (activity_id, category, name, ele, ele_m) VALUES
		($1, 'summit', 'Both', 1200, 1190), ($1, 'summit', 'Second', NULL, 900), ($1, 'summit', 'None', NULL, NULL)`, hike)
	exec(`INSERT INTO tags (id, user_id, name) VALUES ($1, $2, 'aSample')`, tag, userID)
	exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, ride, tag)
	return ride, tag
}

func TestRunSQLQueries(t *testing.T) {
	runtime, userID := newRunSQLTestRuntime(t)
	seedQuerySamples(t, userID)
	for _, tc := range []struct {
		name, sql string
		tables    []string
		want      string // rows as JSON
	}{
		{"long stops", `SELECT count(*) AS n FROM activity_stops WHERE duration_s > 600`, []string{"activity_stops"}, `[{"n":2}]`},
		{"unknown stop time", `SELECT duration_s FROM activity_stops ORDER BY duration_s DESC NULLS FIRST`, []string{"activity_stops"}, `[{"duration_s":null},{"duration_s":900},{"duration_s":700},{"duration_s":60}]`},
		{"intervals", `SELECT duration_s FROM activity_intervals`, []string{"activity_intervals"}, `[{"duration_s":90}]`},
		{"videos", `SELECT duration_s AS seconds FROM activity_photos ORDER BY 1`, []string{"activity_photos"}, `[{"seconds":12.5},{"seconds":null}]`},
		{"rounds", `SELECT d.elapsed_time_s, d.avg_heart_rate, l.total_elapsed_time_s FROM activity_detected_laps d JOIN activity_laps l ON l.activity_id = d.activity_id`,
			[]string{"activity_detected_laps", "activity_laps"}, `[{"avg_heart_rate":140,"elapsed_time_s":300,"total_elapsed_time_s":301.5}]`},
		{"splits", `SELECT total_elapsed_time_s FROM activity_splits`, []string{"activity_splits"}, `[{"total_elapsed_time_s":45.5}]`},
		{"both durations", `SELECT a.elapsed_time_s / 3600.0 = 1.5 AS hours, sum(s.duration_s) AS duration_s FROM activities a JOIN activity_stops s ON s.activity_id = a.id GROUP BY a.id ORDER BY 2 DESC`,
			[]string{"activities", "activity_stops"}, `[{"duration_s":960,"hours":true},{"duration_s":700,"hours":false}]`},
		{"years", `SELECT EXTRACT(YEAR FROM started_at)::int AS year, count(*) AS n FROM activities GROUP BY EXTRACT(YEAR FROM started_at) ORDER BY 1`,
			[]string{"activities"}, `[{"n":1,"year":2025},{"n":1,"year":2026}]`},
		{"years with alias", `WITH y AS (SELECT EXTRACT(YEAR FROM a.started_at)::int AS year FROM activities a) SELECT max(year) AS year FROM y`,
			[]string{"activities"}, `[{"year":2026}]`},
		{"names", `SELECT SUBSTRING(name FROM 2) AS rest, TRIM('a' FROM name) AS bare FROM tags`, []string{"tags"}, `[{"bare":"Sample","rest":"Sample"}]`},
		{"number series", `SELECT n FROM generate_series(1, 2) AS n`, nil, `[{"n":1},{"n":2}]`},
		{"list as source", `SELECT u FROM unnest(ARRAY[3, 4]) u`, nil, `[{"u":3},{"u":4}]`},
		{"objects as source", `SELECT e FROM jsonb_array_elements('[{"k":1}]') AS e`, nil, `[{"e":{"k":1}}]`},
		{"series with tables", `SELECT n, a.title FROM generate_series(1, 1) n, activities a JOIN activity_stops s ON s.activity_id = a.id AND s.duration_s > 800`,
			[]string{"activities", "activity_stops"}, `[{"n":1,"title":"Ride to the copy shop"}]`},
		{"title with a command word", `SELECT title FROM activities WHERE title ILIKE '%copy shop%'`, []string{"activities"}, `[{"title":"Ride to the copy shop"}]`},
		{"elevation", `SELECT ag.elevation, ag.name FROM activity_geo_tags ag ORDER BY ag.elevation DESC NULLS LAST`, []string{"activity_geo_tags"},
			`[{"elevation":1200,"name":"Both"},{"elevation":900,"name":"Second"},{"elevation":null,"name":"None"}]`},
		{"window", `SELECT title, rank() OVER (ORDER BY elapsed_time_s DESC) AS place FROM activities ORDER BY 2`, []string{"activities"},
			`[{"place":1,"title":"Lake Loop"},{"place":2,"title":"Ride to the copy shop"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, audit, err := runQuery(t, runtime, userID, tc.sql)
			if err != nil || result.Outcome != agent.OutcomeSucceeded {
				t.Fatalf("result = %+v, %v", result, err)
			}
			got, _ := json.Marshal(result.Result.(map[string]any)["rows"])
			if string(got) != tc.want {
				t.Errorf("rows = %s, want %s", got, tc.want)
			}
			var want []any
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if audit.status != "executed" || !slices.Equal(audit.tables, tc.tables) || audit.rows != len(want) {
				t.Errorf("audit = %+v, want %v with %d rows", audit, tc.tables, len(want))
			}
		})
	}
	for _, tc := range []struct{ name, sql, code string }{
		{"no such duration", `SELECT duration_s FROM activities`, "sql_field"},
		{"blocked source beside an argument", `SELECT EXTRACT(YEAR FROM created_at) FROM users`, "sql_source"},
		{"blocked source beside a series", `SELECT n FROM generate_series(1, 2) n, users`, "sql_source"},
		{"other function as source", `SELECT * FROM json_each('{}')`, "sql_source"},
		{"account comparison", `SELECT 1 AS n FROM activities a JOIN gear g ON g.user_id = a.user_id`, "sql_operation"},
		{"trailing semicolon", `SELECT 1 AS n;`, "sql_statement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, audit, err := runQuery(t, runtime, userID, tc.sql)
			code, _, counts := agent.SQLDiagnostic(err)
			if code != tc.code || !counts || result.Result != nil || audit.status != "error" || audit.rows != 0 {
				t.Errorf("result = %+v, %s counted=%t (%v), audit %+v; want %s", result, code, counts, err, audit, tc.code)
			}
		})
	}
}

// An id from one answer finds the same row in the next query.
func TestRunSQLIDsCanBeReused(t *testing.T) {
	runtime, userID := newRunSQLTestRuntime(t)
	ride, tag := seedQuerySamples(t, userID)
	read := func(sql string) string {
		t.Helper()
		result, _, err := runQuery(t, runtime, userID, sql)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		raw, _ := json.Marshal(result.Result.(map[string]any)["rows"])
		return string(raw)
	}
	if got, want := read(`SELECT activity_id AS tour, tag_id, ARRAY[tag_id, NULL] AS list FROM activity_tags`),
		`[{"list":["`+tag+`",null],"tag_id":"`+tag+`","tour":"`+ride+`"}]`; got != want {
		t.Fatalf("ids = %s, want %s", got, want)
	}
	if got := read(`SELECT title FROM activities WHERE id = '` + ride + `'`); got != `[{"title":"Ride to the copy shop"}]` {
		t.Errorf("reused id = %s", got)
	}
	for _, sql := range []string{
		`SELECT a.id, t.id FROM activities a JOIN activity_tags x ON x.activity_id = a.id JOIN tags t ON t.id = x.tag_id`,
		`SELECT id, id FROM activities WHERE false`,
	} {
		result, audit, err := runQuery(t, runtime, userID, sql)
		code, hint, counts := agent.SQLDiagnostic(err)
		if code != "sql_field" || !counts || !strings.Contains(hint, "unique name") || result.Result != nil || audit.status != "error" || audit.rows != 0 {
			t.Errorf("%s: %+v, %v, audit %+v", sql, result, err, audit)
		}
	}
}

// The words around an argument must not hide a table of a closed area, and
// the message still names the area.
func TestRunSQLClosedAreaBesideArgumentsAndFunctions(t *testing.T) {
	runtime, userID := newRunSQLTestRuntime(t)
	seedQuerySamples(t, userID)
	access := &changingAccess{settings: defaultSettings()}
	access.revoke(agent.ScopePhotos, agent.ScopeTags)
	runtime.Deps.Access = access.load
	for sql, area := range map[string]agent.ReadScope{
		`SELECT EXTRACT(YEAR FROM p.taken_at) AS y FROM activity_photos p`:                        agent.ScopePhotos,
		`SELECT TRIM('a' FROM (SELECT name FROM tags LIMIT 1)) AS n FROM activities`:              agent.ScopeTags,
		`SELECT n FROM generate_series(1, 2) n JOIN activity_photos p ON p.duration_s > n`:        agent.ScopePhotos,
		`SELECT u FROM unnest(ARRAY(SELECT duration_s FROM activity_photos)) u`:                   agent.ScopePhotos,
		`SELECT t.name FROM activity_tags x JOIN tags t ON t.id = x.tag_id WHERE t.name = 'copy'`: agent.ScopeTags,
	} {
		_, audit, err := runQuery(t, runtime, userID, sql)
		if denied, ok := errors.AsType[*agent.AccessDeniedError](err); !ok || !slices.Equal(denied.Areas, []agent.ReadScope{area}) || audit.status != "error" {
			t.Errorf("%s: %v, audit %+v; want closed area %s", sql, err, audit, area)
		}
	}
	if result, _, err := runQuery(t, runtime, userID, `SELECT EXTRACT(YEAR FROM started_at)::int AS y FROM activities ORDER BY 1 LIMIT 1`); err != nil {
		t.Errorf("open area: %+v, %v", result, err)
	}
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
			if !errors.Is(err, agent.ErrSQLResultEncoding) || result.Result != nil || result.Summary != "The query failed." {
				t.Fatalf("non-JSON result = %+v, err = %v", result, err)
			}
			if _, _, deterministic := agent.SQLDiagnostic(err); deterministic {
				t.Fatal("result encoding error consumed a SQL retry")
			}
			var status, detail string
			err = runtime.Deps.DB.Pool.QueryRow(dbaccount.As(t.Context(), userID), `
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
	err = db.Pool.QueryRow(dbaccount.As(ctx, userID), `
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
		if scanErr := runtime.Deps.DB.Pool.QueryRow(dbaccount.As(t.Context(), userID), `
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
