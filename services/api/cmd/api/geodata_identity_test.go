package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	analyticshandler "github.com/skadia-app/skadia/services/api/internal/handler/analytics"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// geoStep is one request of the scenario of TestGeodataRoutes_SameInEveryMode.
type geoStep struct {
	// setup runs before the request, as the owner of the tables.
	setup string
	// who sends the request: admin, member, other or nobody.
	who          string
	method, path string // below /api/v1; {name} is an id a step saved
	body         string
	status       int
	// save keeps the id of the answer under this name.
	save string
	// has are parts of the answer that show the step reached its data.
	has []string
}

const (
	geoAdminPath = "/admin/geodata"
	geoRectangle = `"bbox":{"min_lon":6.0,"min_lat":49.6,"max_lon":6.2,"max_lat":49.8}`
	// geoSettle marks every area as applied and imported once.
	geoSettle = `UPDATE geo_areas SET applied_rev = desired_rev, refresh_requested_at = NULL, requested_ops = '{}',
		manual_requested_at = NULL, manual_ignore_disk = false, osm_generation = 1, enriched_generation = 1,
		derived_generation = '{"coverage":1}'`
)

// geoSteps uses every geodata route with an answer that needs its data, and
// the refusals that depend on who asks.
var geoSteps = []geoStep{
	{who: "admin", method: "GET", path: geoAdminPath + "/catalog", status: 200, has: []string{`"liechtenstein"`}},
	{who: "admin", method: "GET", path: geoAdminPath + "/areas", status: 200},
	{who: "admin", method: "GET", path: geoAdminPath + "/defaults", status: 200, has: []string{`"available":true`}},
	{who: "admin", method: "PUT", path: geoAdminPath + "/defaults", status: 200, has: []string{`"brouter_mode":"build"`},
		body: `{"features":["osm_data"],"auto_update":true,"brouter_mode":"build"}`},
	{who: "admin", method: "PUT", path: geoAdminPath + "/defaults", body: `{"brouter_mode":"download"}`, status: 200},
	{who: "admin", method: "POST", path: geoAdminPath + "/plan", status: 200, has: []string{`"steps":[{`},
		body: `{"changes":[{"op":"add","area":{"kind":"catalog","region_id":"liechtenstein","features":["osm_data","coverage","offline_map"],"offline_detail":9}}]}`},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas", status: 201,
		body: `{"kind":"catalog","region_id":"liechtenstein","features":["osm_data","coverage","offline_map"],"offline_detail":9,"confirm_legacy_replace":true}`},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas", status: 201, save: "rectangle",
		body: `{"kind":"bbox","label":"Rectangle",` + geoRectangle + `,"features":["osm_data"]}`},
	{who: "admin", method: "GET", path: geoAdminPath + "/areas", status: 200, has: []string{`"liechtenstein"`, `"Rectangle"`},
		setup: geoSettle + `; INSERT INTO geo_artifacts (kind, cell, state, origin, input_version) VALUES
			('coverage_tile', '47_9', 'present', 'build', 'old'), ('coverage_tile', '10_10', 'present', 'build', 'old')`},
	{who: "admin", method: "PATCH", path: geoAdminPath + "/areas/liechtenstein", status: 200, has: []string{`"Renamed"`},
		body: `{"label":"Renamed","features":["osm_data","coverage","elevation","offline_map"],"auto_update":false}`},
	// A stored size of a source that is not on disk is probed again.
	{who: "admin", method: "POST", path: geoAdminPath + "/plan", status: 200, has: []string{`"steps":[{`},
		setup: `UPDATE geo_sources SET size_checked_at = NULL`,
		body:  `{"changes":[{"op":"rebuild","id":"liechtenstein"},{"op":"reimport","id":"liechtenstein"}]}`},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/planned-changes", status: 201, save: "planned",
		setup: geoSettle, body: `{"date":"2040-07-15","remove_features":["coverage"]}`},
	{who: "admin", method: "GET", path: geoAdminPath + "/areas", status: 200, has: []string{`"2040-07-15"`}},
	{who: "admin", method: "DELETE", path: geoAdminPath + "/planned-changes/{planned}", status: 204},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/refresh", status: 202},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/retry", status: 202,
		setup: `UPDATE geo_areas SET last_error = '{"code":"timeout"}', next_attempt_at = now() + interval '1 hour'`},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/redownload", status: 202, setup: geoSettle},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/rebuild", status: 202, setup: geoSettle},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/reimport", status: 202, setup: geoSettle},
	{who: "admin", method: "POST", path: geoAdminPath + "/areas/liechtenstein/rebuild_outdated", status: 202, setup: geoSettle},
	// Start points of the admin and of three others, one of a fourth in a
	// privacy zone.
	{who: "admin", method: "GET", path: geoAdminPath + "/suggestions", status: 200,
		has: []string{`"region_id":"australia"`, `"own_activities":1`, `"other_users":3`}},
	// A job without a task key that another account started holds the slot:
	// the listing leaves the files alone.
	{who: "admin", method: "GET", path: geoAdminPath + "/storage", status: 200, has: []string{`"unassigned_osm_rows":1`, `"adopted":true`},
		setup: `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES (gen_random_uuid(), '{member}', 'dem_import', 'running')`},
	{who: "admin", method: "GET", path: geoAdminPath + "/storage", status: 200, has: []string{`"kind":"dem_cell","count":1`},
		setup: `DELETE FROM background_jobs WHERE job_type = 'dem_import'`},
	{who: "admin", method: "POST", path: geoAdminPath + "/offline/update", body: `{"dry_run":true}`, status: 200},
	{who: "admin", method: "POST", path: geoAdminPath + "/offline/update", body: `{}`, status: 202},
	{who: "admin", method: "POST", path: geoAdminPath + "/offline/retry", body: `{}`, status: 202,
		setup: `INSERT INTO geo_offline_cells (cell, error) VALUES ('6/33/22', '{"code":"timeout"}')`},
	{who: "admin", method: "POST", path: geoAdminPath + "/cleanup", body: `{"kind":"coverage_tile","cells":["10_10"],"confirm":true}`,
		status: 202, has: []string{`"requested":1`}},
	{who: "admin", method: "DELETE", path: geoAdminPath + "/cleanup", body: `{"kind":"coverage_tile","cells":["10_10"]}`,
		status: 200, has: []string{`"withdrawn":1`}},
	{who: "admin", method: "POST", path: geoAdminPath + "/cleanup-intermediate", body: `{"kind":"source","confirm":true}`, status: 202},
	{who: "admin", method: "DELETE", path: geoAdminPath + "/cleanup-intermediate", body: `{"kind":"source"}`, status: 200,
		has: []string{`"withdrawn":true`}},

	{who: "member", method: "GET", path: "/geodata/areas", status: 200, setup: geoSettle, has: []string{`"Renamed"`}},
	{who: "member", method: "GET", path: "/geodata/catalog", status: 200, has: []string{`"luxembourg"`}},
	// The old request of another user expires with the next new one.
	{who: "member", method: "POST", path: "/geodata/requests", body: `{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`,
		status: 201, save: "catalog"},
	{who: "member", method: "POST", path: "/geodata/requests", body: `{"kind":"bbox",` + geoRectangle + `,"features":["osm_data"]}`,
		status: 201, save: "declined"},
	{who: "member", method: "POST", path: "/geodata/requests", body: `{"kind":"catalog","region_id":"andorra","features":["offline_map"]}`,
		status: 201, save: "map"},
	{who: "other", method: "POST", path: "/geodata/requests", body: `{"kind":"catalog","region_id":"luxembourg","features":["osm_data"]}`,
		status: 201, save: "withdrawn"},
	{who: "other", method: "GET", path: "/geodata/requests", status: 200, has: []string{`"id":"withdrawn"`}},
	{who: "other", method: "DELETE", path: "/geodata/requests/{catalog}", status: 404},
	{who: "other", method: "DELETE", path: "/geodata/requests/{withdrawn}", status: 204},
	{who: "admin", method: "GET", path: geoAdminPath + "/requests?status=pending", status: 200,
		has: []string{`"id":"catalog"`, `"id":"declined"`, `"id":"map"`, `"username":"member"`}},
	{who: "admin", method: "POST", path: geoAdminPath + "/requests/{catalog}/approve", body: `{"area_id":"liechtenstein"}`, status: 200},
	{who: "admin", method: "POST", path: geoAdminPath + "/requests/{declined}/decline", body: `{"note":"Too small"}`, status: 200},
	// Approved with the new area. The first run of an area that has only the
	// offline map depends on the map workers.
	{who: "admin", method: "POST", path: geoAdminPath + "/areas", status: 201,
		body: `{"kind":"catalog","region_id":"andorra","features":["offline_map"],"offline_detail":9,"request_id":"{map}"}`},
	{who: "member", method: "GET", path: "/geodata/requests", status: 200, setup: geoSettle,
		has: []string{`"id":"catalog"`, `"id":"declined"`, `"id":"map"`, `"Too small"`, `"area_state":"preparing"`}},
	{who: "member", method: "GET", path: "/geodata/requests", status: 200, has: []string{`"area_state":"failed"`},
		setup: `DELETE FROM task_workers`},
	{who: "admin", method: "GET", path: geoAdminPath + "/requests", status: 200, has: []string{`"area_state":"failed"`}},
	{who: "admin", method: "DELETE", path: geoAdminPath + "/areas/{rectangle}?confirm=true", status: 202},
	{who: "admin", method: "DELETE", path: geoAdminPath + "/areas/unknown?confirm=true", status: 404},
	// The check of this setting reads the areas.
	{who: "admin", method: "PUT", path: "/admin/settings", body: `{"geodata.brouter_mode":"build"}`, status: 200,
		has: []string{`"changed":["geodata.brouter_mode"]`}},
	{who: "nobody", method: "GET", path: "/geodata/areas", status: 401},
}

