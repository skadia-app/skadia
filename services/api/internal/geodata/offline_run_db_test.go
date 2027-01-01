package geodata

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Harness: the offline map builder on a test transaction, a local store in
// a temp directory and a synthetic upstream host
// ---------------------------------------------------------------------------

// Areas of the tests: omA and omB lie in cell 6/34/22, omWide reaches
// from it into 6/35/22, omEast lies in 6/35/22 only, omRow spans
// 6/34/22-6/36/22.
var (
	omA    = BBox{MinLon: 12, MinLat: 46, MaxLon: 13, MaxLat: 47}
	omB    = BBox{MinLon: 14, MinLat: 46, MaxLon: 15, MaxLat: 47}
	omWide = BBox{MinLon: 16, MinLat: 46, MaxLon: 18, MaxLat: 47}
	omEast = BBox{MinLon: 20, MinLat: 46, MaxLon: 21, MaxLat: 47}
	omRow  = BBox{MinLon: 12, MinLat: 46, MaxLon: 24, MaxLat: 47}

	cellW = offlinemap.CellID{X: 34, Y: 22}
	cellE = offlinemap.CellID{X: 35, Y: 22}
	cellF = offlinemap.CellID{X: 36, Y: 22}
)

// omFirst and omSecond are cellW and cellE in the order the builder takes
// them (tile id order).
var omFirst, omSecond = func() (offlinemap.CellID, offlinemap.CellID) {
	cs := []offlinemap.CellID{cellW, cellE}
	offlinemap.SortCells(cs)
	return cs[0], cs[1]
}()

// omOldBuild is an old Monday build served besides the current ones: cells
// built from it are older than any refresh age.
const omOldBuild = "20250106"

type omSettings map[string]string

func (s omSettings) Get(key string) settings.CachedSetting {
	return settings.CachedSetting{Value: s[key]}
}

type omHarness struct {
	t     *testing.T
	ctx   context.Context
	tx    pgx.Tx
	dir   string
	store offlinemap.Store
	host  *offlineHost
	up    *offlinemap.Upstream
	b     *OfflineBuilder
	rep   *recReporter

	monday, latest string // the served Monday build (Resolve) and the newest served build
	archive        []byte

	mu            sync.Mutex
	window        func() bool
	disk          func(tasks.DiskNeed) tasks.DiskCheck
	settings      omSettings
	requests      []tasks.RequestMode
	invalidations int
	afterRuns     int
	sleeps        []time.Duration
	// onPut runs before each Store.Put of the builder.
	onPut func(key string)
	// lastJob is the job of the latest runCtx.
	lastJob string
}

// hookStore lets a test act between a build and its publish.
type hookStore struct {
	offlinemap.Store
	h *omHarness
}

func (s hookStore) Put(ctx context.Context, key, path string) error {
	if s.h.onPut != nil {
		s.h.onPut(key)
	}
	return s.Store.Put(ctx, key, path)
}

