package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Query tracing observes the real handler without replacing its database reads.
// Only SQL text is recorded; connection credentials and arguments are not kept.
type effectiveRequestStreamReads struct {
	view, raw, snapshots   int
	viewOutsideTransaction bool
}

type effectiveRequestTrace struct {
	mu    sync.Mutex
	reads effectiveRequestStreamReads
}

func (q *effectiveRequestTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(data.SQL)
	q.mu.Lock()
	defer q.mu.Unlock()
	if strings.HasPrefix(sql, "begin isolation level repeatable read read only") {
		q.reads.snapshots++
	}
	if strings.Contains(sql, "public.skadia_activity_detail_stream") {
		q.reads.view++
		q.reads.viewOutsideTransaction = q.reads.viewOutsideTransaction || conn.PgConn().TxStatus() != 'T'
	}
	if strings.Contains(sql, "activity_streams") {
		q.reads.raw++
	}
	return ctx
}

func (*effectiveRequestTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *effectiveRequestTrace) check(t *testing.T, want effectiveRequestStreamReads) {
	t.Helper()
	q.mu.Lock()
	got := q.reads
	q.reads = effectiveRequestStreamReads{}
	q.mu.Unlock()
	if got.view != want.view || got.raw != want.raw || got.viewOutsideTransaction ||
		(want.snapshots > 0 && got.snapshots != want.snapshots) {
		t.Fatalf("stream reads and snapshots = %+v, want %+v", got, want)
	}
}

type effectiveRequestPoolState struct {
	role, account, activity string
	pid                     int32
}

func readEffectiveRequestPoolState(t *testing.T, pool *pgxpool.Pool) effectiveRequestPoolState {
	t.Helper()
	var state effectiveRequestPoolState
	err := pool.QueryRow(t.Context(), `SELECT current_user,
		COALESCE(current_setting('app.current_user_id', true), ''),
		COALESCE(current_setting('skadia.activity_detail_id', true), ''),
		pg_backend_pid()`).Scan(&state.role, &state.account, &state.activity, &state.pid)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func effectiveRequestExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func effectiveRequestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "effective-detail-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (username,email,registration_source)
		VALUES ($1,$2,'test') RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id=$1", id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func effectiveRequestActivity(t *testing.T, pool *pgxpool.Pool, account string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO activities
		(user_id,sport_type,started_at,ended_at,is_indoor)
		VALUES ($1,'running','2026-01-02T03:04:05Z','2026-01-02T03:05:05Z',true) RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func effectiveRequestModes(t *testing.T, fixture *pgxpool.Pool, run func(*testing.T, chi.Router, *effectiveRequestTrace, func(*testing.T))) {
	t.Helper()
	for _, readonlyStart := range []bool{false, true} {
		name := "bootstrap"
		if readonlyStart {
			name = "readonly-start"
		}
		t.Run(name, func(t *testing.T) {
			cfg := fixture.Config()
			cfg.MaxConns = 1
			cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
			trace := &effectiveRequestTrace{}
			cfg.ConnConfig.Tracer = trace
			readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
			if readonlyStart {
				cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
					_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
					return err
				}
			}
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			h := &Handler{DB: &database.DB{Pool: pool}}
			router := chi.NewRouter()
			router.Get("/api/v1/activities/{id}/laps", h.GetLaps)
			router.Get("/api/v1/activities/{id}/splits", h.GetSplits)
			router.Get("/api/v1/activities/{id}/segment-laps", h.HandleGetActivitySegmentLaps)
			baseline := readEffectiveRequestPoolState(t, pool)
			wantRole := cfg.ConnConfig.User
			if readonlyStart {
				wantRole = readonly
			}
			if baseline.role != wantRole || baseline.account != "" || baseline.activity != "" {
				t.Fatalf("initial pool state = %+v, want role %q and unset bindings", baseline, wantRole)
			}
			run(t, router, trace, func(t *testing.T) {
				t.Helper()
				if got := readEffectiveRequestPoolState(t, pool); got != baseline {
					t.Fatalf("reused connection state = %+v, want %+v", got, baseline)
				}
			})
		})
	}
}

