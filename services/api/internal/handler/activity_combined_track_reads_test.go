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

func combinedTrackReadAccount(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	name := "combined-track-read-" + uuid.NewString()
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

func combinedTrackReadActivity(t *testing.T, pool *pgxpool.Pool, account string, startedAt time.Time) string {
	t.Helper()
	var id string
	if err := pool.QueryRow(t.Context(), `INSERT INTO public.activities (user_id, sport_type, started_at)
        VALUES ($1, 'cycling', $2) RETURNING id`, account, startedAt).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func requireCombinedTrackProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, detail string) {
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

func combinedTrackRouter(pool *pgxpool.Pool) chi.Router {
	r := chi.NewRouter()
	enforcer := middleware.NewAPIScopeEnforcer(r, middleware.DefaultAPIScopePolicy())
	r.Use(enforcer.Middleware)
	h := &Handler{DB: &database.DB{Pool: pool}}
	r.Get("/api/v1/activities/{id}/combined-track", h.GetCombinedTrack)
	enforcer.Freeze()
	return r
}

func combinedTrackRequest(ctx context.Context, id, account string, scopes ...string) *http.Request {
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	if len(scopes) > 0 {
		ctx = context.WithValue(ctx, middleware.AuthMethodKey, "api_key")
		ctx = context.WithValue(ctx, middleware.APIKeyScopesKey, scopes)
	}
	return httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/combined-track", nil).WithContext(ctx)
}

func TestCombinedTrackReads_Contract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := combinedTrackReadAccount(t, fixture), combinedTrackReadAccount(t, fixture)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	parent := combinedTrackReadActivity(t, fixture, a, base)
	empty := combinedTrackReadActivity(t, fixture, a, base)
	foreign := combinedTrackReadActivity(t, fixture, b, base)
	ordinary := combinedTrackReadActivity(t, fixture, a, base)
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET sport_type='multisport' WHERE id=ANY($1::uuid[])`, []string{parent, empty, foreign}); err != nil {
		t.Fatal(err)
	}
	children := make([]string, 5)
	for i := 4; i >= 0; i-- {
		children[i] = combinedTrackReadActivity(t, fixture, a, base.Add(time.Duration(i)*time.Minute))
		if _, err := fixture.Exec(t.Context(), `UPDATE activities SET parent_id=$1,title=CASE WHEN $3::integer=3 THEN NULL ELSE 'raw title' END,title_auto='automatic title' WHERE id=$2`, parent, children[i], i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET sub_type='road' WHERE id=$1`, children[0]); err != nil {
		t.Fatal(err)
	}
	// An inconsistent cross-account child must never be exposed.
	foreignChild := combinedTrackReadActivity(t, fixture, b, base.Add(30*time.Second))
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET parent_id=$1 WHERE id=$2`, parent, foreignChild); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{children[0], children[3], foreignChild} {
		if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_tracks(activity_id,track_full,track_public)
   VALUES($1,ST_GeomFromText('LINESTRING(12.123456789 45.987654321,13.987654321 46.123456789)',4326),ST_GeomFromText('MULTILINESTRING((1 2,3 4))',4326))`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_tracks(activity_id,track_full) VALUES($1,NULL),($2,ST_GeomFromText('LINESTRING EMPTY',4326))`, children[2], children[4]); err != nil {
		t.Fatal(err)
	}
	feature := func(i int, title string, coordinates []any) map[string]any {
		subType := ""
		if i == 0 {
			subType = "road"
		}
		return map[string]any{"type": "Feature", "geometry": map[string]any{"type": "LineString", "coordinates": coordinates}, "properties": map[string]any{"activity_id": children[i], "sport_type": "cycling", "sub_type": subType, "title": title, "child_index": float64(i)}}
	}
	coords := []any{[]any{12.123456789, 45.987654321}, []any{13.987654321, 46.123456789}}
	want := map[string]any{"type": "FeatureCollection", "features": []any{feature(0, "raw title", coords), feature(3, "", coords), feature(4, "raw title", []any{})}}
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
			router := combinedTrackRouter(mode.pool)
			do := func(id, account string, scopes ...string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, combinedTrackRequest(t.Context(), id, account, scopes...))
				return rec
			}
			assertPopulated := func(t *testing.T, rec *httptest.ResponseRecorder) {
				t.Helper()
				var got map[string]any
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("want 200 %#v, got %d: %s", want, rec.Code, rec.Body)
				}
			}
			for _, id := range []string{parent, strings.ToUpper(parent), strings.ReplaceAll(parent, "-", ""), "{" + parent + "}"} {
				t.Run("uuid_"+id, func(t *testing.T) { assertPopulated(t, do(id, a)) })
			}
			t.Run("read API key", func(t *testing.T) { assertPopulated(t, do(parent, a, middleware.ScopeActivitiesRead)) })
			t.Run("write API key", func(t *testing.T) {
				if rec := do(parent, a, middleware.ScopeActivitiesWrite); rec.Code != 403 {
					t.Fatalf("want 403, got %d: %s", rec.Code, rec.Body)
				}
			})
			for _, pair := range []struct{ id, account string }{{empty, a}, {foreign, b}} {
				t.Run("empty_"+pair.id, func(t *testing.T) {
					rec := do(pair.id, pair.account)
					var got map[string]any
					if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, map[string]any{"type": "FeatureCollection", "features": []any{}}) {
						t.Fatalf("want empty collection, got %d: %s", rec.Code, rec.Body)
					}
				})
			}
			for _, id := range []string{foreign, ordinary, uuid.NewString(), "not-a-uuid", "urn:uuid:" + parent} {
				t.Run("not found_"+id, func(t *testing.T) { requireCombinedTrackProblem(t, do(id, a), 404, "multisport activity not found") })
			}
			t.Run("A after B", func(t *testing.T) { assertPopulated(t, do(parent, a)) })
		})
	}
	var role, account string
	if err := requestPool.QueryRow(t.Context(), `SELECT current_user,COALESCE(current_setting('app.current_user_id',true),'')`).Scan(&role, &account); err != nil || role != readonly || account != "" {
		t.Fatalf("binding %q/%q (%v)", role, account, err)
	}
}

func TestCombinedTrackReads_RequiresIdentity(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Handler{}).GetCombinedTrack(rec, combinedTrackRequest(t.Context(), uuid.NewString(), ""))
	requireCombinedTrackProblem(t, rec, http.StatusUnauthorized, "")
}

// combinedTrackStatement accepts the statement that reads one child's track.
func combinedTrackStatement(activityID string) func(string, []any) bool {
	return func(sql string, args []any) bool {
		return strings.Contains(sql, "ST_AsGeoJSON(track_full)") && len(args) > 0 && args[0] == activityID
	}
}

// combinedTrackFailureFixture is a multisport activity of one account with
// two legs that each have a stored track.
func combinedTrackFailureFixture(t *testing.T) (fixture *pgxpool.Pool, account, parent string, children []string) {
	t.Helper()
	fixture = testdb.Open(t)
	account = combinedTrackReadAccount(t, fixture)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	parent = combinedTrackReadActivity(t, fixture, account, base)
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	children = make([]string, 2)
	for i := range children {
		children[i] = combinedTrackReadActivity(t, fixture, account, base.Add(time.Duration(i)*time.Minute))
		if _, err := fixture.Exec(t.Context(), `UPDATE activities SET parent_id=$1 WHERE id=$2`, parent, children[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_tracks(activity_id,track_full) VALUES($1,ST_GeomFromText('LINESTRING(12 45,13 46)',4326))`, children[i]); err != nil {
			t.Fatal(err)
		}
	}
	return fixture, account, parent, children
}