func newOmHarness(t *testing.T) *omHarness {
	t.Helper()
	tx := storeTestTx(t)
	clearOfflineAreas(t, tx)
	ctx := context.Background()
	var dbNow time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	// The upstream clock is the next Wednesday: the newest build is that
	// day, the Monday build two days before; both are younger than any
	// refresh age at the database's clock.
	wed := dbNow.UTC().Truncate(24 * time.Hour)
	for wed.Weekday() != time.Wednesday {
		wed = wed.AddDate(0, 0, 1)
	}
	h := &omHarness{t: t, ctx: ctx, tx: tx, dir: t.TempDir(), rep: &recReporter{}, settings: omSettings{},
		monday: wed.AddDate(0, 0, -2).Format("20060102"), latest: wed.Format("20060102")}
	var cells []offlinemap.CellID
	for x := uint32(33); x <= 37; x++ {
		for y := uint32(21); y <= 23; y++ {
			cells = append(cells, offlinemap.CellID{X: x, Y: y})
		}
	}
	h.archive = synthOfflineArchive(t, cells, 10, "4.15.2")
	h.host = newOfflineHost(t)
	for _, b := range []string{h.monday, h.latest, omOldBuild} {
		h.host.set(b, h.archive)
	}
	up, err := offlinemap.NewUpstream(offlinemap.UpstreamConfig{
		BaseURL: h.host.srv.URL, Client: h.host.srv.Client(),
		Now:         func() time.Time { return wed.Add(12 * time.Hour) },
		Sleep:       func(context.Context, time.Duration) error { return nil },
		BackoffBase: time.Millisecond, BackoffMax: time.Millisecond, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.up = up
	local, err := offlinemap.NewLocalStore(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	h.store = hookStore{Store: local, h: h}
	h.b = NewOfflineBuilder(OfflineConfig{
		DB: tx, Store: h.store, ScratchDir: offlinemap.ScratchDir(h.dir), Upstream: up,
		Settings: OfflineSettings{Source: h.settings},
		Request: func(_ context.Context, mode tasks.RequestMode) error {
			h.mu.Lock()
			h.requests = append(h.requests, mode)
			h.mu.Unlock()
			return nil
		},
		Invalidate: func() { h.mu.Lock(); h.invalidations++; h.mu.Unlock() },
		AfterRun: func(context.Context, Querier) error {
			h.mu.Lock()
			h.afterRuns++
			h.mu.Unlock()
			return nil
		},
		WindowOpen: func() bool {
			if h.window != nil {
				return h.window()
			}
			return true
		},
		CheckDisk: func(_ context.Context, need tasks.DiskNeed) tasks.DiskCheck {
			if h.disk != nil {
				return h.disk(need)
			}
			return tasks.DiskCheck{OK: true}
		},
		// Waiting for the grace: the time passes at once.
		Sleep: func(ctx context.Context, d time.Duration) error {
			h.sleeps = append(h.sleeps, d)
			h.exec(`UPDATE geo_offline_garbage SET superseded_at = superseded_at - interval '11 minutes'`)
			return nil
		},
	})
	return h
}

func (h *omHarness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.tx.Exec(h.ctx, q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

// newJob inserts a background job row of the offline map in status.
func (h *omHarness) newJob(status, errText string) string {
	h.t.Helper()
	id := uuid.NewString()
	var errArg any
	if errText != "" {
		errArg = errText
	}
	h.exec(`INSERT INTO background_jobs (id, user_id, job_type, status, task_key, error, started_at)
	        VALUES ($1, 'system', $2, $3, $4, $5, now())`, id, "om_test_"+id[:8], status, OfflineMapKey, errArg)
	return id
}

func (h *omHarness) setJob(id, status, errText string) {
	h.t.Helper()
	var errArg any
	if errText != "" {
		errArg = errText
	}
	h.exec(`UPDATE background_jobs SET status = $2, error = $3 WHERE id = $1::uuid`, id, status, errArg)
}

// runCtx runs the builder once as a new job: manual = an admin's request.
func (h *omHarness) runCtx(ctx context.Context, manual bool) error {
	h.t.Helper()
	id := h.newJob("running", "")
	h.lastJob = id
	trig := tasks.TriggerSchedule
	if manual {
		trig = tasks.TriggerManual
	}
	err := h.b.Run(ctx, tasks.RunContext{JobID: id, Reporter: h.rep, TriggeredBy: trig})
	end := "completed"
	errText := ""
	if err != nil {
		end, errText = "failed", err.Error()
		if errors.Is(err, tasks.ErrCauseShutdown) {
			errText = "shutdown"
		}
	}
	h.setJob(id, end, errText)
	return err
}

func (h *omHarness) run(manual bool) error { return h.runCtx(h.ctx, manual) }

func (h *omHarness) mustRun(manual bool) {
	h.t.Helper()
	if err := h.run(manual); err != nil {
		h.t.Fatalf("run: %v", err)
	}
}

func (h *omHarness) area(id string, bbox BBox, detail int, auto bool) {
	h.t.Helper()
	if _, err := CreateArea(h.ctx, h.tx, offlineTestArea(id, bbox, detail, auto), ActionOptions{IgnoreDisk: true}); err != nil {
		h.t.Fatalf("create %s: %v", id, err)
	}
}

func (h *omHarness) rows() map[string]*offlineCellRow {
	h.t.Helper()
	rows, err := loadOfflineCells(h.ctx, h.tx)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *omHarness) row(name string) *offlineCellRow {
	h.t.Helper()
	return h.rows()[name]
}

func (h *omHarness) state() offlineState {
	h.t.Helper()
	st, err := loadOfflineState(h.ctx, h.tx)
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

func (h *omHarness) rev() int64 {
	h.t.Helper()
	rev, err := offlinemap.LoadManifestRev(h.ctx, h.tx)
	if err != nil {
		h.t.Fatal(err)
	}
	return rev
}

func (h *omHarness) garbage() []string {
	h.t.Helper()
	rows, err := h.tx.Query(h.ctx, `SELECT key FROM geo_offline_garbage ORDER BY key`)
	if err != nil {
		h.t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	return keys
}

func (h *omHarness) objects() []string {
	h.t.Helper()
	objs, err := h.store.List(h.ctx, "")
	if err != nil {
		h.t.Fatal(err)
	}
	var keys []string
	for _, o := range objs {
		keys = append(keys, o.Key)
	}
	slices.Sort(keys)
	return keys
}

// built returns the build of a published cell ("" when it has no key).
func (h *omHarness) built(name string) string {
	h.t.Helper()
	r := h.row(name)
	if r == nil || r.Key == nil {
		return ""
	}
	return *r.Build
}

func (h *omHarness) scratchFiles() []string {
	h.t.Helper()
	entries, err := os.ReadDir(offlinemap.ScratchDir(h.dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// units returns the cell labels of the units reported since the last
// reset (without the wait for the garbage at the end).
func (h *omHarness) units() []string {
	h.rep.mu.Lock()
	defer h.rep.mu.Unlock()
	var out []string
	for _, u := range h.rep.units {
		if u == "garbage" {
			continue
		}
		if len(out) == 0 || out[len(out)-1] != u {
			out = append(out, u)
		}
	}
	return out
}

func (h *omHarness) resetUnits() {
	h.rep.mu.Lock()
	h.rep.units, h.rep.limits, h.rep.msgs = nil, nil, nil
	h.rep.mu.Unlock()
}

func errCode(r *offlineCellRow) string {
	if r == nil || r.Err == nil {
		return ""
	}
	return r.Err.Code
}

// ---------------------------------------------------------------------------
// Builds, publish, resume
// ---------------------------------------------------------------------------

func TestOfflineRun_BuildsPublishesAndResumes(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.area("om-wide", omWide, 9, true)
	rev0 := h.rev()

	h.mustRun(true)
	// Overview first, then the cells in tile id order.
	if u := h.units(); !slices.Equal(u, []string{"overview", omFirst.String(), omSecond.String()}) {
		t.Fatalf("units = %v", u)
	}
	st := h.state()
	if st.TargetBuild == nil || *st.TargetBuild != h.monday || st.TargetSchema == nil || *st.TargetSchema != "4.15.2" ||
		st.MoveSince != nil {
		t.Fatalf("initial target = %v %v move %v", st.TargetBuild, st.TargetSchema, st.MoveSince)
	}
	for _, name := range []string{"overview", cellW.String(), cellE.String()} {
		r := h.row(name)
		if r == nil || r.Key == nil || *r.Build != h.monday || r.Err != nil || r.WorkingJobID != nil || r.BuiltAt == nil {
			t.Fatalf("%s = %+v", name, r)
		}
		k, err := offlinemap.ParseKey(*r.Key)
		if err != nil || k.CellName() != name || k.Build != h.monday {
			t.Fatalf("%s key %q: %v", name, *r.Key, err)
		}
	}
	d, err := DesiredOffline(h.ctx, h.tx)
	if err != nil {
		t.Fatal(err)
	}
	w := h.row(cellW.String())
	want := d.Cells[cellW]
	if *w.Fingerprint != want.Fingerprint(offlinemap.SchemaMajor) || !slices.Equal(w.Inputs, want.InputRefs()) || len(w.Inputs) != 2 {
		t.Fatalf("cell inputs %v fingerprint %s", w.Inputs, *w.Fingerprint)
	}
	if ov := h.row("overview"); *ov.Fingerprint != overviewFingerprint() || len(ov.Inputs) != 0 {
		t.Fatalf("overview inputs %v", ov.Inputs)
	}
	var origins []string
	rows, _ := h.tx.Query(h.ctx, `SELECT DISTINCT origin FROM geo_offline_cells`)
	origins, _ = pgx.CollectRows(rows, pgx.RowTo[string])
	if !slices.Equal(origins, []string{"upstream"}) {
		t.Fatalf("origins = %v", origins)
	}
	// Each publish reserves a revision and bumps it once more.
	if got := h.rev(); got != rev0+6 {
		t.Fatalf("manifest rev %d, want %d", got, rev0+6)
	}
	if len(h.objects()) != 3 || len(h.garbage()) != 0 || h.invalidations != 1 || len(h.scratchFiles()) != 0 {
		t.Fatalf("objects %v garbage %v invalidations %d scratch %v", h.objects(), h.garbage(), h.invalidations, h.scratchFiles())
	}
	if h.afterRuns != 1 {
		t.Fatalf("after-run hook called %d times", h.afterRuns)
	}
	m, err := offlinemap.LoadManifest(h.ctx, h.tx)
	if err != nil || !m.Managed() || len(m.Cells) != 2 || m.MaxZoom() != 9 {
		t.Fatalf("manifest %+v: %v", m, err)
	}

	// A run after it (as after a restart) skips everything published: no
	// unit, no upstream request; the hook is called at its end again.
	gets, _, _ := h.host.counts()
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); len(u) != 0 {
		t.Fatalf("second run units = %v", u)
	}
	if g, _, _ := h.host.counts(); g != gets {
		t.Fatalf("second run sent %d GETs", g-gets)
	}
	if h.rev() != rev0+6 || h.afterRuns != 2 {
		t.Fatalf("second run: rev %d after-run hook calls %d", h.rev(), h.afterRuns)
	}
}

// jobMetadata returns the metadata of job id.
func (h *omHarness) jobMetadata(id string) map[string]any {
	h.t.Helper()
	var meta map[string]any
	if err := h.tx.QueryRow(h.ctx, `SELECT COALESCE(metadata, '{}'::jsonb) FROM background_jobs WHERE id = $1::uuid`, id).
		Scan(&meta); err != nil {
		h.t.Fatal(err)
	}
	return meta
}

// The run's job records what it read from the upstream, what the budget
// counted and the cells it built.
func TestOfflineRun_RecordsItsFiguresInTheJob(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 10, true)
	h.area("om-wide", omWide, 9, true)
	figures := func() (downloaded, budget, spent, cells float64, overview bool) {
		t.Helper()
		m := h.jobMetadata(h.lastJob)
		var ok [5]bool
		downloaded, ok[0] = m["downloaded_bytes"].(float64)
		budget, ok[1] = m["budget_bytes"].(float64)
		spent, ok[2] = m["budget_spent_bytes"].(float64)
		cells, ok[3] = m["cells_built"].(float64)
		overview, ok[4] = m["overview_built"].(bool)
		if ok != [5]bool{true, true, true, true, true} {
			t.Fatalf("job metadata = %v", m)
		}
		return
	}

	// The first build (an admin change, not budgeted): the overview and
	// two cells, downloaded.
	_, _, served := h.host.counts()
	h.mustRun(true)
	_, _, servedAfter := h.host.counts()
	downloaded, _, spent, cells, overview := figures()
	if downloaded <= 0 || downloaded > float64(servedAfter-served) || spent != 0 || cells != 2 || !overview {
		t.Fatalf("first build: downloaded %v (upstream served %d), spent %v, cells %v, overview %v",
			downloaded, servedAfter-served, spent, cells, overview)
	}

	// Detail lowered: the cell is cut from its own archive, nothing read
	// from the upstream.
	h.exec(`UPDATE geo_areas SET offline_max_zoom = 8 WHERE id = 'om-a'`)
	h.mustRun(false)
	downloaded, _, spent, cells, overview = figures()
	if downloaded != 0 || spent != 0 || cells != 1 || overview {
		t.Fatalf("shrink: downloaded %v, spent %v, cells %v, overview %v", downloaded, spent, cells, overview)
	}

	// A shape change (cause refresh) spends the budget.
	h.exec(`UPDATE geo_areas SET max_lon = 17.5 WHERE id = 'om-wide'`)
	h.mustRun(false)
	downloaded, budget, spent, cells, overview := figures()
	if downloaded <= 0 || spent <= 0 || budget != float64(OfflineSettings{}.MoveBudgetBytes()) || cells < 1 || overview {
		t.Fatalf("refresh: downloaded %v, budget %v, spent %v, cells %v, overview %v", downloaded, budget, spent, cells, overview)
	}
}

// Each download updates the measured upstream throughput: the first sets
// it, later ones take a moving average.
func TestOfflineRun_MeasuresTheThroughput(t *testing.T) {
	h := newOmHarness(t)
	h.b.measureMinBytes = 1 // the synthetic archives are a few kilobytes
	h.area("om-a", omA, 8, true)
	h.area("om-wide", omWide, 9, true)
	h.mustRun(true)
	if bps := h.state().BytesPerSecond; bps == nil || *bps <= 0 {
		t.Fatalf("throughput after the downloads = %v", bps)
	}

	h.exec(`UPDATE geo_offline_state SET bytes_per_second = NULL`)
	r := h.testRun(h.newJob("running", ""))
	r.measure(h.ctx, 4000, 2*time.Second)
	if bps := h.state().BytesPerSecond; bps == nil || math.Abs(*bps-2000) > 1e-6 {
		t.Fatalf("first measurement = %v, want 2000", bps)
	}
	r.measure(h.ctx, 1000, time.Second)
	if bps := h.state().BytesPerSecond; bps == nil || math.Abs(*bps-1700) > 1e-6 ||
		r.plan.state.BytesPerSecond == nil || *r.plan.state.BytesPerSecond != *bps {
		t.Fatalf("moving average = %v (run %v), want 0.7*2000 + 0.3*1000", bps, r.plan.state.BytesPerSecond)
	}
}

func TestOfflineRun_ShrinkRemoveAndLastArea(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 10, true)
	h.area("om-b", omB, 8, true)
	h.mustRun(true)
	first := *h.row(cellW.String()).Key
	var tilesBefore int64
	if err := h.tx.QueryRow(h.ctx, `SELECT tile_count FROM geo_offline_cells WHERE cell = $1`, cellW.String()).Scan(&tilesBefore); err != nil {
		t.Fatal(err)
	}

	// Detail lowered: the cell is cut from its own archive, no upstream
	// byte is read.
	h.exec(`UPDATE geo_areas SET offline_max_zoom = 8 WHERE id = 'om-a'`)
	gets, heads, _ := h.host.counts()
	h.mustRun(false)
	if g, hd, _ := h.host.counts(); g != gets || hd != heads {
		t.Fatalf("shrink sent %d GETs, %d HEADs", g-gets, hd-heads)
	}
	r := h.row(cellW.String())
	var origin string
	var tiles int64
	if err := h.tx.QueryRow(h.ctx, `SELECT origin, tile_count FROM geo_offline_cells WHERE cell = $1`, cellW.String()).Scan(&origin, &tiles); err != nil {
		t.Fatal(err)
	}
	if *r.Key == first || *r.Build != h.monday || origin != "shrink" || tiles >= tilesBefore {
		t.Fatalf("shrunk cell key %s build %s origin %s tiles %d (before %d)", *r.Key, *r.Build, origin, tiles, tilesBefore)
	}
	// The superseded archive was collected after its grace (the run waited
	// for it).
	if len(h.sleeps) == 0 || slices.Contains(h.objects(), first) || len(h.garbage()) != 0 {
		t.Fatalf("sleeps %v objects %v garbage %v", h.sleeps, h.objects(), h.garbage())
	}

	// An area removed: the cell shrinks to the other.
	if _, err := RequestDelete(h.ctx, h.tx, "om-b", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.mustRun(false)
	if r := h.row(cellW.String()); len(r.Inputs) != 1 || r.Inputs[0].AreaID != "om-a" {
		t.Fatalf("inputs after removal = %v", r.Inputs)
	}

	// The last area removed: every key goes, the overview too.
	inv := h.invalidations
	if _, err := RequestDelete(h.ctx, h.tx, "om-a", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.mustRun(false)
	if rows := h.rows(); len(rows) != 0 {
		t.Fatalf("rows left: %v", rows)
	}
	if objs := h.objects(); len(objs) != 0 || len(h.garbage()) != 0 || h.invalidations != inv+1 {
		t.Fatalf("objects %v garbage %v invalidations %d", objs, h.garbage(), h.invalidations)
	}
	if m, err := offlinemap.LoadManifest(h.ctx, h.tx); err != nil || m.Managed() {
		t.Fatalf("manifest after the last area: %+v %v", m, err)
	}
}

// ---------------------------------------------------------------------------
// Claim and fencing
// ---------------------------------------------------------------------------

// testRun returns a run of the builder for job, with its plan loaded.
func (h *omHarness) testRun(job string) *offlineRun {
	h.t.Helper()
	r := &offlineRun{b: h.b, db: h.tx, rep: h.rep, jobID: job,
		sources: map[string]*offlinemap.Source{}, openErr: map[string]error{}}
	if err := r.load(h.ctx, false); err != nil {
		h.t.Fatal(err)
	}
	return r
}

// written builds the cell from the Monday build into the scratch
// directory, as a unit would before its publish.
func (h *omHarness) written(job string, w offlineWork) offlinemap.BuildResult {
	h.t.Helper()
	src, err := h.up.Open(h.ctx, h.monday)
	if err != nil {
		h.t.Fatal(err)
	}
	rel := offlinemap.OverviewRelevance()
	if !w.target.Overview {
		rel = w.spec.Relevance()
	}
	plan, err := offlinemap.PrepareCell(h.ctx, src, w.target, rel)
	if err != nil {
		h.t.Fatal(err)
	}
	name, _ := offlinemap.TempFileName(w.target, job)
	if err := os.MkdirAll(offlinemap.ScratchDir(h.dir), 0o755); err != nil {
		h.t.Fatal(err)
	}
	res, err := plan.Write(h.ctx, filepath.Join(offlinemap.ScratchDir(h.dir), name), nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

func (h *omHarness) cellWork(c offlinemap.CellID) offlineWork {
	h.t.Helper()
	d, err := DesiredOffline(h.ctx, h.tx)
	if err != nil {
		h.t.Fatal(err)
	}
	spec := d.Cells[c]
	refs := spec.InputRefs()
	return offlineWork{kind: offlineChange, target: offlinemap.CellTarget(c), spec: spec, refs: refs,
		fingerprint: offlinemap.FingerprintOf(refs, offlinemap.SchemaMajor)}
}

func TestOfflineRun_ClaimAndPublishAreFenced(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	cell := cellW.String()
	w := h.cellWork(cellW)

	// First build: the claim inserts the row with key NULL.
	jobA := h.newJob("running", "")
	ra := h.testRun(jobA)
	c, ok, err := ra.claim(h.ctx, cell)
	if err != nil || !ok || c.key != nil {
		t.Fatalf("first claim = %+v %v %v", c, ok, err)
	}
	if r := h.row(cell); r == nil || r.Key != nil || r.WorkingJobID == nil || *r.WorkingJobID != jobA {
		t.Fatalf("claimed row = %+v", r)
	}

	// Another running run cannot take it.
	jobB := h.newJob("running", "")
	rb := h.testRun(jobB)
	if _, ok, err := rb.claim(h.ctx, cell); err != nil || ok {
		t.Fatalf("claim of a held cell = %v %v", ok, err)
	}
	// A publish by a run that does not hold the cell (stale job id)
	// changes no row and leaves no object.
	rev := h.rev()
	res := h.written(jobB, w)
	if err := rb.publish(h.ctx, w, res, "upstream", time.Now(), time.Hour); !errors.Is(err, errOfflineFenced) {
		t.Fatalf("publish without the claim = %v", err)
	}
	if r := h.row(cell); r.Key != nil || *r.WorkingJobID != jobA {
		t.Fatalf("row after a fenced publish = %+v", r)
	}
	if objs := h.objects(); len(objs) != 0 || len(h.garbage()) != 0 || h.rev() != rev+1 {
		t.Fatalf("fenced publish: objects %v garbage %v rev %d (reserved one from %d)", objs, h.garbage(), h.rev(), rev)
	}

	// The holder's job is no longer running: its publish is fenced too...
	h.setJob(jobA, "failed", "ownership_lost")
	res = h.written(jobA, w)
	if err := ra.publish(h.ctx, w, res, "upstream", time.Now(), time.Hour); !errors.Is(err, errOfflineFenced) {
		t.Fatalf("publish of an ended job = %v", err)
	}
	if r := h.row(cell); r.Key != nil || len(h.objects()) != 0 {
		t.Fatalf("row after the ended job's publish = %+v, objects %v", r, h.objects())
	}
	// ...and another run takes the cell over.
	c, ok, err = rb.claim(h.ctx, cell)
	if err != nil || !ok {
		t.Fatalf("claim of a cell held by an ended job = %v %v", ok, err)
	}
	res = h.written(jobB, w)
	if err := rb.publish(h.ctx, w, res, "upstream", c.startedAt, time.Hour); err != nil {
		t.Fatalf("publish: %v", err)
	}
	r := h.row(cell)
	if r.Key == nil || r.WorkingJobID != nil || r.BuiltAt == nil || !r.BuiltAt.Equal(c.startedAt) {
		t.Fatalf("published row = %+v", r)
	}
	firstKey := *r.Key

	// Publishing again moves the old key to the garbage.
	if _, ok, err := rb.claim(h.ctx, cell); err != nil || !ok {
		t.Fatalf("re-claim = %v %v", ok, err)
	}
	res = h.written(jobB, w)
	if err := rb.publish(h.ctx, w, res, "upstream", time.Now(), time.Hour); err != nil {
		t.Fatalf("second publish: %v", err)
	}
	if g := h.garbage(); !slices.Equal(g, []string{firstKey}) || *h.row(cell).Key == firstKey {
		t.Fatalf("garbage %v key %s", g, *h.row(cell).Key)
	}

	// A removal is fenced the same way.
	if _, ok, err := rb.claim(h.ctx, cell); err != nil || !ok {
		t.Fatalf("claim for removal = %v %v", ok, err)
	}
	h.setJob(jobB, "failed", "ownership_lost")
	if err := rb.remove(h.ctx, cell); !errors.Is(err, errOfflineFenced) {
		t.Fatalf("fenced removal = %v", err)
	}
	if r := h.row(cell); r == nil || r.Key == nil {
		t.Fatalf("row after a fenced removal = %+v", r)
	}
}

func TestReleaseOfflineCells(t *testing.T) {
	h := newOmHarness(t)
	running := h.newJob("running", "")
	shutdown := h.newJob("failed", "shutdown")
	died := h.newJob("failed", "interrupted")
	missing := uuid.NewString()
	for cell, job := range map[string]string{"6/1/1": running, "6/1/2": shutdown, "6/1/3": died, "6/1/4": missing} {
		h.exec(`INSERT INTO geo_offline_cells (cell, working_job_id, next_attempt_at) VALUES ($1, $2::uuid, now() + interval '1 day')`, cell, job)
	}
	if err := ReleaseOfflineCells(h.ctx, h.tx); err != nil {
		t.Fatal(err)
	}
	rows := h.rows()
	if r := rows["6/1/1"]; r.WorkingJobID == nil || r.Err != nil {
		t.Errorf("running job's cell = %+v", r)
	}
	if r := rows["6/1/2"]; r.WorkingJobID != nil || r.Err != nil || r.NextAttemptAt == nil {
		t.Errorf("shutdown job's cell = %+v", r)
	}
	for _, c := range []string{"6/1/3", "6/1/4"} {
		if r := rows[c]; r.WorkingJobID != nil || errCode(r) != CodeInterrupted || r.NextAttemptAt != nil {
			t.Errorf("%s = %+v", c, r)
		}
	}
}

// ---------------------------------------------------------------------------
// Stops
// ---------------------------------------------------------------------------

func TestOfflineRun_TimeoutEndsTheRunAndWaitsForADecision(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 9, true)

	// The engine cancels the run when the first cell's unit runs out.
	ctx, cancel := context.WithCancelCause(h.ctx)
	defer cancel(nil)
	h.host.onGet = func(string) {
		h.rep.mu.Lock()
		cur := ""
		if n := len(h.rep.units); n > 0 {
			cur = h.rep.units[n-1]
		}
		h.rep.mu.Unlock()
		if cur == omFirst.String() {
			cancel(tasks.ErrCauseTimeout)
		}
	}
	err := h.runCtx(ctx, false)
	h.host.onGet = nil
	if !errors.Is(err, tasks.ErrCauseTimeout) {
		t.Fatalf("run = %v", err)
	}
	r := h.row(omFirst.String())
	if errCode(r) != CodeTimeout || r.Err.Params["limit_seconds"] != float64(3600) || r.WorkingJobID != nil || r.Key != nil {
		t.Fatalf("timed-out cell = %+v %+v", r, r.Err)
	}
	if h.row(omSecond.String()) != nil || h.built("overview") != h.monday || len(h.scratchFiles()) != 0 {
		t.Fatalf("rest: second %+v overview %q scratch %v", h.row(omSecond.String()), h.built("overview"), h.scratchFiles())
	}

	// An automatic run leaves the cell for a decision and builds the rest;
	// an admin's run builds it.
	h.mustRun(false)
	if errCode(h.row(omFirst.String())) != CodeTimeout || h.built(omSecond.String()) != h.monday {
		t.Fatalf("automatic run: first %+v second %q", h.row(omFirst.String()), h.built(omSecond.String()))
	}
	h.mustRun(true)
	if r := h.row(omFirst.String()); r.Err != nil || r.Key == nil {
		t.Fatalf("admin run: %+v", r)
	}
}

func TestOfflineRun_ShutdownResumesWithoutRebuilding(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 9, true)
	ctx, cancel := context.WithCancelCause(h.ctx)
	defer cancel(nil)
	h.host.onGet = func(string) {
		h.rep.mu.Lock()
		n := len(h.rep.units)
		cur := ""
		if n > 0 {
			cur = h.rep.units[n-1]
		}
		h.rep.mu.Unlock()
		if cur == omSecond.String() {
			cancel(tasks.ErrCauseShutdown)
		}
	}
	if err := h.runCtx(ctx, false); !errors.Is(err, tasks.ErrCauseShutdown) {
		t.Fatalf("run = %v", err)
	}
	h.host.onGet = nil
	if r := h.row(omSecond.String()); r != nil {
		t.Fatalf("cell stopped by a shutdown = %+v", r)
	}
	overview, first := *h.row("overview").Key, *h.row(omFirst.String()).Key
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); !slices.Equal(u, []string{omSecond.String()}) {
		t.Fatalf("resumed units = %v", u)
	}
	if *h.row("overview").Key != overview || *h.row(omFirst.String()).Key != first || h.built(omSecond.String()) == "" {
		t.Fatal("resume rebuilt published cells or left the stopped one")
	}
}

// ---------------------------------------------------------------------------
// Budget and window
// ---------------------------------------------------------------------------

func TestOfflineRun_Budget(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-row", omRow, 8, true)
	h.mustRun(false)
	for _, c := range []offlinemap.CellID{cellW, cellE, cellF} {
		if h.built(c.String()) == "" {
			t.Fatalf("cell %v not built", c)
		}
	}
	fingerprint := func(c offlinemap.CellID) string { return *h.row(c.String()).Fingerprint }
	old := map[offlinemap.CellID]string{cellW: fingerprint(cellW), cellE: fingerprint(cellE), cellF: fingerprint(cellF)}
	changed := func() int {
		n := 0
		for c, fp := range old {
			if fingerprint(c) != fp {
				n++
			}
		}
		return n
	}

	// A shape change of the area (cause refresh) within a budget of one
	// byte: each run, manual or automatic, builds exactly one cell.
	h.b.budgetBytes = 1
	h.exec(`UPDATE geo_areas SET min_lon = 12.5 WHERE id = 'om-row'`)
	h.mustRun(true)
	if n := changed(); n != 1 {
		t.Fatalf("manual run within the budget rebuilt %d cells", n)
	}
	h.mustRun(false)
	if n := changed(); n != 2 {
		t.Fatalf("second run rebuilt %d cells in all", n)
	}
	h.mustRun(false)
	if n := changed(); n != 3 {
		t.Fatalf("third run rebuilt %d cells in all", n)
	}

	// An admin change (a new area) is built in one run whatever the budget.
	for c := range old {
		old[c] = fingerprint(c)
	}
	h.area("om-row2", omRow, 9, false)
	h.mustRun(false)
	if n := changed(); n != 3 {
		t.Fatalf("admin change rebuilt %d of 3 cells", n)
	}

	// While an admin asked for the move, the budget does not apply.
	for c := range old {
		old[c] = fingerprint(c)
	}
	h.exec(`UPDATE geo_areas SET min_lon = 12.25 WHERE id = 'om-row'`)
	h.exec(`UPDATE geo_offline_state SET move_requested_at = clock_timestamp()`)
	h.mustRun(false)
	if n := changed(); n != 3 {
		t.Fatalf("admin move rebuilt %d of 3 cells", n)
	}
	if st := h.state(); st.MoveSince != nil || st.MoveRequestedAt != nil {
		t.Fatalf("move left open: %+v", st)
	}
}

// The budget counts only the downloads of the budgeted work: the cells of
// an admin change in the same run do not use it up.
func TestOfflineRun_BudgetCountsOnlyBudgetedWork(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-row", omRow, 8, true)
	h.mustRun(false)
	fingerprint := func(c offlinemap.CellID) string { return *h.row(c.String()).Fingerprint }
	old := map[offlinemap.CellID]string{cellW: fingerprint(cellW), cellE: fingerprint(cellE), cellF: fingerprint(cellF)}

	// A shape change of om-row (cause refresh in E and F) and a new area in
	// W (cause change).
	h.exec(`UPDATE geo_areas SET min_lon = 12.5 WHERE id = 'om-row'`)
	h.area("om-a2", omA, 8, false)
	desired, err := DesiredOffline(h.ctx, h.tx)
	if err != nil {
		t.Fatal(err)
	}
	st := h.state()
	src, err := h.up.Open(h.ctx, *st.TargetBuild)
	if err != nil {
		t.Fatal(err)
	}
	est, err := offlinemap.Estimate(h.ctx, src, offlinemap.EstimateRequest{
		Cells: []offlinemap.CellSpec{desired.Cells[cellW], desired.Cells[cellE], desired.Cells[cellF]}})
	if err != nil {
		t.Fatal(err)
	}
	var change, refresh int64
	for _, e := range est.Targets {
		if e.Target.Cell == cellW {
			change += int64(e.DownloadBytes)
		} else {
			refresh += int64(e.DownloadBytes)
		}
	}
	if change == 0 || refresh == 0 {
		t.Fatalf("download of the change %d, of the refresh %d", change, refresh)
	}

	// A budget that holds the refresh cells but not the change as well.
	h.b.budgetBytes = refresh
	h.mustRun(false)
	for c, fp := range old {
		if fingerprint(c) == fp {
			t.Fatalf("cell %s not rebuilt within the budget of %d bytes (change %d)", c, refresh, change)
		}
	}
}

// The disk check of a cell in a local store counts the superseded
// archives still inside their grace besides the new archive.
func TestOfflineRun_DiskCheckCountsArchivesInTheGrace(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	var needs []int64
	h.disk = func(need tasks.DiskNeed) tasks.DiskCheck {
		for _, v := range need.Volumes {
			needs = append(needs, v.Persistent)
		}
		return tasks.DiskCheck{OK: true}
	}
	h.mustRun(true)
	if len(needs) != 2 {
		t.Fatalf("disk checks of the first run = %v", needs)
	}
	cell := needs[1] // the overview first, then the cell

	// A superseded archive of 12345 bytes inside the grace, one past it.
	put := func(key string, size int) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "old.pmtiles")
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := h.store.Put(h.ctx, key, path); err != nil {
			t.Fatal(err)
		}
	}
	put("cells/6-40-22/20250106-900001.pmtiles", 12345)
	put("cells/6-40-23/20250106-900002.pmtiles", 777)
	h.exec(`INSERT INTO geo_offline_garbage (key, superseded_at) VALUES
		('cells/6-40-22/20250106-900001.pmtiles', now()),
		('cells/6-40-23/20250106-900002.pmtiles', now() - interval '11 minutes')`)

	// The area's refresh rebuilds the cell from the same archive.
	h.exec(`UPDATE geo_areas SET offline_refresh_requested_at = clock_timestamp() WHERE id = 'om-a'`)
	needs = nil
	h.mustRun(false)
	if len(needs) != 1 || needs[0] != cell+12345 {
		t.Fatalf("disk check of the rebuild = %v, want %d", needs, cell+12345)
	}
}

// An admin's move request lifts the budget only while its move runs: a
// request whose move could not start leaves the other work bounded.
func TestOfflineRun_BudgetStaysWhileTheAdminMoveCannotStart(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-row", omRow, 8, true)
	h.mustRun(false)
	// The target is the newest build; after the request the Monday build
	// a move would take gets another schema major, so the move cannot
	// start.
	h.exec(`UPDATE geo_offline_state SET target_build = $1`, h.latest)
	if err := RequestOfflineMove(h.ctx, h.tx, h.up); err != nil {
		t.Fatal(err)
	}
	h.host.set(h.monday, synthOfflineArchive(t, []offlinemap.CellID{cellW, cellE, cellF}, 10, "5.0.0"))
	fingerprint := func(c offlinemap.CellID) string { return *h.row(c.String()).Fingerprint }
	old := map[offlinemap.CellID]string{cellW: fingerprint(cellW), cellE: fingerprint(cellE), cellF: fingerprint(cellF)}

	// A shape change of the area (cause refresh) within a budget of one
	// byte: one cell per run.
	h.b.budgetBytes = 1
	h.exec(`UPDATE geo_areas SET min_lon = 12.5 WHERE id = 'om-row'`)
	h.mustRun(false)
	n := 0
	for c, fp := range old {
		if fingerprint(c) != fp {
			n++
		}
	}
	if st := h.state(); st.MoveSince != nil || st.MoveRequestedAt == nil {
		t.Fatalf("state = %+v, want the request kept and no move", st)
	}
	if n != 1 {
		t.Fatalf("run rebuilt %d cells with the move not started, want 1", n)
	}
}

func TestOfflineRun_WindowDefersAutomaticRuns(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 9, true)
	h.window = func() bool { return false }
	h.mustRun(false)
	if len(h.rows()) != 0 || !slices.Equal(h.requests, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("closed window: rows %v requests %v", h.rows(), h.requests)
	}

	// The window closes after the first unit: the run finishes it and asks
	// for a run at the next opening.
	calls := 0
	h.window = func() bool { calls++; return calls == 1 }
	h.mustRun(false)
	if h.built("overview") == "" || h.row(cellW.String()) != nil || len(h.requests) != 2 {
		t.Fatalf("window closing: overview %q west %+v requests %v", h.built("overview"), h.row(cellW.String()), h.requests)
	}

	// An admin's run ignores the window.
	h.mustRun(true)
	if h.built(cellW.String()) == "" || h.built(cellE.String()) == "" || len(h.requests) != 2 {
		t.Fatalf("admin run: west %q east %q requests %v", h.built(cellW.String()), h.built(cellE.String()), h.requests)
	}
}

// ---------------------------------------------------------------------------
// Moves
// ---------------------------------------------------------------------------

// buildOld builds the current areas from the old build (as if the map was
// built long ago).
func (h *omHarness) buildOld() {
	h.t.Helper()
	h.exec(`UPDATE geo_offline_state SET target_build = $1, target_schema = '4.15.2'`, omOldBuild)
	h.mustRun(true)
	for name, r := range h.rows() {
		if r.Key == nil || *r.Build != omOldBuild {
			h.t.Fatalf("%s not built from the old build: %+v", name, r)
		}
	}
}

func TestOfflineRun_AgeAndAdminMoves(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.area("om-east", omEast, 8, false)
	h.buildOld()

	// Age: the cells of auto-update areas move to the resolved Monday
	// build, the overview first; the cell of the area without auto-update
	// stays; the move ends.
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); !slices.Equal(u, []string{"overview", cellW.String()}) {
		t.Fatalf("age move units = %v", u)
	}
	if h.built("overview") != h.monday || h.built(cellW.String()) != h.monday || h.built(cellE.String()) != omOldBuild {
		t.Fatalf("after the age move: overview %s west %s east %s", h.built("overview"), h.built(cellW.String()), h.built(cellE.String()))
	}
	st := h.state()
	if *st.TargetBuild != h.monday || st.MoveSince != nil {
		t.Fatalf("state after the age move = %+v", st)
	}
	// The excluded old cell starts no further move.
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); len(u) != 0 {
		t.Fatalf("units after the move = %v", u)
	}

	// Admin: every cell joins, also without auto-update; the request is
	// cleared at the end.
	h.exec(`UPDATE geo_offline_state SET move_requested_at = clock_timestamp()`)
	h.resetUnits()
	h.mustRun(true)
	if u := h.units(); !slices.Contains(u, cellE.String()) || h.built(cellE.String()) != h.monday {
		t.Fatalf("admin move units %v east %s", u, h.built(cellE.String()))
	}
	if st := h.state(); st.MoveSince != nil || st.MoveRequestedAt != nil {
		t.Fatalf("state after the admin move = %+v", st)
	}
}

func TestOfflineRun_SchemaMove(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, false)
	h.area("om-east", omEast, 8, false)
	h.mustRun(true)
	// An app update raised the supported major: every published archive is
	// of the previous one.
	h.exec(`UPDATE geo_offline_cells SET schema_version = '3.4.0'`)
	h.exec(`UPDATE geo_offline_state SET target_schema = '3.4.0'`)
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); !slices.Equal(u, []string{"overview", omFirst.String(), omSecond.String()}) {
		t.Fatalf("schema move units = %v", u)
	}
	for name, r := range h.rows() {
		if !onSchemaMajor(r.Schema) {
			t.Fatalf("%s still on %v", name, *r.Schema)
		}
	}
	if st := h.state(); st.MoveSince != nil || !onSchemaMajor(st.TargetSchema) {
		t.Fatalf("state after the schema move = %+v", st)
	}
}

func TestOfflineRun_TargetExpiresDuringAMove(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 8, true)
	h.buildOld()

	// The move starts on the Monday build; the budget lets one cell move.
	h.b.budgetBytes = 1
	h.mustRun(false)
	st := h.state()
	if st.MoveSince == nil || *st.TargetBuild != h.monday {
		t.Fatalf("move = %+v", st)
	}
	since := *st.MoveSince
	if h.built("overview") != h.monday || h.built(omFirst.String()) != h.monday || h.built(omSecond.String()) != omOldBuild {
		t.Fatalf("first move run: overview %s first %s second %s", h.built("overview"), h.built(omFirst.String()), h.built(omSecond.String()))
	}

	// The target expires: the remaining cell takes the newly resolved
	// build, the moved ones stay, and the move ends.
	h.host.set(h.monday, nil)
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); !slices.Equal(u, []string{omSecond.String()}) {
		t.Fatalf("second move run units = %v", u)
	}
	if h.built(omSecond.String()) != h.latest || h.built(omFirst.String()) != h.monday {
		t.Fatalf("after expiry: first %s second %s", h.built(omFirst.String()), h.built(omSecond.String()))
	}
	st = h.state()
	if st.MoveSince != nil || *st.TargetBuild != h.latest {
		t.Fatalf("state after the expiry = %+v (move started %v)", st, since)
	}
}

