package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// seedHandlerRoutes creates a synthetic account with n routes and returns the
// account and the first route.
func seedHandlerRoutes(t *testing.T, fixture *pgxpool.Pool, n int) (user, first string) {
	t.Helper()
	user = uuid.NewString()
	if _, err := fixture.Exec(t.Context(), `INSERT INTO users(id,username,registration_source) VALUES($1,$1::uuid::text,'test')`, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, sql := range []string{`DELETE FROM planned_routes WHERE user_id=$1`, `DELETE FROM users WHERE id=$1`} {
			if _, err := fixture.Exec(ctx, sql, user); err != nil {
				t.Error(err)
			}
		}
	})
	for i := range n {
		id := insertHandlerRoute(t.Context(), t, fixture, user)
		if i == 0 {
			first = id
		}
	}
	return user, first
}

func insertHandlerRoute(ctx context.Context, t *testing.T, fixture *pgxpool.Pool, user string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := fixture.Exec(ctx, `INSERT INTO planned_routes (id,user_id,name,sport_type,geometry,waypoints,segments)
		VALUES ($1,$2,'Synthetic loop','cycling',
			ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02,10.03 47.01)',4326),'[]','[]')`, id, user); err != nil {
		t.Error(err)
	}
	return id
}

func serveRouteRead(serve http.HandlerFunc, user, route string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/routes", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", route)
	req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, rctx))
	res := httptest.NewRecorder()
	serve(res, req)
	return res
}

// A column grant taken away from the request role is a server error on every
// route read, never an empty list, a missing route or a partial answer.
//
// The test revokes the grant in the test database for real and grants it again
// at its end. If the process dies in between, route reads fail there with a
// permission error and the rollback of the route migration refuses because
// its column grants changed, until this test has run once more.
func TestRouteReadsReportMissingColumnGrant(t *testing.T) {
	fixture := testdb.Open(t)
	h := &Handler{DB: &database.DB{Pool: fixture}}
	user, route := seedHandlerRoutes(t, fixture, 1)
	var request string
	if err := fixture.QueryRow(t.Context(), `SELECT public.skadia_db_role('skadia_request')::text`).Scan(&request); err != nil {
		t.Fatal(err)
	}
	column := ` SELECT (name) ON public.planned_routes `
	role := pgx.Identifier{request}.Sanitize()
	restore := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := fixture.Exec(ctx, `GRANT`+column+`TO `+role); err != nil {
			t.Errorf("restore the column grant of the request role: %v", err)
		}
	}
	t.Cleanup(restore)
	if _, err := fixture.Exec(t.Context(), `REVOKE`+column+`FROM `+role); err != nil {
		t.Fatal(err)
	}
	reads := map[string]http.HandlerFunc{"list": h.ListRoutes, "detail": h.GetRoute, "gpx": h.ExportRouteGPX}
	for name, serve := range reads {
		res := serveRouteRead(serve, user, route)
		if res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), `"routes"`) ||
			strings.Contains(res.Body.String(), "not found") || strings.Contains(res.Body.String(), "<gpx") {
			t.Errorf("%s without the grant: HTTP %d: %s", name, res.Code, res.Body)
		}
	}
	restore()
	for name, serve := range reads {
		if res := serveRouteRead(serve, user, route); res.Code != http.StatusOK {
			t.Errorf("%s with the grant: HTTP %d: %s", name, res.Code, res.Body)
		}
	}
}

// routeCountHook runs a callback once, right before the count of a route list
// is sent.
type routeCountHook struct {
	once   sync.Once
	before func()
}

func (h *routeCountHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "SELECT COUNT(*) FROM public.planned_routes") {
		h.once.Do(h.before)
	}
	return ctx
}
func (*routeCountHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The page and the total of a route list come from one snapshot: a route saved
// between the two statements appears in neither.
func TestRouteListTotalMatchesItsPage(t *testing.T) {
	fixture := testdb.Open(t)
	user, _ := seedHandlerRoutes(t, fixture, 3)
	hook := &routeCountHook{}
	hooked := false
	hook.before = func() {
		hooked = true
		insertHandlerRoute(context.Background(), t, fixture, user)
	}
	cfg := fixture.Config()
	cfg.ConnConfig.Tracer = hook
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	h := &Handler{DB: &database.DB{Pool: pool}}

	list := func() (routes, total int) {
		t.Helper()
		res := serveRouteRead(h.ListRoutes, user, "")
		var body struct {
			Routes []json.RawMessage `json:"routes"`
			Total  int               `json:"total"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || res.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s (%v)", res.Code, res.Body, err)
		}
		return len(body.Routes), body.Total
	}
	if routes, total := list(); !hooked || routes != 3 || total != 3 {
		t.Fatalf("list during a concurrent save: %d routes, total %d, save ran: %v; want 3 and 3", routes, total, hooked)
	}
	if routes, total := list(); routes != 4 || total != 4 {
		t.Fatalf("next list: %d routes, total %d; want 4 and 4", routes, total)
	}
}

// A read that cannot reach its account-bound transaction is a server error. It
// must not look like an empty list or a missing route.
func TestRouteReadsReportDatabaseFailures(t *testing.T) {
	pool, err := pgxpool.NewWithConfig(t.Context(), testdb.Open(t).Config())
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	h := &Handler{DB: &database.DB{Pool: pool}}
	user, route := uuid.NewString(), uuid.NewString()
	for name, serve := range map[string]http.HandlerFunc{
		"list": h.ListRoutes, "detail": h.GetRoute, "gpx": h.ExportRouteGPX,
	} {
		t.Run(name, func(t *testing.T) {
			res := serveRouteRead(serve, user, route)
			if res.Code != http.StatusInternalServerError || strings.Contains(res.Body.String(), `"routes"`) ||
				strings.Contains(res.Body.String(), "not found") || strings.Contains(res.Body.String(), "<gpx") {
				t.Fatalf("HTTP %d: %s", res.Code, res.Body)
			}
		})
	}
}
