package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
		return map[string]any{"type": "Feature", "geometry": map[string]any{"type": "LineString", "coordinates": coordinates}, "properties": map[string]any{"activity_id": children[i], "sport_type": "cycling", "title": title, "child_index": float64(i)}}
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

// The synthetic test connection can fail a track statement on the same
// server transaction. No schema or privileges are changed.
type combinedTrackReadFault struct {
	activityID    string
	childList     bool
	controlSQL    string
	controlCalled bool
	called        bool
	serverErr     error
	txStatus      byte
}

func (trace *combinedTrackReadFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	optionalTrack := strings.Contains(data.SQL, "ST_AsGeoJSON(track_full)") && len(data.Args) > 0 && data.Args[0] == trace.activityID
	childList := trace.childList && (strings.Contains(data.SQL, "WHERE a.parent_id = $1") || strings.Contains(data.SQL, "WHERE parent_id = $1"))
	if optionalTrack {
		// Use the low-level connection to avoid re-entering the query tracer.
		// Drain ReadyForQuery so TxStatus reflects PostgreSQL's failed state.
		pg := conn.PgConn()
		_, trace.serverErr = pg.Exec(ctx, "SELECT 1 / 0").ReadAll()
		trace.txStatus = pg.TxStatus()
		trace.called = true
	}
	control := trace.controlSQL != "" && strings.HasPrefix(data.SQL, trace.controlSQL)
	if control {
		trace.controlCalled = true
	}
	if childList || control {
		trace.called = true
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return canceled
	}
	return ctx
}

func (*combinedTrackReadFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestCombinedTrackReads_SkipsFailedTrack(t *testing.T) {
	fixture := testdb.Open(t)
	account := combinedTrackReadAccount(t, fixture)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	parent := combinedTrackReadActivity(t, fixture, account, base)
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET sport_type='multisport' WHERE id=$1`, parent); err != nil {
		t.Fatal(err)
	}
	children := make([]string, 2)
	for i := range children {
		children[i] = combinedTrackReadActivity(t, fixture, account, base.Add(time.Duration(i)*time.Minute))
		if _, err := fixture.Exec(t.Context(), `UPDATE activities SET parent_id=$1 WHERE id=$2`, parent, children[i]); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.Exec(t.Context(), `INSERT INTO activity_tracks(activity_id,track_full) VALUES($1,ST_GeomFromText('LINESTRING(12 45,13 46)',4326))`, children[i]); err != nil {
			t.Fatal(err)
		}
	}
	request := func(t *testing.T, trace *combinedTrackReadFault) *httptest.ResponseRecorder {
		t.Helper()
		cfg := fixture.Config()
		cfg.MaxConns = 1
		cfg.ConnConfig.Tracer = trace
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		rec := httptest.NewRecorder()
		combinedTrackRouter(pool).ServeHTTP(rec, combinedTrackRequest(t.Context(), parent, account))
		return rec
	}
	for _, control := range []string{"savepoint ", "rollback to savepoint ", "release savepoint ", "commit"} {
		t.Run("transaction error "+control, func(t *testing.T) {
			trace := &combinedTrackReadFault{controlSQL: control}
			if control == "rollback to savepoint " {
				trace.activityID = children[0]
			}
			requireCombinedTrackProblem(t, request(t, trace), 500, "failed to load child activities")
			if !trace.controlCalled {
				t.Fatal("transaction control was not reached")
			}
		})
	}
	trace := &combinedTrackReadFault{activityID: children[0]}
	rec := request(t, trace)
	var pgErr *pgconn.PgError
	if !errors.As(trace.serverErr, &pgErr) || pgErr.Code != "22012" || trace.txStatus != 'E' {
		t.Fatalf("expected a server division-by-zero in the transaction, got %v and transaction status %q", trace.serverErr, trace.txStatus)
	}
	var got struct {
		Features []struct {
			Properties struct {
				ActivityID string `json:"activity_id"`
				ChildIndex int    `json:"child_index"`
			} `json:"properties"`
		} `json:"features"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Features) != 1 || got.Features[0].Properties.ActivityID != children[1] || got.Features[0].Properties.ChildIndex != 1 || !trace.called {
		t.Fatalf("want second child only after failed first track, got %d: %s (trace=%v)", rec.Code, rec.Body, trace.called)
	}
}

func TestCombinedTrackReads_ChildListFailure(t *testing.T) {
	fixture := testdb.Open(t)
	account := combinedTrackReadAccount(t, fixture)
	id := combinedTrackReadActivity(t, fixture, account, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if _, err := fixture.Exec(t.Context(), `UPDATE activities SET sport_type='multisport' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	cfg := fixture.Config()
	trace := &combinedTrackReadFault{childList: true}
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rec := httptest.NewRecorder()
	combinedTrackRouter(pool).ServeHTTP(rec, combinedTrackRequest(t.Context(), id, account))
	requireCombinedTrackProblem(t, rec, 500, "failed to load child activities")
	if !trace.called {
		t.Fatal("child-list query was not reached")
	}
}
