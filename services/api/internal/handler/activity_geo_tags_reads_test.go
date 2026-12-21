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

func geoTagsReadsUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "geo-tags-read-" + uuid.NewString()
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

func geoTagsReadsActivity(t *testing.T, pool *pgxpool.Pool, account string) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.activities (user_id, sport_type, started_at)
		VALUES ($1, 'swimming', '2026-01-02T03:04:05Z') RETURNING id`, account).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func geoTagsReadsProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	var problem model.ProblemDetail
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &problem) != nil || problem.Detail != detail {
		t.Fatalf("want HTTP %d detail %q, got HTTP %d: %s", status, detail, rec.Code, rec.Body)
	}
}

func geoTagsReadsRouter(pool *pgxpool.Pool) chi.Router {
	h := &Handler{DB: &database.DB{Pool: pool}}
	r := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	r.Use(enforcer.Middleware)
	r.Get("/api/v1/activities/{id}/geo-tags", h.GetGeoTags)
	enforcer.Freeze()
	return r
}

func geoTagsReadsRequest(ctx context.Context, id, account string, scopes ...string) *http.Request {
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if len(scopes) != 0 {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, scopes)
	}
	return httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/geo-tags", nil).WithContext(ctx)
}

func seedGeoTagsReads(t *testing.T, pool *pgxpool.Pool, activity, unreadable string) []map[string]any {
	t.Helper()
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO public.activity_geo_tags
		(id, activity_id, category, name, osm_type, osm_id, dist_m, created_at)
		VALUES ($2, $1, 'sample', 'Synthetic tag', 'W', 7, 42, '2026-01-02T03:04:05Z')`,
		activity, second); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO public.activity_geo_tags
		(id, activity_id, category, name, osm_type, osm_id, lat, lng, ele, duration_min, created_at,
		map_type, map_point_lat, map_point_lon, map_bbox_west, map_bbox_south, map_bbox_east,
		map_bbox_north, length_m, ele_m, map_section, source, admin_level)
		VALUES ($2, $1, 'sample', 'Synthetic tag', 'N', 7, 0, 3.25, 0, 0, '2026-01-02T03:04:05Z',
		'section', 0, 3.25, -1.5, 0, 3.25, 4.5, 10.5, 0,
		ST_GeomFromText('LINESTRING(1.123456789 2.25,3.25 4.5)', 4326), 'boundary', 0)`,
		activity, first); err != nil {
		t.Fatal(err)
	}
	// A NULL timestamp is allowed in stored rows but fails the existing
	// non-null timestamp scan after the successful parent check.
	if _, err := pool.Exec(t.Context(), `INSERT INTO public.activity_geo_tags
		(activity_id, category, name, created_at) VALUES ($1, 'sample', 'Synthetic tag', NULL)`, unreadable); err != nil {
		t.Fatal(err)
	}
	return []map[string]any{
		{
			"id": first, "activity_id": activity, "category": "sample", "name": "Synthetic tag",
			"osm_type": "N", "osm_id": 7.0, "lat": 0.0, "lng": 3.25, "ele": 0.0,
			"duration_min": 0.0, "created_at": "2026-01-02T03:04:05Z", "map_type": "section",
			"map_point_lat": 0.0, "map_point_lon": 3.25, "map_bbox_west": -1.5, "map_bbox_south": 0.0,
			"map_bbox_east": 3.25, "map_bbox_north": 4.5, "length_m": 10.5, "ele_m": 0.0,
			"map_section": `{"type":"LineString","coordinates":[[1.123456789,2.25],[3.25,4.5]]}`,
			"source":      "boundary", "admin_level": 0.0,
		},
		{
			"id": second, "activity_id": activity, "category": "sample", "name": "Synthetic tag",
			"osm_type": "W", "osm_id": 7.0, "dist_m": 42.0, "created_at": "2026-01-02T03:04:05Z",
		},
	}
}

func TestActivityGeoTagsReads_Contract(t *testing.T) {
	fixture := testdb.Open(t)
	account, other := geoTagsReadsUser(t, fixture), geoTagsReadsUser(t, fixture)
	own, empty := geoTagsReadsActivity(t, fixture, account), geoTagsReadsActivity(t, fixture, account)
	foreign, unreadable := geoTagsReadsActivity(t, fixture, other), geoTagsReadsActivity(t, fixture, account)
	want := seedGeoTagsReads(t, fixture, own, unreadable)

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
			router := geoTagsReadsRouter(mode.pool)
			do := func(id, owner string, scopes ...string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, geoTagsReadsRequest(t.Context(), id, owner, scopes...))
				return rec
			}
			assertPopulated := func(rec *httptest.ResponseRecorder) {
				t.Helper()
				var got []map[string]any
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
					t.Fatalf("want HTTP 200 with stored geo tags, got HTTP %d: %s", rec.Code, rec.Body)
				}
				for _, tag := range got {
					raw, _ := tag["created_at"].(string)
					createdAt, err := time.Parse(time.RFC3339, raw)
					if err != nil {
						t.Fatalf("invalid created_at %q: %v", raw, err)
					}
					tag["created_at"] = createdAt.UTC().Format(time.RFC3339Nano)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("stored geo tags = %#v, want %#v", got, want)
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
				geoTagsReadsProblem(t, do(id, account), http.StatusNotFound, "activity not found")
			}
			geoTagsReadsProblem(t, do("urn:uuid:"+own, account), http.StatusInternalServerError, "failed to load activity")
			geoTagsReadsProblem(t, do(unreadable, account), http.StatusInternalServerError, "failed to get geo tags")
			assertPopulated(do(own, account))
		})
	}

	var role, boundAccount string
	if err := requestPool.QueryRow(t.Context(),
		`SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &boundAccount); err != nil || role != readonly || boundAccount != "" {
		t.Fatalf("pool binding = %q/%q (%v), want readonly and unset account", role, boundAccount, err)
	}
}

func TestActivityGeoTagsReads_RequiresIdentityAndID(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.GetGeoTags(rec, geoTagsReadsRequest(t.Context(), "", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want HTTP 401 before ID lookup, got %d: %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.GetGeoTags(rec, geoTagsReadsRequest(t.Context(), "", uuid.NewString()))
	geoTagsReadsProblem(t, rec, http.StatusBadRequest, "missing activity ID")
}