func TestOfflineRun_MoveEndsAlthoughACellWaitsForADecision(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 8, true)
	h.buildOld()
	h.exec(`UPDATE geo_offline_cells SET error = '{"code": "timeout"}' WHERE cell = $1`, cellE.String())
	h.mustRun(false)
	if st := h.state(); st.MoveSince != nil {
		t.Fatalf("move held open by a cell waiting for a decision: %+v", st)
	}
	if h.built(cellW.String()) != h.monday || h.built(cellE.String()) != omOldBuild {
		t.Fatalf("west %s east %s", h.built(cellW.String()), h.built(cellE.String()))
	}
	// It starts no new move either.
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); len(u) != 0 || h.state().MoveSince != nil {
		t.Fatalf("units %v move %v", u, h.state().MoveSince)
	}
}

// ---------------------------------------------------------------------------
// Area refresh and additions
// ---------------------------------------------------------------------------

func TestOfflineRun_AreaRefreshRebuildsOnlyItsCellsFromTheNewestBuild(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.area("om-east", omEast, 8, true)
	h.mustRun(true)
	east := *h.row(cellE.String()).Key
	overview := *h.row("overview").Key

	h.exec(`UPDATE geo_areas SET offline_refresh_requested_at = clock_timestamp() WHERE id = 'om-a'`)
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); !slices.Equal(u, []string{cellW.String()}) {
		t.Fatalf("refresh units = %v", u)
	}
	if h.built(cellW.String()) != h.latest || *h.row(cellE.String()).Key != east || *h.row("overview").Key != overview {
		t.Fatal("refresh touched other cells or did not take the newest build")
	}
	if st := h.state(); st.MoveSince != nil || *st.TargetBuild != h.monday {
		t.Fatalf("refresh started a move or changed the target: %+v", st)
	}
	// Done once: a later run (a restart, a failed neighbour) does not
	// rebuild it.
	h.exec(`UPDATE geo_offline_cells SET error = '{"code": "verify_failed"}', next_attempt_at = now() - interval '1 hour'
	         WHERE cell = $1`, cellE.String())
	h.resetUnits()
	h.mustRun(false)
	if u := h.units(); slices.Contains(u, cellW.String()) {
		t.Fatalf("refreshed cell rebuilt: %v", u)
	}

	// A pending refresh is downloaded, never shrunk.
	h.exec(`UPDATE geo_areas SET offline_refresh_requested_at = clock_timestamp(), offline_max_zoom = 7 WHERE id = 'om-a'`)
	gets, _, _ := h.host.counts()
	h.mustRun(false)
	var origin string
	if err := h.tx.QueryRow(h.ctx, `SELECT origin FROM geo_offline_cells WHERE cell = $1`, cellW.String()).Scan(&origin); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := h.host.counts(); origin != "upstream" || g == gets {
		t.Fatalf("pending refresh with a lower detail: origin %s, %d GETs", origin, g-gets)
	}
}

