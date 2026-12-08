package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/observability"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// --- fakes -----------------------------------------------------------------

type nopUpdateReporter struct {
	mu         sync.Mutex
	units      []string
	limits     []time.Duration
	messages   []string
	lastParams map[string]map[string]any // message code → params of its last call
}

func (r *nopUpdateReporter) SetPhase(string)     {}
func (r *nopUpdateReporter) SetTotal(int64)      {}
func (r *nopUpdateReporter) SetProgress(int64)   {}
func (r *nopUpdateReporter) PauseDiskGuard(bool) {}
func (r *nopUpdateReporter) SetMessage(code string, params map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, code)
	if r.lastParams == nil {
		r.lastParams = map[string]map[string]any{}
	}
	r.lastParams[code] = params
}
func (r *nopUpdateReporter) BeginUnit(label string, limit time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.units = append(r.units, label)
	r.limits = append(r.limits, limit)
}

// fakeUpdateBackend records imports and lets a test intervene in them.
type fakeUpdateBackend struct {
	mu       sync.Mutex
	imported map[string][]string // region → categories
	enriched []string
	onImport func(ctx context.Context, regionID string) bool
	onEnrich func(ctx context.Context, regionID string)
}

func (b *fakeUpdateBackend) Region(regionID string) (osmregions.Region, bool) {
	return osmregions.Region{ID: regionID, Label: regionID, Continent: "test"}, true
}

func (b *fakeUpdateBackend) Patch(_ context.Context, _, _ string, lastSeq int) (int, error) {
	return lastSeq + 5, nil
}

func (b *fakeUpdateBackend) Import(ctx context.Context, reg osmregions.Region, cfg osmregions.PipelineConfig, _ osmregions.ProgressReporter) bool {
	b.mu.Lock()
	b.imported[reg.ID] = slices.Clone(cfg.Categories)
	b.mu.Unlock()
	if b.onImport != nil {
		return b.onImport(ctx, reg.ID)
	}
	return true
}

func (b *fakeUpdateBackend) Enrich(ctx context.Context, regionFilter string, _ osmregions.ProgressReporter) {
	b.mu.Lock()
	b.enriched = append(b.enriched, regionFilter)
	b.mu.Unlock()
	if b.onEnrich != nil {
		b.onEnrich(ctx, regionFilter)
	}
}

func useFakeUpdateBackend(t *testing.T, b *fakeUpdateBackend) {
	t.Helper()
	osmUpdateBackendOverride = func(*Handler) osmUpdateBackend { return b }
	t.Cleanup(func() { osmUpdateBackendOverride = nil })
}

// --- pure rules ------------------------------------------------------------

// --- database integration --------------------------------------------------

func osmUpdateTestHandler(t *testing.T, pool *pgxpool.Pool) *Handler {
	t.Helper()
	return &Handler{DB: &database.DB{Pool: pool}, Config: &HandlerConfig{
		DeploymentProfile:       "full",
		DeploymentProfileSource: "env",
		StorageMode:             "local",
		StorageBackend:          "local",
		OSMDataDir:              t.TempDir(),
	}}
}

