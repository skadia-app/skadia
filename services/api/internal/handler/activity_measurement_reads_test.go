package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

func measurementReadsUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "measurement-test-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (username,email,registration_source) VALUES ($1,$2,'test') RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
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

func measurementReadsActivity(t *testing.T, pool *pgxpool.Pool, account string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO activities (user_id,sport_type,started_at) VALUES ($1,'cycling','2026-01-02T03:04:05Z') RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func measurementReadsRouter(pool *pgxpool.Pool) chi.Router {
	h := &Handler{DB: &database.DB{Pool: pool}}
	r := chi.NewRouter()
	r.Get("/activities/{id}/hr-data", h.HandleGetActivityHrData)
	r.Get("/activities/{id}/intervals", h.GetActivityIntervals)
	return r
}

func measurementReadsRequest(ctx context.Context, id, key, query, account string) *http.Request {
	ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	return httptest.NewRequest(http.MethodGet, "/activities/"+id+"/"+key+query, nil).WithContext(ctx)
}

func measurementReadsProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Detail != detail {
		t.Fatalf("HTTP %d: %s; want %d/%q", rec.Code, rec.Body, status, detail)
	}
}

func measurementReadsRows(t *testing.T, rec *httptest.ResponseRecorder, key string) []map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", rec.Code, rec.Body)
	}
	var rows []map[string]any
	if key == "hr-data" {
		var envelope map[string][]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || len(envelope) != 1 {
			t.Fatalf("invalid envelope: %s (%v)", rec.Body, err)
		}
		rows = envelope["hr_data"]
	} else if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if rows == nil {
		t.Fatalf("expected non-null array: %s", rec.Body)
	}
	for _, row := range rows {
		for _, field := range []string{"timestamp", "start_time", "end_time"} {
			if stamp, ok := row[field].(string); ok {
				parsed, err := time.Parse(time.RFC3339Nano, stamp)
				if err != nil {
					t.Fatal(err)
				}
				row[field] = parsed.UTC().Format(time.RFC3339Nano)
			}
		}
	}
	return rows
}

func TestActivityMeasurementReads_StoredResponses(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := measurementReadsUser(t, fixture), measurementReadsUser(t, fixture)
	own, empty := measurementReadsActivity(t, fixture, a), measurementReadsActivity(t, fixture, a)
	foreign, foreignEmpty := measurementReadsActivity(t, fixture, b), measurementReadsActivity(t, fixture, b)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stamp := func(i int) string { return base.Add(time.Duration(i) * time.Second).Format(time.RFC3339) }
	for _, item := range []struct {
		id    string
		count int
	}{{own, 501}, {foreign, 1}} {
		if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_hr_data (activity_id,timestamp,fractional_timestamp,filtered_bpm,event_timestamp)
   SELECT $1,$3::timestamptz+i*interval '1 second',CASE WHEN i=1 THEN 0.25 END,
    CASE WHEN i=1 THEN ARRAY[120,121]::smallint[] END,CASE WHEN i=1 THEN ARRAY[0.5,1.5]::double precision[] END
   FROM generate_series($2::integer,1,-1) i`, item.id, item.count, base); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		id    string
		count int
	}{{own, 3}, {foreign, 1}} {
		if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_intervals (activity_id,segment_num,start_time,end_time,duration_s,avg_power_w,avg_heart_rate,avg_speed_ms,avg_cadence,intensity)
   SELECT $1,i,$3::timestamptz+i*interval '1 second',$3::timestamptz+(i+1)*interval '1 second',1,
    CASE WHEN i=1 THEN 210 END,CASE WHEN i=1 THEN 140 END,CASE WHEN i=1 THEN 7.5 END,CASE WHEN i=1 THEN 85 END,'work'
   FROM generate_series($2::integer,1,-1) i`, item.id, item.count, base); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture login may switch roles, but starts without an account in the
	// readonly role. Only the account-bound transaction can read these rows.
	cfg := fixture.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	requestPool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(requestPool.Close)
	for _, mode := range []struct {
		name string
		pool *pgxpool.Pool
	}{{"legacy login", fixture}, {"request login", requestPool}} {
		t.Run(mode.name, func(t *testing.T) {
			router := measurementReadsRouter(mode.pool)
			for _, key := range []string{"hr-data", "intervals"} {
				t.Run(key, func(t *testing.T) {
					for _, page := range []struct {
						name, query                   string
						hrCount, intervalCount, first int
					}{
						{"default", "", 100, 3, 1},
						{"offset", "?limit=1&offset=1", 1, 3, 2},
						{"maximum", "?limit=900", 500, 3, 1},
						{"invalid", "?limit=invalid&offset=-1", 100, 3, 1},
						{"zero limit", "?limit=0", 100, 3, 1},
						{"past end", "?offset=900", 0, 3, 0},
					} {
						t.Run(page.name, func(t *testing.T) {
							rec := httptest.NewRecorder()
							router.ServeHTTP(rec, measurementReadsRequest(t.Context(), own, key, page.query, a))
							rows := measurementReadsRows(t, rec, key)
							count := page.hrCount
							if key == "intervals" {
								count = page.intervalCount
							}
							if len(rows) != count {
								t.Fatalf("row count %d want %d", len(rows), count)
							}
							for i, row := range rows {
								if key == "hr-data" {
									index := page.first + i
									want := map[string]any{"timestamp": stamp(index)}
									if index == 1 {
										want["fractional_timestamp"] = 0.25
										want["filtered_bpm"] = []any{120.0, 121.0}
										want["event_timestamp"] = []any{0.5, 1.5}
									}
									if !reflect.DeepEqual(row, want) {
										t.Fatalf("row %d: %#v want %#v", i, row, want)
									}
								} else {
									if id, ok := row["id"].(string); !ok {
										t.Fatalf("missing interval ID: %#v", row)
									} else if _, err := uuid.Parse(id); err != nil {
										t.Fatal(err)
									}
									delete(row, "id")
									want := map[string]any{"activity_id": own, "segment_num": float64(i + 1), "start_time": stamp(i + 1), "end_time": stamp(i + 2), "duration_s": 1.0, "intensity": "work"}
									if i == 0 {
										want["avg_power_w"] = 210.0
										want["avg_heart_rate"] = 140.0
										want["avg_speed_ms"] = 7.5
										want["avg_cadence"] = 85.0
									}
									if !reflect.DeepEqual(row, want) {
										t.Fatalf("row %d: %#v want %#v", i, row, want)
									}
								}
							}
						})
					}
					for _, id := range []string{own, strings.ToUpper(own), strings.ReplaceAll(own, "-", ""), "{" + own + "}"} {
						t.Run("ID "+id, func(t *testing.T) {
							rec := httptest.NewRecorder()
							router.ServeHTTP(rec, measurementReadsRequest(t.Context(), id, key, "?limit=1", a))
							rows := measurementReadsRows(t, rec, key)
							if len(rows) == 0 {
								t.Fatal("missing rows for equivalent ID")
							}
							if key == "intervals" && rows[0]["activity_id"] != id {
								t.Fatalf("ID echo %v want %s", rows[0]["activity_id"], id)
							}
						})
					}
					for _, item := range []struct {
						id, account string
						count       int
					}{{empty, a, 0}, {foreignEmpty, b, 0}, {foreign, b, 1}} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, measurementReadsRequest(t.Context(), item.id, key, "", item.account))
						if rows := measurementReadsRows(t, rec, key); len(rows) != item.count {
							t.Fatalf("got %d rows want %d", len(rows), item.count)
						}
					}
					for _, id := range []string{foreign, foreignEmpty, uuid.NewString(), "not-a-uuid"} {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, measurementReadsRequest(t.Context(), id, key, "", a))
						measurementReadsProblem(t, rec, http.StatusNotFound, "activity not found")
					}
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, measurementReadsRequest(t.Context(), "urn:uuid:"+own, key, "", a))
					measurementReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
					canceled, cancel := context.WithCancel(t.Context())
					cancel()
					rec = httptest.NewRecorder()
					router.ServeHTTP(rec, measurementReadsRequest(canceled, own, key, "", a))
					measurementReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
				})
			}
		})
	}
	var role, account string
	if err := requestPool.QueryRow(t.Context(), `SELECT current_user, COALESCE(current_setting('app.current_user_id',true),'')`).Scan(&role, &account); err != nil || role != readonly || account != "" {
		t.Fatalf("pool binding %q/%q (%v)", role, account, err)
	}
}