func TestOfflineRun_AdditionAfterTheTargetExpired(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.mustRun(true)
	h.host.set(h.monday, nil)
	h.area("om-east", omEast, 8, true)
	h.mustRun(true)
	if h.built(cellE.String()) != h.latest || h.built(cellW.String()) != h.monday {
		t.Fatalf("addition: west %s east %s", h.built(cellW.String()), h.built(cellE.String()))
	}
	if st := h.state(); st.MoveSince != nil || *st.TargetBuild != h.monday {
		t.Fatalf("addition started a move: %+v", st)
	}
}

// ---------------------------------------------------------------------------
// Failures
// ---------------------------------------------------------------------------

func TestOfflineRun_CellFailures(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-wide", omWide, 8, true)

	// The disk check fails: every unit records insufficient_disk with the
	// missing bytes; the run goes on and fails with the count.
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Volumes: []string{tasks.VolumeOfflineMap}, Bytes: 123}}}
	}
	err := h.run(false)
	var failed *offlineCellsFailedError
	if !errors.As(err, &failed) || failed.failed != 3 || failed.total != 3 {
		t.Fatalf("run = %v", err)
	}
	if m := h.rep.msgs[len(h.rep.msgs)-1]; m.code != MessageOfflineCellsFailed || m.params["failed"] != 3 {
		t.Fatalf("message = %+v", m)
	}
	for name, r := range h.rows() {
		if errCode(r) != CodeInsufficientDisk || r.Err.Params["bytes"] != float64(123) || r.NextAttemptAt != nil || r.Key != nil {
			t.Fatalf("%s = %+v", name, r)
		}
	}
	// A run with failed cells calls the hook at its end as well.
	if h.afterRuns != 1 {
		t.Fatalf("after-run hook called %d times", h.afterRuns)
	}
	// Checked again at every automatic attempt.
	h.disk = nil
	h.mustRun(false)
	for name, r := range h.rows() {
		if r.Key == nil || r.Err != nil {
			t.Fatalf("%s after the disk freed = %+v", name, r)
		}
	}

	// The upstream keeps failing: the first download fails and is retried
	// after a day; the run sends nothing more.
	h.area("om-east", omEast, 9, true)
	h.area("om-a", omA, 9, true)
	h.host.setStatus(http.StatusServiceUnavailable)
	var open *offlineSourceError
	if err := h.run(true); !errors.As(err, &open) || open.open != 2 || open.failed != 0 {
		t.Fatalf("run with the upstream down = %v", err)
	}
	r := h.row(omFirst.String())
	if errCode(r) != CodeUpstreamUnavailable || r.NextAttemptAt == nil || r.NextAttemptAt.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("first = %+v", r)
	}
	if r := h.row(omSecond.String()); errCode(r) != "" || len(r.Inputs) != 1 {
		t.Fatalf("second recorded or built although left: %+v", r)
	}
	h.host.setStatus(0)
	// An automatic run skips the cell until its retry time and names it as
	// open; an admin's run takes it.
	if err := h.run(false); !errors.As(err, &open) || open.open != 1 || open.failed != 0 {
		t.Fatalf("automatic run = %v", err)
	}
	if errCode(h.row(omFirst.String())) != CodeUpstreamUnavailable || len(h.row(omSecond.String()).Inputs) != 2 {
		t.Fatalf("automatic run: first %+v second %+v", h.row(omFirst.String()), h.row(omSecond.String()))
	}
	h.mustRun(true)
	if r := h.row(omFirst.String()); r.Err != nil || len(r.Inputs) != 2 {
		t.Fatalf("admin run: %+v", r)
	}
}