// seedUpdateRegion inserts a synthetic imported, patchable region with a
// PBF file in dir and returns it as loaded by the update.
func seedUpdateRegion(t *testing.T, pool *pgxpool.Pool, dir, regionID string, categories []string, importedAt time.Time) osmUpdateRegion {
	t.Helper()
	ctx := context.Background()
	pbf := filepath.Join(dir, regionID+"-latest.osm.pbf")
	if err := os.WriteFile(pbf, []byte("pbf"), 0o600); err != nil {
		t.Fatalf("write pbf: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_import_regions WHERE region_id = $1`, regionID)
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_import_regions (region_id, label, continent, categories, status, imported_at,
		                                replication_url, pbf_path, last_sequence_number, pbf_size_bytes)
		VALUES ($1, $1, 'test', $2, 'imported', $3, 'https://replication.invalid/', $4, 100, 3)`,
		regionID, categories, importedAt, pbf); err != nil {
		t.Fatalf("insert region %s: %v", regionID, err)
	}
	r, err := scanOSMUpdateRegion(pool.QueryRow(ctx, `SELECT `+osmUpdateRegionColumns+` FROM osm_import_regions WHERE region_id = $1`, regionID))
	if err != nil {
		t.Fatalf("load region %s: %v", regionID, err)
	}
	return r
}

func TestUpdateRegionsImportsEachRegionWithOwnCategories(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	ctx := context.Background()
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Second)

	a := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-a-"+suffix, []string{"summit", "pass"}, past)
	b := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-b-"+suffix, []string{"shelter"}, past)

	backend := &fakeUpdateBackend{imported: map[string][]string{}}
	useFakeUpdateBackend(t, backend)

	rep := &nopUpdateReporter{}
	outcomes, err := h.updateRegions(ctx, []osmUpdateRegion{a, b}, rep, updateRegionsOptions{})
	if err != nil {
		t.Fatalf("updateRegions: %v", err)
	}
	if len(outcomes) != 2 || outcomes[0].failed() || outcomes[1].failed() {
		t.Fatalf("outcomes = %+v, want two updated regions", outcomes)
	}
	if got := backend.imported[a.RegionID]; !slices.Equal(got, []string{"summit", "pass"}) {
		t.Fatalf("region a imported with %v", got)
	}
	if got := backend.imported[b.RegionID]; !slices.Equal(got, []string{"shelter"}) {
		t.Fatalf("region b imported with %v", got)
	}
	if !slices.Equal(backend.enriched, []string{a.RegionID, b.RegionID}) {
		t.Fatalf("enriched = %v, want each region on its own", backend.enriched)
	}
	if !slices.Equal(rep.units, []string{a.RegionID, b.RegionID}) {
		t.Fatalf("units = %v", rep.units)
	}
	for _, id := range []string{a.RegionID, b.RegionID} {
		var seq int
		var updated *time.Time
		var dur *int
		if err := pool.QueryRow(ctx, `
			SELECT last_sequence_number, last_updated_at, update_duration_s
			FROM osm_import_regions WHERE region_id = $1`, id).Scan(&seq, &updated, &dur); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if seq != 105 || updated == nil || dur == nil {
			t.Fatalf("region %s: seq=%d last_updated_at=%v update_duration_s=%v; want 105, set, set", id, seq, updated, dur)
		}
	}
}

func TestUpdateRegionStoppedImportKeepsRegionState(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	suffix := uuid.NewString()[:8]
	past := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	region := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-stop-"+suffix, []string{"summit"}, past)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	stopCause := errors.New("shutdown")
	backend := &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(_ context.Context, regionID string) bool {
		// What the pipeline writes when an import starts, then the stop.
		if _, err := pool.Exec(context.Background(), `
			UPDATE osm_import_regions SET status = 'importing', imported_at = now() WHERE region_id = $1`, regionID); err != nil {
			t.Errorf("mark importing: %v", err)
		}
		cancel(stopCause)
		return false
	}}
	useFakeUpdateBackend(t, backend)

	out, err := h.updateRegion(ctx, region, &nopUpdateReporter{})
	if err == nil || !out.Stopped || out.Result != regionImportFailed {
		t.Fatalf("updateRegion = (%+v, %v), want a stopped import", out, err)
	}
	var status string
	var importedAt time.Time
	if err := pool.QueryRow(context.Background(), `
		SELECT status, imported_at FROM osm_import_regions WHERE region_id = $1`, region.RegionID).
		Scan(&status, &importedAt); err != nil {
		t.Fatalf("read region: %v", err)
	}
	if status != "imported" || !importedAt.Equal(past) {
		t.Fatalf("region after stopped import: status=%s imported_at=%v, want imported and %v", status, importedAt, past)
	}
}

// A region whose enrichment was stopped after its reimport is not done: it
// must neither be passed over by the continuation nor look fresh.
func TestUpdateRegionStoppedEnrichmentRestoresRegionTimes(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	past := time.Now().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	region := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-enr-"+uuid.NewString()[:8], []string{"summit"}, past)

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	backend := &fakeUpdateBackend{imported: map[string][]string{},
		onImport: func(_ context.Context, regionID string) bool {
			// What the pipeline writes when a reimport starts.
			if _, err := pool.Exec(context.Background(), `UPDATE osm_import_regions SET imported_at = now() WHERE region_id = $1`, regionID); err != nil {
				t.Errorf("mark imported: %v", err)
			}
			return true
		},
		onEnrich: func(context.Context, string) { cancel(errors.New("shutdown")) },
	}
	useFakeUpdateBackend(t, backend)

	out, err := h.updateRegion(ctx, region, &nopUpdateReporter{})
	if err == nil || !out.Stopped || out.Result != regionEnrichmentFailed {
		t.Fatalf("updateRegion = (%+v, %v), want a stopped enrichment", out, err)
	}
	var importedAt time.Time
	var lastUpdated *time.Time
	if err := pool.QueryRow(context.Background(), `
		SELECT imported_at, last_updated_at FROM osm_import_regions WHERE region_id = $1`, region.RegionID).
		Scan(&importedAt, &lastUpdated); err != nil {
		t.Fatalf("read region: %v", err)
	}
	if !importedAt.Equal(past) || lastUpdated != nil {
		t.Fatalf("after stopped enrichment: imported_at=%v last_updated_at=%v, want %v and null", importedAt, lastUpdated, past)
	}
	if osmRegionFresh(osmUpdateRegion{ImportedAt: importedAt, LastUpdatedAt: lastUpdated}, 7*24*time.Hour, time.Now()) {
		t.Fatal("region looks fresh after its enrichment was stopped")
	}
}

func TestUpdateRegionFailedImportMarksRegionFailed(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	region := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-fail-"+uuid.NewString()[:8], []string{"summit"}, time.Now().Add(-time.Hour))
	useFakeUpdateBackend(t, &fakeUpdateBackend{imported: map[string][]string{}, onImport: func(context.Context, string) bool { return false }})

	if _, err := h.updateRegion(context.Background(), region, &nopUpdateReporter{}); err == nil {
		t.Fatal("updateRegion succeeded, want failure")
	}
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM osm_import_regions WHERE region_id = $1`, region.RegionID).Scan(&status); err != nil {
		t.Fatalf("read region: %v", err)
	}
	if status != "failed" {
		t.Fatalf("status = %s, want failed", status)
	}
}

// --- osm-schedule ----------------------------------------------------------

// osmScheduleTestLock serializes tests that change the built-in schedule row.
const osmScheduleTestLock = "skadia.test.osm_update_schedule"

// osmScheduleTestEngine builds an engine on the test database whose
// catalogue holds the scheduled OSM update; it is never started.
func osmScheduleTestEngine(t *testing.T, pool *pgxpool.Pool, h *Handler) *tasks.Engine {
	t.Helper()
	cat := tasks.NewCatalog()
	st := settings.NewStoreForTest(map[string]string{})
	cat.Register(h.OSMUpdateTaskDefinition(st))
	e, err := tasks.New(pool, tasks.Config{
		WorkerID:    "osm-schedule-test-" + strings.ReplaceAll(uuid.NewString()[:8], "-", ""),
		Hostname:    "test-host",
		DatabaseURL: testdb.RequireSafeDSN(t),
		Catalog:     cat,
		Settings:    st,
		Metrics:     observability.NewTaskMetrics(prometheus.NewRegistry()),
	}, tasks.Hooks{})
	if err != nil {
		t.Fatalf("tasks.New: %v", err)
	}
	return e
}

func TestOSMScheduleMapsToBuiltinSchedule(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	h.OSMSchedules = osmScheduleTestEngine(t, pool, h)
	ctx := context.Background()

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer lockConn.Release()
	if _, err := lockConn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, osmScheduleTestLock); err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer lockConn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, osmScheduleTestLock)

	// Keep the row and restore it afterwards.
	var saved []byte
	if err := pool.QueryRow(ctx, `SELECT to_jsonb(s) FROM task_schedules s WHERE builtin_key = $1`, osmUpdateScheduleKey).Scan(&saved); err != nil {
		t.Fatalf("built-in schedule missing: %v", err)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), `
			UPDATE task_schedules s SET (kind, cal_frequency, cal_every, cal_anchor, cal_weekday, cal_day, cal_time,
			                             timezone, enabled, next_run_at, next_trigger, interval_seconds) =
			  (SELECT kind, cal_frequency, cal_every, cal_anchor, cal_weekday, cal_day, cal_time,
			          timezone, enabled, next_run_at, next_trigger, interval_seconds
			     FROM jsonb_populate_record(NULL::task_schedules, $2::jsonb))
			WHERE builtin_key = $1`, osmUpdateScheduleKey, saved)
		if err != nil {
			t.Errorf("restore schedule: %v", err)
		}
	})
	// Start from a known calendar timing without a pending request.
	if _, err := pool.Exec(ctx, `
		UPDATE task_schedules SET kind = 'calendar', cal_frequency = 'weekly', cal_every = 1, cal_anchor = NULL,
		       cal_weekday = 1, cal_day = NULL, cal_time = '03:00', timezone = 'UTC', enabled = true,
		       next_run_at = NULL, next_trigger = NULL
		WHERE builtin_key = $1`, osmUpdateScheduleKey); err != nil {
		t.Fatalf("reset schedule: %v", err)
	}

	get := func() osmScheduleBody {
		t.Helper()
		rec := httptest.NewRecorder()
		h.GetOSMSchedule(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/osm-schedule", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET status %d: %s", rec.Code, rec.Body.String())
		}
		var body osmScheduleBody
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return body
	}
	post := func(body string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		h.SetOSMSchedule(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/osm-schedule", strings.NewReader(body)))
		return rec.Code
	}
	type row struct {
		Enabled   bool
		Frequency *string
		Every     int
		Anchor    *time.Time
		Weekday   *int
		Day       *int
		Hour      int
		NextRun   *time.Time
	}
	read := func() row {
		t.Helper()
		var r row
		if err := pool.QueryRow(ctx, `
			SELECT enabled, cal_frequency, cal_every, cal_anchor::timestamptz, cal_weekday, cal_day,
			       EXTRACT(HOUR FROM cal_time)::int, next_run_at
			FROM task_schedules WHERE builtin_key = $1`, osmUpdateScheduleKey).
			Scan(&r.Enabled, &r.Frequency, &r.Every, &r.Anchor, &r.Weekday, &r.Day, &r.Hour, &r.NextRun); err != nil {
			t.Fatalf("read schedule: %v", err)
		}
		return r
	}

	// A new timing gets its next run at once (no wait for a repair pass).
	if code := post(`{"interval":"weekly","weekday":3,"day":1,"hour":4}`); code != http.StatusOK {
		t.Fatalf("POST weekly = %d", code)
	}
	r := read()
	if !r.Enabled || r.Frequency == nil || *r.Frequency != "weekly" || *r.Weekday != 3 || r.Hour != 4 || r.NextRun == nil {
		t.Fatalf("after weekly: %+v", r)
	}
	if r.NextRun.UTC().Weekday() != time.Wednesday || r.NextRun.UTC().Hour() != 4 {
		t.Fatalf("next run %v, want a Wednesday 04:00 UTC", r.NextRun)
	}
	if got := get(); got != (osmScheduleBody{Interval: "weekly", Weekday: 3, Day: 1, Hour: 4}) {
		t.Fatalf("GET after weekly = %+v", got)
	}

	// A rhythm of every 2 months set elsewhere reads as monthly; a write
	// through this API resets it to every month without anchor.
	if _, err := pool.Exec(ctx, `
		UPDATE task_schedules SET cal_frequency = 'monthly', cal_day = 15, cal_every = 2, cal_anchor = DATE '2026-01-01',
		       next_run_at = now() + interval '40 days'
		WHERE builtin_key = $1`, osmUpdateScheduleKey); err != nil {
		t.Fatalf("set every 2 months: %v", err)
	}
	if got := get(); got.Interval != "monthly" || got.Day != 15 || got.Custom {
		t.Fatalf("GET of every-2-months = %+v, want monthly day 15", got)
	}
	if code := post(`{"interval":"monthly","weekday":3,"day":15,"hour":4}`); code != http.StatusOK {
		t.Fatalf("POST monthly = %d", code)
	}
	r = read()
	if r.Every != 1 || r.Anchor != nil || r.NextRun == nil || r.NextRun.UTC().Day() != 15 ||
		time.Until(*r.NextRun) > 32*24*time.Hour {
		t.Fatalf("after monthly write: every=%d anchor=%v next_run_at=%v; want 1, nil, the next 15th", r.Every, r.Anchor, r.NextRun)
	}

	// Same timing again keeps the scheduled next run.
	kept := time.Now().Add(24 * time.Hour).Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `UPDATE task_schedules SET next_run_at = $2 WHERE builtin_key = $1`, osmUpdateScheduleKey, kept); err != nil {
		t.Fatalf("set next run: %v", err)
	}
	if code := post(`{"interval":"monthly","weekday":3,"day":15,"hour":4}`); code != http.StatusOK {
		t.Fatalf("POST same = %d", code)
	}
	if r = read(); r.NextRun == nil || !r.NextRun.Equal(kept) {
		t.Fatalf("unchanged timing moved next_run_at to %v, want %v", r.NextRun, kept)
	}

	// manual disables the schedule; the monthly rhythm keeps its day and the
	// new hour.
	if code := post(`{"interval":"manual","weekday":2,"day":20,"hour":5}`); code != http.StatusOK {
		t.Fatalf("POST manual = %d", code)
	}
	if r = read(); r.Enabled || r.NextRun != nil {
		t.Fatalf("after manual: %+v", r)
	}
	if got := get(); got.Interval != "manual" || got.Day != 20 || got.Hour != 5 || got.Custom {
		t.Fatalf("GET after manual = %+v", got)
	}

	// Timings set under the scheduled jobs that the contract cannot express
	// read as the closest of weekly and monthly, marked custom.
	for _, tc := range []struct {
		name, set string
		want      string
	}{
		{"daily", `kind = 'calendar', cal_frequency = 'daily', interval_seconds = NULL`, "weekly"},
		{"interval of 3 days", `kind = 'interval', interval_seconds = 3 * 86400`, "weekly"},
		{"interval of 30 days", `kind = 'interval', interval_seconds = 30 * 86400`, "monthly"},
	} {
		if _, err := pool.Exec(ctx, `UPDATE task_schedules SET enabled = true, `+tc.set+` WHERE builtin_key = $1`, osmUpdateScheduleKey); err != nil {
			t.Fatalf("%s: set: %v", tc.name, err)
		}
		if got := get(); got.Interval != tc.want || !got.Custom {
			t.Fatalf("%s: GET = %+v, want %s custom", tc.name, got, tc.want)
		}
	}
	// A write replaces such a timing with the calendar rhythm.
	if code := post(`{"interval":"weekly","weekday":5,"day":1,"hour":2}`); code != http.StatusOK {
		t.Fatalf("POST weekly over interval = %d", code)
	}
	if got := get(); got != (osmScheduleBody{Interval: "weekly", Weekday: 5, Day: 1, Hour: 2}) {
		t.Fatalf("GET after replacing the interval = %+v", got)
	}

	if code := post(`{"interval":"weekly","weekday":9,"day":1,"hour":4}`); code != http.StatusBadRequest {
		t.Fatalf("POST invalid weekday = %d, want 400", code)
	}
	if code := post(`{"interval":"daily","weekday":1,"day":1,"hour":4}`); code != http.StatusBadRequest {
		t.Fatalf("POST daily = %d, want 400", code)
	}
}