func effectiveRequestGET(t *testing.T, router chi.Router, trace *effectiveRequestTrace, account, id, route string) *httptest.ResponseRecorder {
	t.Helper()
	// Isolate each request even when the previous assertion called Fatal
	// and its subtest could not consume the trace.
	trace.mu.Lock()
	trace.reads = effectiveRequestStreamReads{}
	trace.mu.Unlock()
	ctx := context.WithValue(t.Context(), middleware.UserIDKey, account)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/"+route, nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func effectiveRequestJSON(t *testing.T, rec *httptest.ResponseRecorder, want any, header string) {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Header().Get("X-Derived-Fields") != header ||
		(header == "" && len(rec.Header().Values("X-Derived-Fields")) != 0) {
		t.Fatalf("HTTP %d derived=%q, want 200/%q: %s", rec.Code, rec.Header().Get("X-Derived-Fields"), header, rec.Body)
	}
	var got any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	normalizeEffectiveRequestTimes(t, got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

// pgx can represent a timestamptz in the process timezone even when the
// session timezone is UTC. Compare the exact instants without accepting a
// malformed timestamp or relaxing any other part of the JSON comparison.
func normalizeEffectiveRequestTimes(t *testing.T, value any) {
	t.Helper()
	switch value := value.(type) {
	case []any:
		for _, row := range value {
			normalizeEffectiveRequestTimes(t, row)
		}
	case map[string]any:
		for key, field := range value {
			if key != "start_time" && key != "end_time" {
				normalizeEffectiveRequestTimes(t, field)
				continue
			}
			raw, ok := field.(string)
			if !ok {
				t.Fatalf("%s is not a timestamp string: %#v", key, field)
			}
			stamp, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil {
				t.Fatalf("%s is not an RFC3339 timestamp: %v", key, err)
			}
			value[key] = stamp.UTC().Format(time.RFC3339Nano)
		}
	}
}

func effectiveRequestStoredRows(t *testing.T, pool *pgxpool.Pool, id string) map[string]any {
	t.Helper()
	lap1, lap2, split1, split2, summary1, summary2, segment := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	effectiveRequestExec(t, pool, `INSERT INTO activity_laps
		(id,activity_id,message_index,start_time,end_time,total_elapsed_time_s,total_timer_time_s,total_moving_time_s,total_distance_m,avg_heart_rate,start_lat)
		VALUES ($3,$1,2,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
		($2,$1,1,'2026-01-02T03:04:05Z','2026-01-02T03:05:05Z',60,55,17,0,120,0)`, id, lap1, lap2)
	effectiveRequestExec(t, pool, `INSERT INTO activity_splits
		(id,activity_id,message_index,split_type,start_time,end_time,total_elapsed_time_s,total_timer_time_s,total_moving_time_s,total_distance_m,start_lat,climbing_grade)
		VALUES ($3,$1,2,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
		($2,$1,1,'interval_active','2026-01-02T03:04:05Z','2026-01-02T03:05:05Z',60,55,17,0,0,'6a')`, id, split1, split2)
	effectiveRequestExec(t, pool, `INSERT INTO activity_split_summaries
		(id,activity_id,message_index,split_type,num_splits,total_moving_time_s,total_distance_m)
		VALUES ($3,$1,2,NULL,NULL,NULL,NULL),($2,$1,1,'interval_active',1,17,0)`, id, summary1, summary2)
	effectiveRequestExec(t, pool, `INSERT INTO activity_segment_laps
		(id,activity_id,message_index,start_time,total_elapsed_time_s,total_distance_m,name)
		VALUES ($2,$1,3,'2026-01-02T03:04:05Z',60,180,'Synthetic interval')`, id, segment)
	return map[string]any{
		"laps": []any{
			map[string]any{"id": lap1, "lap_index": 1.0, "start_time": "2026-01-02T03:04:05Z", "end_time": "2026-01-02T03:05:05Z", "elapsed_time_s": 60.0, "timer_time_s": 55.0, "moving_time_s": 17.0, "distance_m": 0.0, "avg_heart_rate": 120.0, "start_lat": 0.0},
			map[string]any{"id": lap2, "lap_index": 2.0}},
		"splits": map[string]any{
			"splits": []any{
				map[string]any{"id": split1, "split_index": 1.0, "split_type": "interval_active", "start_time": "2026-01-02T03:04:05Z", "end_time": "2026-01-02T03:05:05Z", "elapsed_time_s": 60.0, "timer_time_s": 55.0, "moving_time_s": 17.0, "distance_m": 0.0, "start_lat": 0.0, "climbing_grade": "6a"},
				map[string]any{"id": split2, "split_index": 2.0}},
			"summaries": []any{
				map[string]any{"id": summary1, "summary_index": 1.0, "split_type": "interval_active", "num_splits": 1.0, "moving_time_s": 17.0, "distance_m": 0.0},
				map[string]any{"id": summary2, "summary_index": 2.0}}},
		"segment-laps": map[string]any{"segment_laps": []any{map[string]any{"ID": segment, "MessageIndex": 3.0}}},
	}
}

func TestEffectiveRequestReads_FileContract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := effectiveRequestUser(t, fixture), effectiveRequestUser(t, fixture)
	own, foreign, empty := effectiveRequestActivity(t, fixture, a), effectiveRequestActivity(t, fixture, b), effectiveRequestActivity(t, fixture, a)
	wantA, wantB := effectiveRequestStoredRows(t, fixture, own), effectiveRequestStoredRows(t, fixture, foreign)
	emptyBodies := map[string]any{"laps": []any{}, "splits": map[string]any{"splits": []any{}, "summaries": []any{}}, "segment-laps": map[string]any{"segment_laps": []any{}}}
	effectiveRequestModes(t, fixture, func(t *testing.T, router chi.Router, trace *effectiveRequestTrace, checkPool func(*testing.T)) {
		for _, route := range []string{"laps", "splits", "segment-laps"} {
			t.Run(route, func(t *testing.T) {
				for _, tc := range []struct {
					account, id string
					want        any
				}{
					{a, own, wantA[route]},
					{a, strings.ToUpper(own), wantA[route]},
					{a, strings.ReplaceAll(own, "-", ""), wantA[route]},
					{a, "{" + own + "}", wantA[route]},
					{b, foreign, wantB[route]},
					{a, empty, emptyBodies[route]},
				} {
					effectiveRequestJSON(t, effectiveRequestGET(t, router, trace, tc.account, tc.id, route), tc.want, "")
					trace.check(t, effectiveRequestStreamReads{snapshots: 1})
					checkPool(t)
				}
				for _, tc := range []struct{ account, id string }{{a, foreign}, {b, own}, {a, uuid.NewString()}, {a, "invalid-id"}} {
					rec := effectiveRequestGET(t, router, trace, tc.account, tc.id, route)
					effectiveRequestProblem(t, rec, http.StatusNotFound, "activity not found")
					trace.check(t, effectiveRequestStreamReads{})
					checkPool(t)
				}
				effectiveRequestProblem(t, effectiveRequestGET(t, router, trace, a, "urn:uuid:"+own, route), http.StatusInternalServerError, "failed to load activity")
				trace.check(t, effectiveRequestStreamReads{})
				checkPool(t)
			})
		}
	})
}

func TestEffectiveRequestReads_SegmentPagination(t *testing.T) {
	fixture := testdb.Open(t)
	account := effectiveRequestUser(t, fixture)
	id := effectiveRequestActivity(t, fixture, account)
	want := make([]any, 103)
	for i := 102; i >= 0; i-- {
		rowID := uuid.NewString()
		effectiveRequestExec(t, fixture, `INSERT INTO activity_segment_laps (id,activity_id,message_index) VALUES ($1,$2,$3)`, rowID, id, i)
		want[i] = map[string]any{"ID": rowID, "MessageIndex": float64(i)}
	}
	effectiveRequestModes(t, fixture, func(t *testing.T, router chi.Router, trace *effectiveRequestTrace, checkPool func(*testing.T)) {
		for _, tc := range []struct {
			query         string
			offset, limit int
		}{
			{"", 0, 50}, {"?limit=999", 0, 100}, {"?limit=2&offset=49", 49, 2},
			{"?limit=invalid&offset=-1", 0, 50}, {"?limit=0", 0, 50}, {"?offset=103", 103, 0},
		} {
			t.Run(tc.query, func(t *testing.T) {
				effectiveRequestJSON(t, effectiveRequestGET(t, router, trace, account, id, "segment-laps"+tc.query), map[string]any{"segment_laps": want[tc.offset : tc.offset+tc.limit]}, "")
				trace.check(t, effectiveRequestStreamReads{snapshots: 1})
				checkPool(t)
			})
		}
	})
}

func TestEffectiveRequestReads_MovingTimeAndPauses(t *testing.T) {
	fixture := testdb.Open(t)
	account, other := effectiveRequestUser(t, fixture), effectiveRequestUser(t, fixture)
	id := effectiveRequestActivity(t, fixture, account)
	otherID := effectiveRequestActivity(t, fixture, other)
	wantOther := effectiveRequestStoredRows(t, fixture, otherID)
	want := effectiveRequestStoredRows(t, fixture, id)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_streams (activity_id,time,speed_ms,distance_m)
		SELECT $1,'2026-01-02T03:04:05Z'::timestamptz+n*interval '1 second',3,n*3 FROM generate_series(0,60) n`, id)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_events (activity_id,timestamp,event,event_type)
		VALUES ($1,'2026-01-02T03:04:25Z',0,1),($1,'2026-01-02T03:04:35Z',0,0)`, id)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_value_decisions (activity_id,user_id,metric,source,origin)
		VALUES ($1,$2,'moving_time','recording','user')`, id, account)
	// Two splits tile the 60-second activity. Without an end time, the
	// second split still ends after its stored elapsed duration.
	second := uuid.NewString()
	effectiveRequestExec(t, fixture, `UPDATE activity_splits
		SET end_time='2026-01-02T03:04:35Z', total_elapsed_time_s=30, total_timer_time_s=25
		WHERE activity_id=$1 AND message_index=1`, id)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_splits
		(id,activity_id,message_index,split_type,start_time,total_elapsed_time_s,total_moving_time_s)
		VALUES ($2,$1,3,'interval_active','2026-01-02T03:04:35Z',30,17)`, id, second)
	effectiveRequestExec(t, fixture, `UPDATE activity_split_summaries SET num_splits=2
		WHERE activity_id=$1 AND message_index=1`, id)

	// The pause lies within the first split. The row without a start is
	// unchanged, and the summary adds the moving times of the two splits.
	want["laps"].([]any)[0].(map[string]any)["moving_time_s"] = 50.0
	splits := want["splits"].(map[string]any)
	rows := splits["splits"].([]any)
	first := rows[0].(map[string]any)
	first["end_time"] = "2026-01-02T03:04:35Z"
	first["elapsed_time_s"], first["timer_time_s"], first["moving_time_s"] = 30.0, 25.0, 20.0
	splits["splits"] = append(rows, map[string]any{
		"id": second, "split_index": 3.0, "split_type": "interval_active",
		"start_time": "2026-01-02T03:04:35Z", "elapsed_time_s": 30.0, "moving_time_s": 30.0,
	})
	summary := splits["summaries"].([]any)[0].(map[string]any)
	summary["moving_time_s"], summary["num_splits"] = 50.0, 2.0
	effectiveRequestModes(t, fixture, func(t *testing.T, router chi.Router, trace *effectiveRequestTrace, checkPool func(*testing.T)) {
		for _, route := range []string{"laps", "splits", "segment-laps"} {
			t.Run(route, func(t *testing.T) {
				header := "moving_time_s"
				if route == "segment-laps" {
					header = ""
				}
				for _, activityID := range []string{id, "{" + id + "}"} {
					effectiveRequestJSON(t, effectiveRequestGET(t, router, trace, account, activityID, route), want[route], header)
					trace.check(t, effectiveRequestStreamReads{view: 1, snapshots: 1})
					checkPool(t)
				}

				// Reuse the same connection after the stream read. Rejected
				// requests do not read streams or leave either binding set.
				effectiveRequestProblem(t, effectiveRequestGET(t, router, trace, other, id, route), http.StatusNotFound, "activity not found")
				trace.check(t, effectiveRequestStreamReads{})
				checkPool(t)
				effectiveRequestProblem(t, effectiveRequestGET(t, router, trace, "", id, route), http.StatusUnauthorized, "no user ID in context")
				trace.check(t, effectiveRequestStreamReads{})
				checkPool(t)
				effectiveRequestJSON(t, effectiveRequestGET(t, router, trace, other, otherID, route), wantOther[route], "")
				trace.check(t, effectiveRequestStreamReads{snapshots: 1})
				checkPool(t)
			})
		}
	})
}

func effectiveRequestProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Detail != detail ||
		len(rec.Header().Values("X-Derived-Fields")) != 0 {
		t.Fatalf("want HTTP %d detail %q without derived header, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}
