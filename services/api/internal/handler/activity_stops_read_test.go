package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func activityStopsTestRouter(t *testing.T, pool *pgxpool.Pool, profile string) chi.Router {
	t.Helper()
	h := &Handler{
		DB: &database.DB{Pool: pool},
		Config: &HandlerConfig{
			DeploymentProfile: profile,
			RoutingGraphPath:  filepath.Join(t.TempDir(), "graph.bin"),
		},
	}
	r := chi.NewRouter()
	r.Use(middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy()).Middleware)
	r.Get("/api/v1/activities/{id}/stops", h.GetActivityStops)
	return r
}

func activityStopsTestResponse(t *testing.T, router chi.Router, account, id string, apiKey bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if apiKey {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, []string{middleware.ScopeActivitiesRead})
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/stops", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func activityStopsTestActivity(t *testing.T, pool *pgxpool.Pool) (account, activity string) {
	t.Helper()
	name := "stops-test-" + uuid.NewString()
	if err := pool.QueryRow(t.Context(), `INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM users WHERE id = $1", account); err != nil {
			t.Error(err)
		}
	})
	if err := pool.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', '2026-01-02T03:04:05Z') RETURNING id`, account).Scan(&activity); err != nil {
		t.Fatal(err)
	}
	return account, activity
}