// A track statement the server refuses ends the whole transaction.
func TestCombinedTrackReads_TrackFailure(t *testing.T) {
	fixture, account, parent, children := combinedTrackFailureFixture(t)
	cfg := fixture.Config()
	cfg.MaxConns = 1
	fault := &testdb.FailStatement{Match: combinedTrackStatement(children[0])}
	cfg.ConnConfig.Tracer = fault
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	request := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		combinedTrackRouter(pool).ServeHTTP(rec, combinedTrackRequest(t.Context(), parent, account))
		return rec
	}
	rec := request()
	fault.Require(t)
	requireCombinedTrackProblem(t, rec, 500, "failed to load child activities")

	// The same connection serves the next request with both tracks.
	var got struct {
		Features []struct {
			Properties struct {
				ActivityID string `json:"activity_id"`
			} `json:"properties"`
		} `json:"features"`
	}
	rec = request()
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Features) != 2 ||
		got.Features[0].Properties.ActivityID != children[0] || got.Features[1].Properties.ActivityID != children[1] {
		t.Fatalf("want both tracks after the failed request, got %d: %s", rec.Code, rec.Body)
	}
}

// A statement that ends before it is sent leaves the transaction usable: only
// the error of the read itself can fail the response. A parent that cannot be
// looked up is a server error, not a missing activity. After the parent was
// found, every failure is a read error, the commit included.
func TestCombinedTrackReads_CanceledStatement(t *testing.T) {
	_, account, parent, _ := combinedTrackFailureFixture(t)
	for _, tc := range []struct{ name, text, detail string }{
		{"parent lookup", "sport_type = 'multisport'", "failed to load multisport activity"},
		{"child list", "WHERE parent_id = $1", "failed to load child activities"},
		{"track", "ST_AsGeoJSON(track_full)", "failed to load child activities"},
		{"commit", "commit", "failed to load child activities"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			combinedTrackRouter(testdb.OpenFailing(t, tc.text)).ServeHTTP(rec, combinedTrackRequest(t.Context(), parent, account))
			requireCombinedTrackProblem(t, rec, 500, tc.detail)
		})
	}
}