// A move is due and the source cannot be opened: with open parts the run
// fails with a code of its own, records nothing on the parts, and the next
// run builds them. Without open parts it succeeds with a note.
func TestOfflineRun_MoveWithoutAUsableSource(t *testing.T) {
	cells := []offlinemap.CellID{cellW, cellE}
	for _, tc := range []struct {
		name          string
		breakSource   func(h *omHarness)
		failure, note string
		// recorded: the open cell tried its own build and names the reason.
		recorded string
	}{
		{"unreachable", func(h *omHarness) { h.host.setStatus(http.StatusServiceUnavailable) },
			MessageOfflineSourceUnavailable, MessageOfflineMoveUnavailable, ""},
		{"later format", func(h *omHarness) {
			future := synthOfflineArchive(h.t, cells, 10, "5.0.0")
			h.host.set(h.monday, future)
			h.host.set(h.latest, future)
			h.host.set(omOldBuild, nil)
		}, MessageOfflineFormatUnsupported, MessageOfflineMoveUnsupported, CodeSchemaMismatch},
		{"earlier format", func(h *omHarness) {
			past := synthOfflineArchive(h.t, cells, 10, "3.0.0")
			h.host.set(h.monday, past)
			h.host.set(h.latest, past)
			h.host.set(omOldBuild, nil)
		}, MessageOfflineSourceUnavailable, MessageOfflineMoveUnavailable, CodeSchemaMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOmHarness(t)
			h.area("om-a", omA, 8, true)
			h.buildOld()
			tc.breakSource(h)
			message := func() string { return h.rep.msgs[len(h.rep.msgs)-1].code }

			// Only the move is due: the published map stays.
			h.mustRun(false)
			if message() != tc.note || h.built(cellW.String()) != omOldBuild {
				t.Fatalf("move only: message %q, cell on %q", message(), h.built(cellW.String()))
			}

			// A new area is an open part.
			h.area("om-east", omEast, 8, true)
			var open *offlineSourceError
			if err := h.run(false); !errors.As(err, &open) || open.open != 1 {
				t.Fatalf("run with an open part = %v", err)
			}
			if message() != tc.failure {
				t.Fatalf("message = %q, want %q", message(), tc.failure)
			}
			if got := errCode(h.row(cellE.String())); got != tc.recorded || h.built(cellE.String()) != "" {
				t.Fatalf("open cell: error %q, build %q", got, h.built(cellE.String()))
			}
			if h.built(cellW.String()) != omOldBuild {
				t.Fatalf("published cell on %q", h.built(cellW.String()))
			}

			// The source is back: the next automatic run builds the rest.
			h.host.setStatus(0)
			h.host.set(h.monday, h.archive)
			h.host.set(h.latest, h.archive)
			h.mustRun(false)
			if h.built(cellE.String()) == "" || h.built(cellW.String()) == omOldBuild {
				t.Fatalf("next run: west %q east %q", h.built(cellW.String()), h.built(cellE.String()))
			}
		})
	}
}

