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

func detectedLapReadAccount(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "detected-lap-read-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.users (username, email, registration_source)
        VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, `DELETE FROM public.users WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func detectedLapReadActivity(t *testing.T, pool *pgxpool.Pool, account string, startedAt time.Time) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.activities (user_id, sport_type, started_at)
        VALUES ($1, 'cycling', $2) RETURNING id`, account, startedAt).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func requireDetectedLapProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("want HTTP %d, got %d: %s", status, rec.Code, rec.Body)
	}
	if detail != "" {
		var problem model.ProblemDetail
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Detail != detail {
			t.Fatalf("want problem detail %q, got %q (decode error: %v)", detail, problem.Detail, err)
		}
	}
}

func detectedLapRouter(pool *pgxpool.Pool) chi.Router {
	r := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	r.Use(enforcer.Middleware)
	h := &Handler{DB: &database.DB{Pool: pool}}
	r.Get("/api/v1/activities/{id}/detected-laps", h.GetActivityDetectedLaps)
	enforcer.Freeze()
	return r
}

func detectedLapRequest(ctx context.Context, id, account string, apiKey bool) *http.Request {
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if apiKey {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, []string{middleware.ScopeActivitiesRead, middleware.ScopeActivitiesWrite})
	}
	return httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/detected-laps", nil).WithContext(ctx)
}

func TestDetectedLapReads_Contract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := detectedLapReadAccount(t, fixture), detectedLapReadAccount(t, fixture)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	own := detectedLapReadActivity(t, fixture, a, base)
	empty := detectedLapReadActivity(t, fixture, a, base)
	foreign := detectedLapReadActivity(t, fixture, b, base)
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_detected_laps
 (id,activity_id,lap_number,start_time,end_time,elapsed_time_s,distance_m,avg_speed_ms,avg_heart_rate,avg_power_w,avg_cadence,total_ascent_m,total_descent_m,start_lat,start_lng)
 VALUES($3,$1,2,$4,$4::timestamptz+interval '1 minute',60,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL,NULL),
 ($2,$1,1,$4,$4::timestamptz+interval '1 minute',60,0,1.5,120,0,70,0,5,45.5,12.25)`, own, first, second, base); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"id": first, "activity_id": own, "lap_number": 1.0, "start_time": base.Local().Format(time.RFC3339), "end_time": base.Add(time.Minute).Local().Format(time.RFC3339), "elapsed_time_s": 60.0, "distance_m": 0.0, "avg_speed_ms": 1.5, "avg_heart_rate": 120.0, "avg_power_w": 0.0, "avg_cadence": 70.0, "total_ascent_m": 0.0, "total_descent_m": 5.0, "start_lat": 45.5, "start_lng": 12.25},
		{"id": second, "activity_id": own, "lap_number": 2.0, "start_time": base.Local().Format(time.RFC3339), "end_time": base.Add(time.Minute).Local().Format(time.RFC3339), "elapsed_time_s": 60.0},
	}
	cfg := fixture.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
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
	}{{"bootstrap", fixture}, {"bound request", requestPool}} {
		t.Run(mode.name, func(t *testing.T) {
			router := detectedLapRouter(mode.pool)
			do := func(id, account string, apiKey bool) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, detectedLapRequest(t.Context(), id, account, apiKey))
				return rec
			}
			assertPopulated := func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				var got []map[string]any
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("want 200 %#v, got %d: %s", want, rec.Code, rec.Body)
				}
			}
			for _, id := range []string{own, strings.ToUpper(own), strings.ReplaceAll(own, "-", ""), "{" + own + "}"} {
				t.Run("uuid_"+id, func(t *testing.T) { assertPopulated(t, do(id, a, false)) })
			}
			t.Run("API key rejected", func(t *testing.T) {
				if rec := do(own, a, true); rec.Code != 403 || !strings.Contains(rec.Body.String(), "scope_not_allowed") {
					t.Fatalf("want 403 scope_not_allowed, got %d: %s", rec.Code, rec.Body)
				}
			})
			for _, pair := range []struct{ id, account string }{{empty, a}, {foreign, b}} {
				t.Run("empty_"+pair.id, func(t *testing.T) {
					rec := do(pair.id, pair.account, false)
					if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "[]" {
						t.Fatalf("want 200 [], got %d: %s", rec.Code, rec.Body)
					}
				})
			}
			for _, id := range []string{foreign, uuid.NewString()} {
				t.Run("not found_"+id, func(t *testing.T) { requireDetectedLapProblem(t, do(id, a, false), 404, "activity not found") })
			}
			for _, id := range []string{"not-a-uuid", "urn:uuid:" + own} {
				t.Run("invalid_"+id, func(t *testing.T) { requireDetectedLapProblem(t, do(id, a, false), 500, "failed to load activity") })
			}
			t.Run("A after B", func(t *testing.T) { assertPopulated(t, do(own, a, false)) })
		})
	}
	var role, account string
	if err := requestPool.QueryRow(t.Context(), `SELECT current_user,COALESCE(current_setting('app.current_user_id',true),'')`).Scan(&role, &account); err != nil || role != readonly || account != "" {
		t.Fatalf("binding %q/%q (%v)", role, account, err)
	}
	// The unrestricted wrapper remains usable by background readers.
	if laps, err := (&database.DB{Pool: fixture}).GetDetectedLaps(t.Context(), own); err != nil || len(laps) != 2 || laps[0].ID != first {
		t.Fatalf("background laps: %#v %v", laps, err)
	}
}

func TestDetectedLapReads_RequiresIdentity(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Handler{}).GetActivityDetectedLaps(rec, detectedLapRequest(t.Context(), uuid.NewString(), "", false))
	requireDetectedLapProblem(t, rec, http.StatusUnauthorized, "")
}

// Cancel only the selected real child query, not the ownership lookup or the
// request. This exercises the response to a DB read failure without changing
// application code, the test schema or database privileges.
type detectedLapQueryCancellation struct{ called bool }

func (trace *detectedLapQueryCancellation) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "FROM activity_detected_laps") {
		trace.called = true
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	return ctx
}
func (*detectedLapQueryCancellation) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestDetectedLapReads_QueryFailure(t *testing.T) {
	fixture := testdb.Open(t)
	account := detectedLapReadAccount(t, fixture)
	id := detectedLapReadActivity(t, fixture, account, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	cfg := fixture.Config()
	trace := &detectedLapQueryCancellation{}
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rec := httptest.NewRecorder()
	detectedLapRouter(pool).ServeHTTP(rec, detectedLapRequest(t.Context(), id, account, false))
	requireDetectedLapProblem(t, rec, 500, "failed to get detected laps")
	if !trace.called {
		t.Fatal("detected-laps query was not reached")
	}
}
