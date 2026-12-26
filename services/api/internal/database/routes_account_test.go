package database

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// routeReadTrace records how a route read opened its transaction and can
// cancel the read at a chosen statement.
type routeReadTrace struct {
	mu       sync.Mutex
	begin    string
	cancelAt string
	cancel   context.CancelFunc
}

func (tr *routeReadTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if strings.HasPrefix(data.SQL, "begin") {
		tr.begin = data.SQL
	}
	if tr.cancel != nil && strings.Contains(data.SQL, tr.cancelAt) {
		tr.cancel()
	}
	return ctx
}
func (*routeReadTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// routeAccountTestDB returns a DB whose single connection idles as the reader
// role, which has no rule for route photos and sees routes only with a bound
// account. A read that skipped the request role would fail or come back empty.
func routeAccountTestDB(t *testing.T, fixture *pgxpool.Pool) (*DB, *routeReadTrace) {
	t.Helper()
	cfg := fixture.Config()
	cfg.MaxConns = 1
	tr := &routeReadTrace{}
	cfg.ConnConfig.Tracer = tr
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
	return &DB{Pool: pool}, tr
}

// seedRouteAccount creates a synthetic account with three routes, the first of
// them with two photos, and returns the account and the route IDs.
func seedRouteAccount(t *testing.T, fixture *pgxpool.Pool) (string, [3]string) {
	t.Helper()
	user := uuid.NewString()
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
	var ids [3]string
	for i, row := range []struct {
		name             string
		distance, climb  float64
		created, updated string
	}{
		{"Bravo ridge", 3000, 900, "2026-01-03T08:00:00Z", "2026-02-01T08:00:00Z"},
		{"Alpha valley", 9000, 100, "2026-01-01T08:00:00Z", "2026-02-03T08:00:00Z"},
		{"Charlie pass", 6000, 500, "2026-01-02T08:00:00Z", "2026-02-02T08:00:00Z"},
	} {
		ids[i] = uuid.NewString()
		if _, err := fixture.Exec(t.Context(), `INSERT INTO planned_routes
			(id,user_id,name,description,sport_type,sub_type,geometry,waypoints,segments,total_distance_m,total_elevation_gain,created_at,updated_at,source_id)
			VALUES($1,$2,$3,'Synthetic note','cycling','mountain',
				ST_GeomFromText('LINESTRING(10.01 47.01,10.02 47.02,10.03 47.01)',4326),'[]','[]',$4,$5,$6::timestamptz,$7::timestamptz,'synthetic-source')`,
			ids[i], user, row.name, row.distance, row.climb, row.created, row.updated); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.Exec(t.Context(), `INSERT INTO route_photos(route_id,user_id,file_hash,original_name,sort_order)
		VALUES($1,$2,'synthetic-hash-b','second.jpg',1),($1,$2,'synthetic-hash-a','first.jpg',0)`, ids[0], user); err != nil {
		t.Fatal(err)
	}
	return user, ids
}

func routeNames(routes []model.PlannedRoute) string {
	names := make([]string, len(routes))
	for i, r := range routes {
		names[i] = r.Name
	}
	return strings.Join(names, ",")
}

func TestRouteReadsStayInsideTheAccount(t *testing.T) {
	fixture := testdb.Open(t)
	db, tr := routeAccountTestDB(t, fixture)
	a, routesA := seedRouteAccount(t, fixture)
	b, routesB := seedRouteAccount(t, fixture)
	idle := func() {
		t.Helper()
		var role, account string
		if err := db.Pool.QueryRow(t.Context(), `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &account); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(role, "skadia_readonly") || account != "" {
			t.Fatalf("connection kept the request binding: role=%s account=%t", role, account != "")
		}
	}

	for _, tc := range []struct {
		user          string
		own, foreign  [3]string
		foreignHolder string
	}{{a, routesA, routesB, b}, {b, routesB, routesA, a}, {a, routesA, routesB, b}} {
		routes, total, err := db.ListRoutes(t.Context(), tc.user, 50, 0, RouteListFilters{})
		if err != nil || total != 3 || len(routes) != 3 {
			t.Fatalf("list: %d of %d, %v", len(routes), total, err)
		}
		for _, r := range routes {
			if r.UserID != tc.user || r.GeometryGeoJSON == "" || r.Waypoints != nil || r.Photos != nil {
				t.Fatalf("unexpected list row: %+v", r)
			}
		}
		if begin := tr.begin; begin != "begin isolation level repeatable read read only" {
			t.Fatalf("list begin = %q", begin)
		}
		route, err := db.ReadRoute(t.Context(), tc.own[0], tc.user)
		if err != nil || route.ID != tc.own[0] || route.UserID != tc.user || route.Name != "Bravo ridge" || route.Waypoints == nil ||
			len(route.Photos) != 2 || *route.Photos[0].OriginalName != "first.jpg" || *route.Photos[1].OriginalName != "second.jpg" {
			t.Fatalf("detail: %+v %v", route, err)
		}
		if begin := tr.begin; begin != "begin isolation level repeatable read read only" {
			t.Fatalf("detail begin = %q", begin)
		}
		if route, err = db.ReadRoute(t.Context(), tc.own[1], tc.user); err != nil || route.Photos == nil || len(route.Photos) != 0 {
			t.Fatalf("detail without photos: %+v %v", route, err)
		}
		for _, id := range []string{tc.foreign[0], uuid.NewString()} {
			if route, err := db.ReadRoute(t.Context(), id, tc.user); !errors.Is(err, pgx.ErrNoRows) || route != nil {
				t.Fatalf("foreign or unknown route must look missing: %+v %v", route, err)
			}
		}
		// The write paths keep loading the same row over the pool's own role.
		if _, err := (&DB{Pool: fixture}).GetRoute(t.Context(), tc.foreign[0], tc.user); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("pool reader must keep its ownership check: %v", err)
		}
		idle()
	}

	t.Run("order, filters and pages", func(t *testing.T) {
		for sort, want := range map[string]string{
			"":           "Alpha valley,Charlie pass,Bravo ridge",
			"created_at": "Bravo ridge,Charlie pass,Alpha valley",
			"name":       "Alpha valley,Bravo ridge,Charlie pass",
			"distance":   "Alpha valley,Charlie pass,Bravo ridge",
			"elevation":  "Bravo ridge,Charlie pass,Alpha valley",
		} {
			routes, total, err := db.ListRoutes(t.Context(), a, 50, 0, RouteListFilters{Sort: sort})
			if err != nil || total != 3 || routeNames(routes) != want {
				t.Fatalf("sort %q: %s (%d, %v), want %s", sort, routeNames(routes), total, err, want)
			}
		}
		for _, page := range []struct {
			limit, offset int
			filter        RouteListFilters
			want          string
			total         int
		}{
			{2, 0, RouteListFilters{Sort: "name"}, "Alpha valley,Bravo ridge", 3},
			{2, 2, RouteListFilters{Sort: "name"}, "Charlie pass", 3},
			{2, 4, RouteListFilters{Sort: "name"}, "", 3},
			{50, 0, RouteListFilters{Search: "RIDGE"}, "Bravo ridge", 1},
			{50, 0, RouteListFilters{Search: "synthetic note", Sort: "name"}, "Alpha valley,Bravo ridge,Charlie pass", 3},
			{1, 1, RouteListFilters{SportType: "cycling", SubType: "mountain", Sort: "name"}, "Bravo ridge", 3},
			{50, 0, RouteListFilters{SportType: "hiking"}, "", 0},
			{50, 0, RouteListFilters{ModifierFilters: sport.ModifierFilters{IsElectric: new(true)}}, "", 0},
		} {
			routes, total, err := db.ListRoutes(t.Context(), a, page.limit, page.offset, page.filter)
			if err != nil || routes == nil || total != page.total || routeNames(routes) != page.want {
				t.Fatalf("page %+v: %s (%d, %v)", page, routeNames(routes), total, err)
			}
		}
		if _, _, err := db.ListRoutes(t.Context(), a, 50, 0, RouteListFilters{SportType: "not-a-sport"}); err == nil {
			t.Fatal("invalid filter must stay an error")
		}
		idle()
	})

	t.Run("failed reads publish nothing", func(t *testing.T) {
		cancelAt := func(at string) context.Context {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			tr.mu.Lock()
			tr.cancelAt, tr.cancel = at, cancel
			tr.mu.Unlock()
			return ctx
		}
		for _, at := range []string{"geometry_simplified", "SELECT COUNT(*)", "commit"} {
			routes, total, err := db.ListRoutes(cancelAt(at), a, 50, 0, RouteListFilters{})
			if err == nil || routes != nil || total != 0 {
				t.Fatalf("list failing at %q must not publish rows: %v %d %v", at, routes, total, err)
			}
		}
		for _, at := range []string{"geometry_geojson", "FROM public.route_photos", "commit"} {
			route, err := db.ReadRoute(cancelAt(at), routesA[0], a)
			if err == nil || errors.Is(err, pgx.ErrNoRows) || route != nil {
				t.Fatalf("detail failing at %q must not publish a route or look missing: %v %v", at, route, err)
			}
		}
		tr.mu.Lock()
		tr.cancel = nil
		tr.mu.Unlock()
		for _, invalid := range []string{"", uuid.Nil.String(), "not-an-account"} {
			if routes, total, err := db.ListRoutes(t.Context(), invalid, 50, 0, RouteListFilters{}); err == nil || routes != nil || total != 0 {
				t.Fatalf("account %q returned a list", invalid)
			}
			if route, err := db.ReadRoute(t.Context(), routesA[0], invalid); err == nil || errors.Is(err, pgx.ErrNoRows) || route != nil {
				t.Fatalf("account %q returned a route", invalid)
			}
		}
		// The connection stays usable and unbound after every failure.
		idle()
		if routes, total, err := db.ListRoutes(t.Context(), a, 50, 0, RouteListFilters{}); err != nil || len(routes) != 3 || total != 3 {
			t.Fatalf("read after failures: %d of %d, %v", len(routes), total, err)
		}
	})
}

// routeFailedQuery lets the first statements of a read succeed and fails the
// one that contains failAt.
type routeFailedQuery struct {
	Querier
	failAt string
	err    error
}

type routeFailedRow struct{ err error }

func (r routeFailedRow) Scan(...any) error { return r.err }

func (q routeFailedQuery) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, q.failAt) {
		return nil, q.err
	}
	return q.Querier.Query(ctx, sql, args...)
}

func (q routeFailedQuery) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, q.failAt) {
		return routeFailedRow{q.err}
	}
	return q.Querier.QueryRow(ctx, sql, args...)
}

func TestRouteReadsDoNotTreatFailuresAsEmpty(t *testing.T) {
	fixture := testdb.Open(t)
	user, routes := seedRouteAccount(t, fixture)
	denied := &pgconn.PgError{Code: "42501", Message: "synthetic read permission failure"}
	for _, failure := range []error{context.Canceled, denied, errors.New("synthetic row read failure")} {
		for _, at := range []string{"geometry_geojson", "FROM public.route_photos"} {
			route, err := getRoute(t.Context(), routeFailedQuery{Querier: fixture, failAt: at, err: failure}, routes[0], user)
			if !errors.Is(err, failure) || errors.Is(err, pgx.ErrNoRows) || route != nil {
				t.Fatalf("failure at %q became a partial or missing route: %v %v", at, route, err)
			}
		}
		rows, err := listRoutes(t.Context(), routeFailedQuery{Querier: fixture, failAt: "geometry_simplified", err: failure}, user, 50, 0, RouteListFilters{})
		if !errors.Is(err, failure) || rows != nil {
			t.Fatalf("list failure became an empty list: %v %v", rows, err)
		}
		total, err := countRoutes(t.Context(), routeFailedQuery{Querier: fixture, failAt: "SELECT COUNT(*)", err: failure}, user, RouteListFilters{})
		if !errors.Is(err, failure) || total != 0 {
			t.Fatalf("count failure became a total: %d %v", total, err)
		}
	}
}