func TestOfflineRun_SchemaMismatch(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	future := synthOfflineArchive(t, []offlinemap.CellID{cellW}, 8, "5.0.0")
	h.host.set(h.monday, future)
	h.host.set(h.latest, future)
	err := h.run(false)
	// The overview and the cell are missing, and only an update helps.
	if open, ok := errors.AsType[*offlineSourceError](err); !ok || open.open != 2 {
		t.Fatalf("run = %v", err)
	}
	if m := h.rep.msgs[len(h.rep.msgs)-1]; m.code != MessageOfflineFormatUnsupported || m.params["open"] != 2 || m.params["failed"] != 0 {
		t.Fatalf("message = %+v", m)
	}
	r := h.row("overview")
	if errCode(r) != CodeSchemaMismatch || r.Err.Params["version"] != "5.0.0" || r.NextAttemptAt != nil {
		t.Fatalf("overview = %+v", r)
	}
	if h.state().TargetBuild != nil {
		t.Fatal("a build of another major became the target")
	}
}

// The first build without a usable source names the source, not a number of
// failed cells.
func TestOfflineRun_FirstBuildWithoutAReachableSource(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.host.setStatus(http.StatusServiceUnavailable)
	var open *offlineSourceError
	if err := h.run(false); !errors.As(err, &open) || open.open != 2 {
		t.Fatalf("run = %v", err)
	}
	if m := h.rep.msgs[len(h.rep.msgs)-1]; m.code != MessageOfflineSourceUnavailable || m.params["open"] != 2 {
		t.Fatalf("message = %+v", m)
	}
	h.host.setStatus(0)
	h.mustRun(true)
	if h.built(cellW.String()) == "" {
		t.Fatal("not built once the source was back")
	}
}

