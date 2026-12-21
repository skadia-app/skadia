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

func climbsReadsUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "climbs-read-" + uuid.NewString()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM public.users WHERE id = $1", id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func climbsReadsActivity(t *testing.T, pool *pgxpool.Pool, account string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.activities (user_id, sport_type, started_at)
		VALUES ($1, 'cycling', '2026-01-02T03:04:05Z') RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func climbsReadsRouter(pool *pgxpool.Pool) chi.Router {
	h := &Handler{DB: &database.DB{Pool: pool}}
	r := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	r.Use(enforcer.Middleware)
	r.Get("/api/v1/activities/{id}/climbs", h.GetActivityClimbs)
	enforcer.Freeze()
	return r
}

func climbsReadsRequest(ctx context.Context, id, account string, scopes ...string) *http.Request {
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if len(scopes) != 0 {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, scopes)
	}
	return httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/climbs", nil).WithContext(ctx)
}

func climbsReadsProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var body model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Detail != detail {
		t.Fatalf("want HTTP %d detail %q, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}

func TestActivityClimbsReads_Contract(t *testing.T) {
	fixture := testdb.Open(t)
	account, other := climbsReadsUser(t, fixture), climbsReadsUser(t, fixture)
	own := climbsReadsActivity(t, fixture, account)
	empty := climbsReadsActivity(t, fixture, account)
	foreign := climbsReadsActivity(t, fixture, other)
	unreadable := climbsReadsActivity(t, fixture, account)
	first, second := uuid.NewString(), uuid.NewString()

	if _, err := fixture.Exec(t.Context(), `INSERT INTO public.activity_climbs
		(id, activity_id, climb_number, start_distance_m, end_distance_m, length_m,
		elevation_gain_m, avg_gradient_pct, max_gradient_pct, category, sport_class)
		VALUES ($3, $1, 2, 900, 1100, 200, 21, 10.5, 14, NULL, NULL),
		($2, $1, 1, 0, 600, 600, 48, 8, 12, 'HC', 'cycling')`, own, first, second); err != nil {
		t.Fatal(err)
	}
	// The schema allows an absent measurement, but the existing response uses
	// non-null numbers. This produces a child scan error after a valid parent
	// lookup, without changing permissions or the schema.
	if _, err := fixture.Exec(t.Context(), `INSERT INTO public.activity_climbs
		(activity_id, climb_number, start_distance_m, end_distance_m, length_m,
		elevation_gain_m, avg_gradient_pct, max_gradient_pct)
		VALUES ($1, 1, NULL, 100, 100, 10, 10, 12)`, unreadable); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"id": first, "climb_number": 1.0, "start_distance_m": 0.0, "end_distance_m": 600.0, "length_m": 600.0, "elevation_gain_m": 48.0, "avg_gradient_pct": 8.0, "max_gradient_pct": 12.0, "category": "HC", "sport_class": "cycling"},
		{"id": second, "climb_number": 2.0, "start_distance_m": 900.0, "end_distance_m": 1100.0, "length_m": 200.0, "elevation_gain_m": 21.0, "avg_gradient_pct": 10.5, "max_gradient_pct": 14.0, "category": ""},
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
			router := climbsReadsRouter(mode.pool)
			do := func(id, owner string, scopes ...string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, climbsReadsRequest(t.Context(), id, owner, scopes...))
				return rec
			}
			assertPopulated := func(rec *httptest.ResponseRecorder) {
				t.Helper()
				var got []map[string]any
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("want HTTP 200 and %#v, got HTTP %d: %s", want, rec.Code, rec.Body)
				}
			}
			for _, id := range []string{own, strings.ToUpper(own), strings.ReplaceAll(own, "-", ""), "{" + own + "}"} {
				assertPopulated(do(id, account))
			}
			assertPopulated(do(own, account, middleware.ScopeActivitiesRead))
			if rec := do(own, account, middleware.ScopeActivitiesWrite); rec.Code != http.StatusForbidden {
				t.Fatalf("out-of-scope API key: want 403, got %d: %s", rec.Code, rec.Body)
			}
			for _, target := range []struct{ id, owner string }{{empty, account}, {foreign, other}} {
				if rec := do(target.id, target.owner); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
					t.Fatalf("empty response: want 200 [], got %d: %s", rec.Code, rec.Body)
				}
			}
			for _, id := range []string{foreign, uuid.NewString(), "not-a-uuid"} {
				climbsReadsProblem(t, do(id, account), http.StatusNotFound, "activity not found")
			}
			climbsReadsProblem(t, do("urn:uuid:"+own, account), http.StatusInternalServerError, "failed to load activity")
			climbsReadsProblem(t, do(unreadable, account), http.StatusInternalServerError, "failed to get activity climbs")
			assertPopulated(do(own, account))
		})
	}

	var role, boundAccount string
	if err := requestPool.QueryRow(t.Context(),
		`SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &boundAccount); err != nil || role != readonly || boundAccount != "" {
		t.Fatalf("pool binding = %q/%q (%v), want readonly and unset account", role, boundAccount, err)
	}
}

func TestActivityClimbsReads_RequiresIdentityAndID(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.GetActivityClimbs(rec, climbsReadsRequest(t.Context(), "", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want HTTP 401 before ID lookup, got %d: %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.GetActivityClimbs(rec, climbsReadsRequest(t.Context(), "", uuid.NewString()))
	climbsReadsProblem(t, rec, http.StatusBadRequest, "missing activity ID")
}