func seedActivityStopsTestWay(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	id := -time.Now().UnixNano()
	if _, err := pool.Exec(t.Context(), `INSERT INTO osm_ways (osm_id, highway, surface, length_m, geom)
		VALUES ($1, 'path', 'asphalt', 100,
			ST_SetSRID(ST_MakeLine(ST_MakePoint(0, 0), ST_MakePoint(0, 1)), 4326))`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(ctx, "DELETE FROM osm_ways WHERE osm_id = $1", id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func activityStopsTestRestrictedStart(t *testing.T, fixture *pgxpool.Pool) (*pgxpool.Pool, string) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	readonly := dbrole.ForDatabase(dbrole.Readonly, cfg.ConnConfig.Database)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{readonly}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, readonly
}

func activityStopsTestRows(t *testing.T, pool *pgxpool.Pool, activity string) []map[string]any {
	t.Helper()
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO activity_stops
		(id, activity_id, started_at, ended_at, duration_s, location, name, poi_type, poi_name, poi_osm_id, poi_category, confidence)
		VALUES
		($3, $1, '2026-01-02T03:06:05Z', '2026-01-02T03:06:12Z', 7, NULL, NULL, NULL, NULL, NULL, NULL, NULL),
		($2, $1, '2026-01-02T03:04:05Z', '2026-01-02T03:04:35Z', 30,
			ST_SetSRID(ST_MakePoint(-18.25, 4.5), 4326), 'Synthetic stop', 'amenity', 'Synthetic place', 17, 'rest', 'poi_matched')`,
		activity, first, second); err != nil {
		t.Fatal(err)
	}
	return []map[string]any{
		{"id": first, "started_at": "2026-01-02T03:04:05Z", "ended_at": "2026-01-02T03:04:35Z",
			"duration_s": 30.0, "lat": 4.5, "lng": -18.25, "name": "Synthetic stop", "poi_type": "amenity",
			"poi_name": "Synthetic place", "poi_osm_id": 17.0, "poi_category": "rest", "confidence": "poi_matched"},
		{"id": second, "started_at": "2026-01-02T03:06:05Z", "ended_at": "2026-01-02T03:06:12Z", "duration_s": 7.0},
	}
}

func assertActivityStopsTestRows(t *testing.T, rec *httptest.ResponseRecorder, want []map[string]any) {
	t.Helper()
	var got []map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("want HTTP 200 and a bare array, got HTTP %d: %s", rec.Code, rec.Body)
	}
	for _, row := range got {
		for _, k := range []string{"started_at", "ended_at"} {
			stamp, ok := row[k].(string)
			if !ok {
				t.Fatalf("want timestamp at %q, got %#v", k, row[k])
			}
			parsed, err := time.Parse(time.RFC3339Nano, stamp)
			if err != nil {
				t.Fatal(err)
			}
			row[k] = parsed.UTC().Format(time.RFC3339Nano)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stops = %#v, want %#v", got, want)
	}
}

func assertActivityStopsTestProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Detail != detail {
		t.Fatalf("want HTTP %d detail %q, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}

// Use the stock test login for the real full-profile geodata probe. The same
// login also starts in the existing readonly role in the second mode, so a
// child read on the unbound pool cannot satisfy the populated response.
func TestActivityStopsRead_FullProfile(t *testing.T) {
	fixture := testdb.Open(t)
	account, own := activityStopsTestActivity(t, fixture)
	_, foreign := activityStopsTestActivity(t, fixture)
	var empty string
	if err := fixture.QueryRow(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', '2026-01-03T03:04:05Z') RETURNING id`, account).Scan(&empty); err != nil {
		t.Fatal(err)
	}
	osmID := seedActivityStopsTestWay(t, fixture)
	want := activityStopsTestRows(t, fixture, own)
	restricted, readonly := activityStopsTestRestrictedStart(t, fixture)
	for _, mode := range []struct {
		name string
		pool *pgxpool.Pool
	}{{"stock_login", fixture}, {"readonly_start", restricted}} {
		t.Run(mode.name, func(t *testing.T) {
			var visible bool
			if err := mode.pool.QueryRow(t.Context(), `SELECT EXISTS
				(SELECT FROM osm_ways WHERE osm_id = $1 AND highway IS NOT NULL)`, osmID).Scan(&visible); err != nil || !visible {
				t.Fatalf("existing login could not read the OSM fixture: %v", err)
			}
			router := activityStopsTestRouter(t, mode.pool, "full")
			for _, id := range []string{own, strings.ToUpper(own), strings.ReplaceAll(own, "-", ""), "{" + own + "}"} {
				assertActivityStopsTestRows(t, activityStopsTestResponse(t, router, account, id, false), want)
			}
			assertActivityStopsTestRows(t, activityStopsTestResponse(t, router, account, empty, false), []map[string]any{})
			for _, id := range []string{foreign, uuid.NewString(), "not-a-uuid"} {
				assertActivityStopsTestProblem(t, activityStopsTestResponse(t, router, account, id, false), http.StatusNotFound, "activity not found")
			}
			assertActivityStopsTestProblem(t, activityStopsTestResponse(t, router, account, "urn:uuid:"+own, false), http.StatusInternalServerError, "failed to load activity")
		})
	}
	var role, bound string
	if err := restricted.QueryRow(t.Context(), `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &bound); err != nil || role != readonly || bound != "" {
		t.Fatalf("pool binding = %q/%q (%v), want readonly and unset account", role, bound, err)
	}
}

func TestActivityStopsRead_GateOrder(t *testing.T) {
	for _, profile := range []string{"core", "full"} {
		t.Run(profile, func(t *testing.T) {
			router := activityStopsTestRouter(t, nil, profile)
			rec := activityStopsTestResponse(t, router, "", "not-a-uuid", false)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated HTTP %d, want 401: %s", rec.Code, rec.Body)
			}
			rec = activityStopsTestResponse(t, router, uuid.NewString(), "not-a-uuid", false)
			var problem model.ProblemDetail
			if rec.Code != http.StatusServiceUnavailable || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Code != "feature_unavailable" {
				t.Fatalf("want HTTP 503 feature_unavailable before activity lookup, got HTTP %d: %s", rec.Code, rec.Body)
			}
			rec = activityStopsTestResponse(t, router, uuid.NewString(), uuid.NewString(), true)
			var denial map[string]string
			if rec.Code != http.StatusForbidden || json.Unmarshal(rec.Body.Bytes(), &denial) != nil || denial["error"] != "scope_not_allowed" {
				t.Fatalf("want HTTP 403 scope_not_allowed, got HTTP %d: %s", rec.Code, rec.Body)
			}
		})
	}
}