// An automatic run leaves a cell that failed because of the source alone until
// its retry time. The requested part is missing all the same, so the run does
// not end as successful, also when no move is due.
func TestOfflineRun_LaterRunStillNamesTheSource(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.mustRun(false)
	h.area("om-east", omEast, 8, true)
	h.host.setStatus(http.StatusServiceUnavailable)
	for run := 1; run <= 2; run++ {
		var open *offlineSourceError
		if err := h.run(false); !errors.As(err, &open) || open.open != 1 || open.failed != 0 {
			t.Fatalf("run %d = %v, want the missing cell", run, err)
		}
		if m := h.rep.msgs[len(h.rep.msgs)-1]; m.code != MessageOfflineSourceUnavailable {
			t.Fatalf("run %d: message = %+v", run, m)
		}
		if got := errCode(h.row(cellE.String())); got != CodeUpstreamUnavailable {
			t.Fatalf("run %d: cell error %q", run, got)
		}
	}
	// A stored format mismatch still asks for an update.
	h.exec(`UPDATE geo_offline_cells SET error = '{"code": "schema_mismatch", "params": {"version": "5.0.0", "supported": 4}}' WHERE cell = $1`, cellE.String())
	if err := h.run(false); err == nil || h.rep.msgs[len(h.rep.msgs)-1].code != MessageOfflineFormatUnsupported {
		t.Fatalf("run = %v, message %+v", err, h.rep.msgs[len(h.rep.msgs)-1])
	}
}

// The source is not to blame for a cell that waits for a decision or for its
// retry time after a failure of another kind.
func TestOfflineRun_OtherStoredFailuresAreNotTheSource(t *testing.T) {
	for name, set := range map[string]string{
		"timeout":     `error = '{"code": "timeout"}'`,
		"disk_low":    `error = '{"code": "disk_low"}'`,
		"interrupted": `error = '{"code": "interrupted"}'`,
		"retry time":  `error = '{"code": "store_failed"}', next_attempt_at = now() + interval '20 hours'`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newOmHarness(t)
			h.area("om-a", omA, 8, true)
			h.buildOld()
			h.area("om-east", omEast, 8, true)
			h.exec(`INSERT INTO geo_offline_cells (cell) VALUES ($1)`, cellE.String())
			h.exec(`UPDATE geo_offline_cells SET `+set+` WHERE cell = $1`, cellE.String())
			h.host.setStatus(http.StatusServiceUnavailable)
			h.mustRun(false)
			if m := h.rep.msgs[len(h.rep.msgs)-1]; m.code != MessageOfflineMoveUnavailable {
				t.Fatalf("message = %+v, want the note on the move", m)
			}

			// One more part, in cellF, and the source is to blame for it.
			h.area("om-far", BBox{MinLon: 24, MinLat: 46, MaxLon: 25, MaxLat: 47}, 8, true)
			var open *offlineSourceError
			if err := h.run(false); !errors.As(err, &open) || open.open != 1 || open.failed != 1 {
				t.Fatalf("run = %v, want one open part and one other failure", err)
			}
			if h.built(cellW.String()) != omOldBuild {
				t.Fatal("the published cell changed")
			}
		})
	}
}

// Cells that failed for another reason are told apart from those the source
// is to blame for.
func TestOfflineRun_SourceErrorCountsOtherFailures(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-row", omRow, 8, true)
	// The first of three cells does not fit on the disk, then the source goes.
	full := ""
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		units := h.units()
		if unit := units[len(units)-1]; full == "" && unit != "overview" {
			full = unit
			h.host.setStatus(http.StatusServiceUnavailable)
		}
		return tasks.DiskCheck{OK: full == ""}
	}
	var open *offlineSourceError
	err := h.run(false)
	if !errors.As(err, &open) || open.failed != 1 || open.open != 2 {
		t.Fatalf("run = %v, want one failure of another reason besides two open parts", err)
	}
	if m := h.rep.msgs[len(h.rep.msgs)-1]; m.params["failed"] != 1 || m.params["open"] != 2 {
		t.Fatalf("message = %+v", m)
	}
	if got := errCode(h.row(full)); got != CodeInsufficientDisk {
		t.Fatalf("cell %s: error %q", full, got)
	}
}

// ---------------------------------------------------------------------------
// Garbage, orphans, scratch
// ---------------------------------------------------------------------------