// geoTables are the tables whose rows are compared after every step.
var geoTables = []string{"geo_areas", "geo_sources", "geo_artifacts", "geo_offline_state", "geo_offline_cells",
	"geo_area_requests", "task_schedules", "server_settings", "notifications", "background_jobs"}

var (
	anyID       = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	anyTime     = regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9:]+)`)
	anyDiskSize = regexp.MustCompile(`"(free|total|osm)_bytes":[0-9]+`)
)

// geoInstance is one server with its database in one mode.
type geoInstance struct {
	t      *testing.T
	owner  *pgxpool.Pool
	router chi.Router
	// runtime and tasks are the geodata work of the server outside requests.
	runtime geodataRuntime
	tasks   *tasks.Catalog
	tokens  map[string]string
	// ids are the names of the ids of this instance, and names the reverse.
	ids, names map[string]string
}

// openServerPools opens the pools of a server on the database of owner: in
// the strict mode the map pool is one of its own and refuses other work. The
// test fails on every refusal, also where the server hides it.
func openServerPools(t *testing.T, owner *pgxpool.Pool, mode dbaccount.Mode) *database.DB {
	t.Helper()
	dsn := owner.Config().ConnString()
	db, err := database.NewSetup(t.Context(), dsn, "synthetic-server", mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		if counts := db.Accounts.ReportCounts(); len(counts) != 0 {
			t.Errorf("database identity checks: %v", counts)
		}
	})
	if err := db.StartRuntime(t.Context(), dsn, dsn); err != nil {
		t.Fatal(err)
	}
	if separate := db.MapPool() != db.Pool; separate != (mode != dbaccount.Off) {
		t.Fatalf("map pool of its own: %v", separate)
	}
	return db
}

func newGeoInstance(t *testing.T, mode dbaccount.Mode) *geoInstance {
	t.Helper()
	_, _, owner := strict.OpenPrepared(t, installation, mode)
	db := openServerPools(t, owner, mode)
	ctx := t.Context()
	g := &geoInstance{t: t, owner: owner, tokens: map[string]string{}, ids: map[string]string{}, names: map[string]string{}}
	cfg := &config.Config{JWTSecretBytes: []byte(strings.Repeat("x", 32)), JWTSecret: strings.Repeat("ab", 32),
		OSMDataDir: t.TempDir(), DEMDataDir: t.TempDir(), OfflineMapDir: t.TempDir(), OfflineMapUpstreamURL: "https://example.invalid"}
	for i, name := range []string{"admin", "member", "other", "third", "hidden"} {
		id := uuid.NewString()
		g.name(name, id)
		g.exec(`INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active)
			VALUES ($1, $2, $2 || '@example.invalid', true, 'test', $2 = 'admin', true)`, id, name)
		g.exec(`INSERT INTO activities (user_id, sport_type, started_at, start_location)
			VALUES ($1, 'cycling', now(), ST_SetSRID(ST_MakePoint($2, -25.5), 4326))`, id, 133.5+float64(i)/2)
		token, err := auth.IssueJWT(id, name == "admin", true, false, 0, cfg.JWTSecretBytes)
		if err != nil {
			t.Fatal(err)
		}
		g.tokens[name] = token
	}
	g.exec(`INSERT INTO user_privacy_zones (user_id, name, center, radius_m, is_active, zone_type)
		SELECT user_id, 'zone', start_location, 500, true, 'circle' FROM activities WHERE user_id = $1`, g.ids["hidden"])
	g.exec(`INSERT INTO server_settings (key, value, encrypted) VALUES ($1, 'test', false), ($2, 'true', false), ('tasks.timezone', 'Europe/Berlin', false)`,
		geodata.AdoptedKey, settings.GeodataRequestsEnabledKey)
	g.exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('worker', 'host', true, $1)`, tasks.AllVolumes)
	if err := geodata.RecordSegmentBuild(ctx, owner, "worker", "", true); err != nil {
		t.Fatal(err)
	}
	g.exec(`INSERT INTO task_schedules (task_key, scope, builtin_key, kind, interval_seconds, next_run_at)
		SELECT key, 'system', key, 'interval', 3600, now() + interval '1 day' FROM unnest($1::text[]) key
		ON CONFLICT (builtin_key) DO NOTHING`,
		[]string{geodata.ReconcileKey, geodata.RefreshKey, geodata.OfflineMapKey})
	g.exec(`INSERT INTO osm_pois (osm_id, osm_type, name, category, type, geom)
		VALUES (1, 'N', 'Sample', 'summit', 'natural', ST_SetSRID(ST_MakePoint(9.5, 47.1), 4326))`)
	g.exec(`INSERT INTO geo_area_requests (user_id, kind, region_id, features, status, created_at, decided_at)
		VALUES ($1, 'catalog', 'malta', '{osm_data}', 'declined', now() - interval '5 years', now() - interval '5 years')`, g.ids["third"])
	cell, _ := geodata.Cell{Kind: geodata.KindDEMCell, Lat: 47, Lon: 9}.FileName()
	for _, path := range []string{filepath.Join(cfg.OSMDataDir, "orphan"+geodata.SourceFileSuffix), filepath.Join(cfg.DEMDataDir, "glo30", cell)} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	store, err := offlinemap.NewLocalStore(cfg.OfflineMapDir)
	if err != nil {
		t.Fatal(err)
	}
	st := settings.NewSettingsStore(db, secretstoretest.Ring(1), "local")
	// A manually placed archive is replaced once an admin confirms it.
	legacy := func(context.Context) (offlinemap.LegacyInfo, bool) { return offlinemap.LegacyInfo{}, true }
	rt := newGeodataRuntime(geodataDeps{cfg: cfg, db: db, settings: st, offlineStore: store, offlineLegacy: legacy})
	rt.inventory.Interval = time.Nanosecond
	geo := rt.handler
	geo.Configured, geo.Policy = nil, nil
	geo.CheckDisk = func(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }
	geo.Sizes, geo.Replication = geoSizes{}, nil
	geo.Offline.Upstream = geoUpstream(t)

	cat := tasks.NewCatalog()
	registerGeodataTasks(cat.Register, rt.reconciler, rt.refresher, rt.rebuilder, rt.formatter, rt.changer, rt.offline, rt.gate)
	if ok, reason := rt.gate.Enabled(); !ok {
		t.Fatalf("adopted installation: %s", reason)
	}
	g.runtime, g.tasks = rt, cat
	engine, err := tasks.New(db.Pool, tasks.Config{Catalog: cat, Settings: st, Metrics: observability.NewTaskMetrics(prometheus.NewRegistry())}, tasks.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	prev := tasks.Default()
	tasks.SetDefault(engine)
	t.Cleanup(func() { tasks.SetDefault(prev) })

	rl := middleware.NewRateLimiter(ctx)
	a := auth.NewHandler(db, cfg, st, auth.NewMailerWithDB(db, st, secretstoretest.Ring(1)), rl, ctx)
	g.router = buildRouter(cfg, db, st, rl, a, &handler.Handler{DB: db, Settings: st, Geodata: geo}, analyticshandler.NewHandler(nil, nil), ctx)
	return g
}