func TestOSMScheduleWithoutEngine(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	prev := tasks.Default()
	tasks.SetDefault(nil)
	t.Cleanup(func() { tasks.SetDefault(prev) })
	rec := httptest.NewRecorder()
	h.SetOSMSchedule(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/osm-schedule",
		strings.NewReader(`{"interval":"weekly","weekday":1,"day":1,"hour":3}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503 without an engine", rec.Code)
	}
}

// --- geodata slot ----------------------------------------------------------

func TestOSMHandlersRefuseWhileGeodataSlotBusy(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	ctx := context.Background()
	if busy, err := database.GeodataSlotBusy(ctx, pool); err != nil || busy {
		t.Fatalf("precondition: geodata slot busy=%v err=%v", busy, err)
	}
	suffix := uuid.NewString()[:8]
	region := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-busy-"+suffix, []string{"summit"}, time.Now())

	holder := "geodata-holder-" + suffix
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, holder)
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO background_jobs (user_id, job_type, status) VALUES ($1, 'osm_import', 'running')`, holder); err != nil {
		t.Fatalf("seed running import: %v", err)
	}

	admin := "admin-" + suffix
	for _, tc := range []struct {
		name string
		call func(w http.ResponseWriter, r *http.Request)
		req  *http.Request
	}{
		{"region update", h.TriggerOSMRegionUpdate, withRouteParam(httptest.NewRequest(http.MethodPost, "/", nil), "regionID", region.RegionID)},
		{"update all", h.BatchUpdateAllRegions, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))},
		{"delete region", h.DeleteOSMRegion, withRouteParam(httptest.NewRequest(http.MethodDelete, "/", nil), "regionID", region.RegionID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.call(rec, withUserCtx(tc.req, admin))
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
			}
		})
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM osm_import_regions WHERE region_id = $1`, region.RegionID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("region rows after refused delete = %d (%v), want 1", n, err)
	}
}

// A client that goes away does not abort the deletion of a region halfway.
func TestDeleteOSMRegionSurvivesClientDisconnect(t *testing.T) {
	pool := testdb.Open(t)
	h := osmUpdateTestHandler(t, pool)
	ctx := context.Background()
	if busy, err := database.GeodataSlotBusy(ctx, pool); err != nil || busy {
		t.Fatalf("precondition: geodata slot busy=%v err=%v", busy, err)
	}
	region := seedUpdateRegion(t, pool, h.Config.OSMDataDir, "upd-del-"+uuid.NewString()[:8], []string{"summit"}, time.Now())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE job_type = 'osm_delete' AND entity_id = $1`, region.RegionID)
	})

	// Hold the deletion at its first statement until the client is gone.
	lockTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer lockTx.Rollback(context.Background())
	if _, err := lockTx.Exec(ctx, `LOCK TABLE osm_way_regions IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock: %v", err)
	}

	reqCtx, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	req := withRouteParam(httptest.NewRequest(http.MethodDelete, "/", nil).WithContext(reqCtx), "regionID", region.RegionID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.DeleteOSMRegion(httptest.NewRecorder(), withUserCtx(req, "admin-"+uuid.NewString()[:8]))
	}()

	// Wait until the job row exists and the deletion waits on the lock.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM background_jobs WHERE job_type = 'osm_delete' AND entity_id = $1 AND status = 'running')
			   AND EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query ILIKE '%_clear_way_ids%')`,
			region.RegionID).Scan(&waiting); err != nil {
			t.Fatalf("poll: %v", err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deletion did not reach its first statement")
		}
		time.Sleep(20 * time.Millisecond)
	}
	disconnect()
	time.Sleep(100 * time.Millisecond) // let a request-bound statement see the cancellation
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("release lock: %v", err)
	}
	<-done

	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM osm_import_regions WHERE region_id = $1`, region.RegionID).Scan(&n); err != nil {
		t.Fatalf("count region: %v", err)
	}
	var status string
	var errText *string
	if err := pool.QueryRow(ctx, `SELECT status, error FROM background_jobs WHERE job_type = 'osm_delete' AND entity_id = $1`,
		region.RegionID).Scan(&status, &errText); err != nil {
		t.Fatalf("job row: %v", err)
	}
	if n != 0 || status != "completed" {
		t.Fatalf("after disconnect: region rows=%d job status=%s error=%v; want 0 and completed", n, status, errText)
	}
}