func TestActivityMeasurementReads_MissingIdentity(t *testing.T) {
	h := &Handler{}
	for key, handle := range map[string]http.HandlerFunc{"hr-data": h.HandleGetActivityHrData, "intervals": h.GetActivityIntervals} {
		t.Run(key, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handle(rec, measurementReadsRequest(t.Context(), "", key, "", ""))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("HTTP %d want 401", rec.Code)
			}
			rec = httptest.NewRecorder()
			handle(rec, measurementReadsRequest(t.Context(), "", key, "", uuid.NewString()))
			measurementReadsProblem(t, rec, http.StatusBadRequest, "missing activity ID")
		})
	}
}

func TestActivityMeasurementReads_DeniedRequestRole(t *testing.T) {
	fixture := testdb.Open(t)
	account := measurementReadsUser(t, fixture)
	id := measurementReadsActivity(t, fixture, account)
	router := measurementReadsRouter(testdb.OpenReadonly(t))
	for _, key := range []string{"hr-data", "intervals"} {
		t.Run(key, func(t *testing.T) {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, measurementReadsRequest(t.Context(), id, key, "", account))
			measurementReadsProblem(t, rec, http.StatusInternalServerError, "failed to load activity")
		})
	}
}

// Cancel only the child read, after the parent lookup has succeeded.
type measurementReadCancellation struct{ table string }

func (trace measurementReadCancellation) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM "+trace.table) || strings.Contains(data.SQL, "FROM public."+trace.table) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	return ctx
}

func (measurementReadCancellation) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestActivityMeasurementReads_ChildErrorDetails(t *testing.T) {
	fixture := testdb.Open(t)
	account := measurementReadsUser(t, fixture)
	id := measurementReadsActivity(t, fixture, account)
	for _, tc := range []struct{ key, table, detail string }{
		{"hr-data", "activity_hr_data", "database error"},
		{"intervals", "activity_intervals", "failed to get activity intervals"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			cfg := fixture.Config()
			cfg.ConnConfig.Tracer = measurementReadCancellation{table: tc.table}
			pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			rec := httptest.NewRecorder()
			measurementReadsRouter(pool).ServeHTTP(rec, measurementReadsRequest(t.Context(), id, tc.key, "", account))
			measurementReadsProblem(t, rec, http.StatusInternalServerError, tc.detail)
		})
	}
}