func TestOfflineRun_GarbageCollectedOnTheWay(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-row", omRow, 8, true)
	h.mustRun(true)

	// Each publish takes eleven minutes: before a cell, the archives
	// superseded before the previous one are past their grace and gone.
	var held []int
	h.onPut = func(string) {
		h.exec(`UPDATE geo_offline_garbage SET superseded_at = superseded_at - interval '11 minutes'`)
		var n int
		if err := h.tx.QueryRow(h.ctx, `SELECT count(*) FROM geo_offline_garbage`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		held = append(held, n)
	}
	h.exec(`UPDATE geo_areas SET min_lon = 12.5 WHERE id = 'om-row'`)
	sleeps := len(h.sleeps)
	h.mustRun(true)
	h.onPut = nil
	if len(held) != 3 || slices.Max(held) > 1 {
		t.Fatalf("superseded archives held at each publish = %v", held)
	}
	// The last one is waited for at the end.
	if len(h.sleeps) != sleeps+1 || len(h.garbage()) != 0 || len(h.objects()) != 4 {
		t.Fatalf("sleeps %v garbage %v objects %v", h.sleeps[sleeps:], h.garbage(), h.objects())
	}
}

func TestOfflineRun_CleanUpOrphansAndScratch(t *testing.T) {
	h := newOmHarness(t)
	h.area("om-a", omA, 8, true)
	h.mustRun(true)

	storeDir := offlinemap.StoreDir(h.dir)
	put := func(key string, age time.Duration) {
		p := filepath.Join(storeDir, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	oldOrphan := "cells/6-40-20/" + h.monday + "-9001.pmtiles"
	newOrphan := "cells/6-40-20/" + h.monday + "-9002.pmtiles"
	garbage := "cells/6-40-21/" + h.monday + "-9003.pmtiles"
	put(oldOrphan, 2*time.Hour)
	put(newOrphan, time.Minute)
	put(garbage, 2*time.Hour)
	// Superseded within its grace for the whole run: only the row keeps
	// the object from the orphan sweep.
	h.exec(`INSERT INTO geo_offline_garbage (key, superseded_at) VALUES ($1, now() + interval '1 hour')`, garbage)

	scratch := offlinemap.ScratchDir(h.dir)
	running := h.newJob("running", "")
	ended := h.newJob("failed", "interrupted")
	write := func(name string, age time.Duration) {
		p := filepath.Join(scratch, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	runningTmp, _ := offlinemap.TempFileName(offlinemap.CellTarget(cellE), running)
	endedTmp, _ := offlinemap.TempFileName(offlinemap.CellTarget(cellE), ended)
	write(runningTmp, time.Minute)
	write(endedTmp, time.Minute)
	write(".probe-old", 2*time.Hour)
	write(".probe-new", time.Minute)
	write("unrelated.txt", 2*time.Hour)

	h.mustRun(false)
	objs := h.objects()
	if slices.Contains(objs, oldOrphan) || !slices.Contains(objs, newOrphan) || !slices.Contains(objs, garbage) ||
		!slices.Contains(objs, *h.row(cellW.String()).Key) {
		t.Fatalf("objects after the sweep = %v", objs)
	}
	files := h.scratchFiles()
	slices.Sort(files)
	want := []string{".probe-new", runningTmp, "unrelated.txt"}
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Fatalf("scratch = %v, want %v", files, want)
	}
	if !strings.HasSuffix(runningTmp, ".tmp") {
		t.Fatalf("temp name %s", runningTmp)
	}
}

// ---------------------------------------------------------------------------
// Work list (no database)
// ---------------------------------------------------------------------------

func TestOfflinePlan_WorkListOrderAndSkips(t *testing.T) {
	spec := func(id string, bbox BBox, zoom int) offlinemap.AreaSpec {
		s, err := OfflineAreaSpec(id, AreaKindBBox, bbox, zoom)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, e := spec("a", omA, 8), spec("e", omEast, 8)
	d := OfflineDesired{Overview: true, Cells: map[offlinemap.CellID]offlinemap.CellSpec{
		cellW: {Cell: cellW, Inputs: []offlinemap.AreaSpec{a}},
		cellE: {Cell: cellE, Inputs: []offlinemap.AreaSpec{e}},
	}, Areas: []OfflineArea{{ID: "a", Spec: a, AutoUpdate: true}, {ID: "e", Spec: e, AutoUpdate: true}}}
	now := time.Date(2026, 3, 11, 12, 0, 0, 0, time.UTC)
	str := func(s string) *string { return &s }
	fpE := offlinemap.FingerprintOf([]offlinemap.InputRef{e.Ref()}, offlinemap.SchemaMajor)
	rows := map[string]*offlineCellRow{
		// published, up to date
		"overview": {Cell: "overview", Key: str("overview/20260309-1.pmtiles"), Build: str("20260309"), Schema: str("4.1.0"),
			Fingerprint: str(overviewFingerprint())},
		// a cell nobody touches any more
		"6/40/20": {Cell: "6/40/20", Key: str("cells/6-40-20/20260309-2.pmtiles"), Build: str("20260309")},
		// failed, waiting for its retry time
		cellE.String(): {Cell: cellE.String(), Key: str("cells/6-35-22/20260309-3.pmtiles"), Build: str("20260309"),
			Schema: str("4.1.0"), Fingerprint: str("old"),
			Inputs: []offlinemap.InputRef{{AreaID: "e", GeomHash: "previous", MaxZoom: 8}},
			Err:    &ErrorInfo{Code: CodeStoreFailed}, NextAttemptAt: new(now.Add(time.Hour))},
	}
	st := offlineState{Now: now, TargetBuild: str("20260309"), TargetSchema: str("4.1.0")}

	p := newOfflinePlan(d, st, rows, true)
	work := p.workList()
	var got []string
	for _, w := range work {
		got = append(got, w.target.String())
	}
	if !slices.Equal(got, []string{"6/40/20", cellW.String()}) || work[0].kind != offlineRemove || work[1].kind != offlineChange {
		t.Fatalf("automatic work list = %v", got)
	}
	// An admin's run takes the failed cell too; it is cause refresh (same
	// areas and zooms, another fingerprint).
	p = newOfflinePlan(d, st, rows, false)
	work = p.workList()
	if len(work) != 3 || work[2].target.Cell != cellE || work[2].kind != offlineRefresh || work[2].fingerprint != fpE {
		t.Fatalf("manual work list = %+v", work)
	}
}

func TestOfflineMapDefinition(t *testing.T) {
	gate := NewAdoptionGate(nil)
	cat := tasks.NewCatalog()
	cat.Register(OfflineMapDefinition(NewOfflineBuilder(OfflineConfig{}), gate))
	d, ok := cat.Lookup(OfflineMapKey)
	if !ok || d.Resource != tasks.ResourceOfflineMap || !slices.Equal(d.NeedsVolumes, []string{tasks.VolumeOfflineMap}) ||
		!d.DiskGuard || d.Locality != tasks.Cluster || d.Scope != tasks.ScopeSystem || d.Ended == nil || d.Run == nil ||
		d.Builtin == nil || !d.Builtin.Required || d.Builtin.Timing.IntervalSeconds != 86400 ||
		!slices.Equal(d.Requests, []string{OfflineMapKey}) || d.Retry != nil || d.RetryInterrupted {
		t.Fatalf("offline map definition: %+v", d)
	}
	if d.DisabledCode != DisabledNotAdopted {
		t.Fatalf("disabled code %q", d.DisabledCode)
	}
	gate.SetAdopted()
	if ok, _ := d.Enabled(); !ok {
		t.Fatal("adopted gate must enable the run")
	}
	// A builder without its database, store or upstream refuses to run.
	if err := NewOfflineBuilder(OfflineConfig{}).Run(context.Background(), tasks.RunContext{JobID: uuid.NewString()}); err == nil {
		t.Fatal("unconfigured builder ran")
	}
}

func TestMapJobMetadataAccess(t *testing.T) {
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	id := uuid.NewString()
	if _, err := pool.Exec(jobs, `INSERT INTO background_jobs (id,user_id,job_type,status,task_key)
		VALUES ($1,'system',$2,'running',$3)`, id, "map_test_"+id[:8], OfflineMapKey); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.WithoutCancel(jobs), "DELETE FROM background_jobs WHERE id=$1", id); err != nil {
			t.Error(err)
		}
	})
	run := offlineRun{b: NewOfflineBuilder(OfflineConfig{DB: pool}), db: pool, jobID: id, cellsBuilt: 2}
	run.recordMetadata(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := markApplied(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	var complete bool
	if err := tx.QueryRow(ctx, `SELECT metadata->>'cells_built'='2' AND metadata->>$2::text='true'
		AND NOT has_column_privilege('background_jobs','metadata','UPDATE')
		FROM background_jobs WHERE id=$1`, id, appliedMarker).Scan(&complete); err != nil || !complete {
		t.Fatalf("metadata or map role not restored: %v", err)
	}
}