// geoSizes answers every size probe with the same size.
type geoSizes struct{}

func (geoSizes) ContentLength(context.Context, string) (int64, error) { return 5 << 20, nil }

// geoUpstream is a build host with one build of the offline map.
func geoUpstream(t *testing.T) *offlinemap.Upstream {
	t.Helper()
	const build = "20261207"
	archive := syntheticArchive(t, map[string]any{"name": "synthetic", "version": "4.15.2"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+build+".pmtiles" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"`+build+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(archive))
	}))
	t.Cleanup(srv.Close)
	now, err := time.Parse("20060102", build)
	if err != nil {
		t.Fatal(err)
	}
	up, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{BaseURL: srv.URL, Client: srv.Client(),
		Now: func() time.Time { return now.Add(12 * time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	return up
}

func (g *geoInstance) name(name, id string) { g.ids[name], g.names[id] = id, name }

func (g *geoInstance) exec(sql string, args ...any) {
	g.t.Helper()
	if _, err := g.owner.Exec(g.t.Context(), sql, args...); err != nil {
		g.t.Fatalf("%s: %v", sql, err)
	}
}

// fill replaces {name} by the id of that name.
func (g *geoInstance) fill(s string) string {
	for name, id := range g.ids {
		s = strings.ReplaceAll(s, "{"+name+"}", id)
	}
	return s
}

// plain replaces what differs between two instances: ids by their names,
// times and disk sizes by a constant.
func (g *geoInstance) plain(s string) string {
	for id, name := range g.names {
		s = strings.ReplaceAll(s, id, name)
	}
	s = anyID.ReplaceAllString(s, "ID")
	s = anyTime.ReplaceAllString(s, "TIME")
	return anyDiskSize.ReplaceAllString(s, "SIZE")
}

func (g *geoInstance) send(who, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	if token := g.tokens[who]; token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	g.router.ServeHTTP(rec, req)
	return rec
}

// run performs one step and returns its answer and the rows it left.
func (g *geoInstance) run(s geoStep) (answer string, rows map[string]string) {
	g.t.Helper()
	if s.setup != "" {
		g.exec(g.fill(s.setup))
	}
	rec := g.send(s.who, s.method, g.fill(s.path), g.fill(s.body))
	if s.save != "" {
		var saved struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &saved); err == nil && saved.ID != "" {
			g.name(s.save, saved.ID)
		}
	}
	rows = map[string]string{}
	for _, table := range geoTables {
		res, err := g.owner.Query(g.t.Context(), `SELECT to_jsonb(t)::text FROM `+pgx.Identifier{table}.Sanitize()+` t`)
		if err != nil {
			g.t.Fatal(err)
		}
		list, err := pgx.CollectRows(res, pgx.RowTo[string])
		if err != nil {
			g.t.Fatal(err)
		}
		for i := range list {
			list[i] = g.plain(list[i])
		}
		slices.Sort(list)
		rows[table] = strings.Join(list, "\n")
	}
	return fmt.Sprintf("%d %s", rec.Code, g.plain(rec.Body.String())), rows
}

// geoAreaActions returns the actions of an area from the source of the
// handler: its table is the only place that lists them.
func geoAreaActions(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../../internal/handler/geodata_admin_areas.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok || spec.Names[0].Name != "areaActions" {
			return true
		}
		for _, entry := range spec.Values[0].(*ast.CompositeLit).Elts {
			name, err := strconv.Unquote(entry.(*ast.KeyValueExpr).Key.(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			actions = append(actions, name)
		}
		return false
	})
	if len(actions) == 0 {
		t.Fatal("no area actions found")
	}
	return actions
}

// Every geodata route answers the same and leaves the same rows, whether or
// not the database checks the identity of the caller. The strict run also
// fails on every statement the database refuses, on routes that hide it from
// their answer as well.
func TestGeodataRoutes_SameInEveryMode(t *testing.T) {
	type result struct {
		answer string
		rows   map[string]string
	}
	var want []result
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Strict} {
		t.Run(map[dbaccount.Mode]string{dbaccount.Off: "off", dbaccount.Strict: "strict"}[mode], func(t *testing.T) {
			g := newGeoInstance(t, mode)
			used := map[string]bool{}
			for i, s := range geoSteps {
				label := fmt.Sprintf("%d %s %s %s", i, s.who, s.method, s.path)
				answer, rows := g.run(s)
				if !strings.HasPrefix(answer, fmt.Sprintf("%d ", s.status)) {
					t.Errorf("%s: %.600s, want %d", label, answer, s.status)
				}
				for _, part := range s.has {
					if !strings.Contains(answer, part) {
						t.Errorf("%s: %s is missing in %.3000s", label, part, answer)
					}
				}
				if mode == dbaccount.Off {
					want = append(want, result{answer, rows})
				} else {
					if answer != want[i].answer {
						t.Errorf("%s: answer\n got %.1500s\nwant %.1500s", label, answer, want[i].answer)
					}
					for table, content := range rows {
						if content != want[i].rows[table] {
							t.Errorf("%s: rows of %s\n got %.1500s\nwant %.1500s", label, table, content, want[i].rows[table])
						}
					}
				}
				if rctx := chi.NewRouteContext(); s.status < 300 && g.router.Match(rctx, s.method, "/api/v1"+strings.SplitN(g.fill(s.path), "?", 2)[0]) {
					used[s.method+" "+strings.Replace(rctx.RoutePattern(), "{action}", rctx.URLParam("action"), 1)] = true
				}
			}
			if err := chi.Walk(g.router, func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
				rest, admin := strings.CutPrefix(path, "/api/v1/admin")
				if !strings.HasPrefix(strings.TrimPrefix(rest, "/api/v1"), "/geodata/") {
					return nil
				}
				routes := []string{path}
				if strings.HasSuffix(path, "/{action}") {
					routes = nil
					for _, action := range geoAreaActions(t) {
						routes = append(routes, strings.Replace(path, "{action}", action, 1))
					}
				}
				for _, route := range routes {
					if !used[method+" "+route] {
						t.Errorf("%s %s: no step uses this route", method, route)
					}
				}
				if admin {
					if rec := g.send("member", method, "/admin"+rest, "{}"); rec.Code != http.StatusForbidden {
						t.Errorf("%s %s without administration: %d, want 403", method, path, rec.Code)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// quietReporter takes the progress of a run without recording it.
type quietReporter struct{}

func (quietReporter) SetPhase(string)                   {}
func (quietReporter) SetTotal(int64)                    {}
func (quietReporter) SetProgress(int64)                 {}
func (quietReporter) SetMessage(string, map[string]any) {}
func (quietReporter) BeginUnit(string, time.Duration)   {}
func (quietReporter) PauseDiskGuard(bool)               {}

// The work of the server outside requests keeps to its pools too: map work
// on the map pool, everything else on the main pool. openServerPools fails
// the test on a statement that takes the other one.
func TestGeodataTasksKeepToTheirPools(t *testing.T) {
	g := newGeoInstance(t, dbaccount.Strict)
	maps := dbaccount.System(t.Context(), dbaccount.Maps)
	job := func(key string) string {
		t.Helper()
		var id string
		if err := g.owner.QueryRow(maps, `INSERT INTO background_jobs (user_id, job_type, task_key, status, worker_id)
			VALUES ('system', $1, $1, 'running', 'synthetic-server') RETURNING id`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	run := func(key, id string, params any) error {
		t.Helper()
		def, ok := g.tasks.Lookup(key)
		if !ok {
			t.Fatalf("%s is not registered", key)
		}
		if def.VolumesFn != nil {
			if _, err := def.VolumesFn(dbaccount.System(t.Context(), dbaccount.Settings), nil); err != nil {
				t.Errorf("%s: volumes: %v", key, err)
			}
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		err = def.Run(maps, tasks.RunContext{JobID: id, UserID: "system", Params: raw, Reporter: quietReporter{}, TriggeredBy: tasks.TriggerManual})
		g.exec(`UPDATE background_jobs SET status = 'completed' WHERE id = $1`, id)
		return err
	}

	if _, err := g.runtime.reloader.CheckVersion(maps); err != nil {
		t.Errorf("version: %v", err)
	}
	for _, key := range []string{geodata.ReconcileKey, geodata.RefreshKey, geodata.RebuildDerivedKey, geodata.SegmentFormatKey} {
		if err := run(key, job(key), map[string]any{}); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}

	offline := job(geodata.OfflineMapKey)
	if err := run(geodata.OfflineMapKey, offline, map[string]any{}); err != nil {
		t.Errorf("offline map: %v", err)
	}
	var recorded bool
	if err := g.owner.QueryRow(maps, `SELECT metadata ? 'cells_built' FROM background_jobs WHERE id = $1`, offline).Scan(&recorded); err != nil || !recorded {
		t.Errorf("figures of the offline map run recorded: %v, %v", recorded, err)
	}

	rec := g.send("admin", http.MethodPost, geoAdminPath+"/areas", `{"kind":"catalog","region_id":"malta","features":["osm_data"]}`)
	var created time.Time
	if err := g.owner.QueryRow(maps, `SELECT created_at FROM geo_areas WHERE id = 'malta'`).Scan(&created); err != nil {
		t.Fatalf("add an area: %d %.300s, %v", rec.Code, rec.Body, err)
	}
	change := func(id string) (string, error) {
		job := job(geodata.ChangeAreaKey)
		return job, run(geodata.ChangeAreaKey, job, geodata.ChangeAreaParams{AreaID: id, AreaCreatedAt: created, AutoUpdate: new(bool)})
	}
	applied, err := change("malta")
	if err != nil {
		t.Errorf("planned change: %v", err)
	}
	var marked bool
	if err := g.owner.QueryRow(maps, `SELECT COALESCE(metadata, '{}') <> '{}' FROM background_jobs WHERE id = $1`, applied).Scan(&marked); err != nil || !marked {
		t.Errorf("planned change marked as applied: %v, %v", marked, err)
	}
	_, err = change("missing")
	if skipped, ok := errors.AsType[*tasks.SkippedError](err); !ok || skipped.Reason != geodata.SkipAreaGone {
		t.Errorf("planned change of a missing area: %v", err)
	}
}
