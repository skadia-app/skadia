package geodata

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ---------------------------------------------------------------------------
// Harness: a reconciler on a test transaction with fake steps
// ---------------------------------------------------------------------------

// recTestTx returns a transaction rolled back when the test ends. All
// statements of the reconciler run inside it (savepoints for its own
// transactions), so tests see an isolated set of areas.
func recTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// recBBox holds exactly one elevation cell and one segment.
var recBBox = BBox{MinLon: 10.2, MinLat: 46.5, MaxLon: 10.8, MaxLat: 46.9}

type recCall struct {
	Step StepID
	Area string
	In   StepInput
}

// recReporter records what the reconciler reports.
type recReporter struct {
	mu     sync.Mutex
	units  []string
	limits []time.Duration
	phases []string
	paused []bool
	// msgs are the messages set, in order (an empty code removes one).
	msgs []recMessage
}

type recMessage struct {
	code   string
	params map[string]any
}

func (r *recReporter) SetPhase(p string) { r.mu.Lock(); r.phases = append(r.phases, p); r.mu.Unlock() }
func (r *recReporter) SetTotal(int64)    {}
func (r *recReporter) SetProgress(int64) {}
func (r *recReporter) SetMessage(code string, params map[string]any) {
	r.mu.Lock()
	r.msgs = append(r.msgs, recMessage{code, params})
	r.mu.Unlock()
}
func (r *recReporter) BeginUnit(label string, limit time.Duration) {
	r.mu.Lock()
	r.units = append(r.units, label)
	r.limits = append(r.limits, limit)
	r.mu.Unlock()
}
func (r *recReporter) PauseDiskGuard(p bool) {
	r.mu.Lock()
	r.paused = append(r.paused, p)
	r.mu.Unlock()
}

type recRequest struct{ mode tasks.RequestMode }

// recHarness wires a reconciler with fake steps that do what the real ones
// record: source_fetch makes the source present, the grid steps mark their
// cells present, the OSM steps write nothing but report Wrote.
type recHarness struct {
	t        *testing.T
	tx       pgx.Tx
	jobID    string
	calls    []recCall
	override map[StepID]StepFunc
	requests []recRequest
	window   bool
	versions []int64
	rep      *recReporter
	planner  DiskPlanner
	disk     func(tasks.DiskNeed) tasks.DiskCheck
	diskArgs []tasks.DiskNeed
	limiter  TimeLimiter
	scans    [][]CellKind
	seq      int64
}

func newRecHarness(t *testing.T) *recHarness {
	h := &recHarness{t: t, tx: recTestTx(t), window: true, override: map[StepID]StepFunc{}, rep: &recReporter{}, seq: 100}
	h.jobID = h.newJob("geodata.reconcile", "running", "", time.Time{})
	return h
}

// newJob inserts a background job row (job types are unique per running
// row, so each gets its own).
func (h *recHarness) newJob(taskKey, status, errText string, started time.Time) string {
	h.t.Helper()
	id := uuid.NewString()
	var errArg, startArg any
	if errText != "" {
		errArg = errText
	}
	if !started.IsZero() {
		startArg = started
	}
	if _, err := h.tx.Exec(context.Background(), `
		INSERT INTO background_jobs (id, user_id, job_type, status, task_key, error, started_at)
		VALUES ($1, 'system', $2, $3, $4, $5, COALESCE($6, now()))`,
		id, "rec_test_"+id[:8], status, taskKey, errArg, startArg); err != nil {
		h.t.Fatalf("insert job: %v", err)
	}
	return id
}

func (h *recHarness) steps() StepSet {
	set := StepSet{}
	for _, st := range append(slices.Clone(ApplySteps), RemovalSteps...) {
		set[st] = func(ctx context.Context, in StepInput) (StepResult, error) {
			h.calls = append(h.calls, recCall{Step: st, Area: in.Area.ID, In: in})
			if fn := h.override[st]; fn != nil {
				return fn(ctx, in)
			}
			return h.defaultStep(ctx, st, in)
		}
	}
	return set
}

func (h *recHarness) defaultStep(ctx context.Context, st StepID, in StepInput) (StepResult, error) {
	switch st {
	case StepSourceFetch:
		h.seq++
		for _, id := range in.Area.SourceIDs {
			h.setSource(id, h.seq)
		}
		return StepResult{Wrote: true, Stats: StepStats{SourceBytes: 1 << 20}}, nil
	case StepOSMImport, StepOSMEnrich, StepOSMRemove, StepSourceRemove:
		return StepResult{Wrote: true}, nil
	case StepDEMDownload, StepBRouterSegments, StepCoverageBuild, StepRoutingTiles:
		for _, k := range st.CellKinds() {
			h.markCells(k, in.Area.BBox)
		}
		res := StepResult{Wrote: true, Stats: StepStats{Cells: 1}}
		if st == StepDEMDownload {
			res.CellsAdded = 1
		}
		return res, nil
	}
	return StepResult{}, nil
}

func (h *recHarness) setSource(id string, seq int64) {
	h.t.Helper()
	ts := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute)
	now := time.Now()
	s, err := GetSource(context.Background(), h.tx, id)
	if err != nil {
		h.t.Fatalf("source %s: %v", id, err)
	}
	s.State, s.Sequence, s.SourceTimestamp, s.FetchedAt = SourcePresent, &seq, &ts, &now
	if err := UpsertSource(context.Background(), h.tx, s); err != nil {
		h.t.Fatalf("upsert source: %v", err)
	}
}

func (h *recHarness) markCells(kind CellKind, b BBox) {
	h.t.Helper()
	var arts []Artifact
	for _, c := range CellIDsFor(kind, b) {
		arts = append(arts, Artifact{Kind: kind, Cell: c, State: ArtifactPresent})
	}
	if err := UpsertArtifacts(context.Background(), h.tx, arts); err != nil {
		h.t.Fatalf("upsert artifacts: %v", err)
	}
}

func (h *recHarness) reconciler() *Reconciler {
	cfg := ReconcileConfig{
		DB: h.tx, Steps: h.steps(), DiskPlanner: h.planner, TimeLimiter: h.limiter,
		Inventory:  recInventory{h},
		WindowOpen: func() bool { return h.window },
		RequestRun: func(_ context.Context, mode tasks.RequestMode) error {
			h.requests = append(h.requests, recRequest{mode})
			return nil
		},
		VersionChanged: func(_ context.Context, v int64) { h.versions = append(h.versions, v) },
		CheckDisk: func(_ context.Context, need tasks.DiskNeed) tasks.DiskCheck {
			h.diskArgs = append(h.diskArgs, need)
			if h.disk != nil {
				return h.disk(need)
			}
			return tasks.DiskCheck{OK: true}
		},
	}
	return NewReconciler(cfg)
}

type recInventory struct{ h *recHarness }

func (i recInventory) ScanArea(_ context.Context, _ Area, kinds []CellKind) error {
	i.h.scans = append(i.h.scans, kinds)
	return nil
}

// run runs the reconciler with a fresh call log and request list.
func (h *recHarness) run(ctx context.Context, trigger string) error {
	h.t.Helper()
	h.calls, h.requests = nil, nil
	return h.reconciler().Run(ctx, tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID, Reporter: h.rep, TriggeredBy: trigger})
}

// addArea creates an area and moves its manual marker an hour back, so that
// markers set during a test (now() is the time of the test transaction) are
// distinguishable from it.
func (h *recHarness) addArea(id string, fs ...Feature) Area {
	h.t.Helper()
	n := newTestArea(id, fs...)
	n.BBox = recBBox
	if _, err := CreateArea(context.Background(), h.tx, n, ActionOptions{}); err != nil {
		h.t.Fatalf("create area %s: %v", id, err)
	}
	h.exec(`UPDATE geo_areas SET manual_requested_at = now() - interval '1 hour' WHERE id = $1`, id)
	return h.area(id)
}

func (h *recHarness) exec(sql string, args ...any) {
	h.t.Helper()
	if _, err := h.tx.Exec(context.Background(), sql, args...); err != nil {
		h.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (h *recHarness) area(id string) Area {
	h.t.Helper()
	a, err := GetArea(context.Background(), h.tx, id)
	if err != nil {
		h.t.Fatalf("area %s: %v", id, err)
	}
	return a
}

func (h *recHarness) stepsOf(area string) []StepID {
	var out []StepID
	for _, c := range h.calls {
		if c.Area == area {
			out = append(out, c.Step)
		}
	}
	return out
}

// ageMarkers moves the manual markers and refresh flags an hour back (see
// addArea).
func (h *recHarness) ageMarkers(id string) {
	h.exec(`UPDATE geo_areas SET manual_requested_at = manual_requested_at - interval '1 hour',
		refresh_requested_at = refresh_requested_at - interval '1 hour' WHERE id = $1`, id)
}

var allSteps = []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepDEMDownload, StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestReconcile_NewAreaRunsEveryStepAndFinalizes(t *testing.T) {
	h := newRecHarness(t)
	h.limiter = fixedLimit(30 * time.Hour)
	h.addArea("rc-new", AllFeatures...)

	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("rc-new"); !slices.Equal(got, allSteps) {
		t.Fatalf("steps = %v", got)
	}
	a := h.area("rc-new")
	if a.AppliedRev != a.DesiredRev || a.Pending() || a.ManualRequestedAt != nil || a.ManualIgnoreDisk {
		t.Fatalf("not applied: rev %d/%d marker %v", a.AppliedRev, a.DesiredRev, a.ManualRequestedAt)
	}
	if a.OSMGeneration != 1 || a.EnrichedGeneration != 1 ||
		a.DerivedGeneration[FeatureCoverage] != 1 || a.DerivedGeneration[FeatureRoutingBadRouter] != 1 {
		t.Fatalf("generations: osm %d enriched %d derived %v", a.OSMGeneration, a.EnrichedGeneration, a.DerivedGeneration)
	}
	imp := a.OSMImportedSources["rc-new"]
	if imp.Sequence == nil || *imp.Sequence != 101 || a.OSMSourceTimestamp == nil || !a.OSMSourceTimestamp.Equal(*imp.SourceTimestamp) {
		t.Fatalf("imported sources %+v, timestamp %v", a.OSMImportedSources, a.OSMSourceTimestamp)
	}
	if a.Attempt.Begun() || a.WorkingJobID != nil || a.WorkingStep != nil || a.LastError != nil || a.NextAttemptAt != nil {
		t.Fatalf("leftovers: attempt %+v working %v step %v error %v", a.Attempt, a.WorkingJobID, a.WorkingStep, a.LastError)
	}
	for _, st := range allSteps {
		if _, ok := a.LastRunStats[string(st)]; !ok {
			t.Fatalf("last_run_stats lacks %s: %v", st, a.LastRunStats)
		}
	}
	if a.LastRunStats[string(StepSourceFetch)].SourceBytes != 1<<20 || a.LastRunStats[string(StepCoverageBuild)].Cells != 1 {
		t.Fatalf("step figures not kept: %+v", a.LastRunStats)
	}
	if len(h.versions) != 1 {
		t.Fatalf("version bumps = %v", h.versions)
	}
	// One unit for the map-data pass, one for the grid pass on what is left
	// of the area's limit.
	if len(h.rep.units) != 2 || h.rep.units[0] != "rc-new" || h.rep.units[1] != "rc-new" ||
		h.rep.limits[0] != 30*time.Hour || h.rep.limits[1] <= 0 || h.rep.limits[1] > 30*time.Hour {
		t.Fatalf("units %v limits %v", h.rep.units, h.rep.limits)
	}

	// A refresh runs the map-data steps only. The figures of the grid steps
	// of the first run stay (the preview learns its rates from them); the
	// last run is the refresh's steps alone.
	h.exec(`UPDATE geo_areas SET refresh_requested_at = now(), manual_requested_at = now() WHERE id = 'rc-new'`)
	h.calls = nil
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("refresh run: %v", err)
	}
	a = h.area("rc-new")
	ran := h.stepsOf("rc-new")
	last := LastRun(a.LastRunStats)
	if len(ran) == 0 || len(last) != len(ran) || len(a.LastRunStats) != len(allSteps) {
		t.Fatalf("refresh steps %v, last run %v, all %v", ran, last, a.LastRunStats)
	}
	for _, st := range ran {
		if _, ok := last[string(st)]; !ok {
			t.Fatalf("last run lacks %s: %v", st, last)
		}
	}
	r, err := loadRates(context.Background(), h.tx, []Area{a})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.secPerCell[StepCoverageBuild]; !ok {
		t.Fatalf("cell rate lost after the refresh: %+v", r.secPerCell)
	}
	if len(h.scans) != 1 || !slices.Equal(h.scans[0], []CellKind{KindDEMCell, KindBRouterSegment, KindRoutingTile, KindCoverageTile}) {
		t.Fatalf("inventory scans = %v", h.scans)
	}
	if len(h.requests) != 0 {
		t.Fatalf("requests = %v", h.requests)
	}
	// Nothing left: a second run does nothing.
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil || len(h.calls) != 0 {
		t.Fatalf("second run: %v, calls %v", err, h.calls)
	}
}

type fixedLimit time.Duration

func (l fixedLimit) TimeLimit(AreaPlan) time.Duration { return time.Duration(l) }

func TestReconcile_FailureContinuesWithIndependentStepsAndNextArea(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-fail", AllFeatures...)
	h.addArea("rc-other", FeatureElevation)
	h.override[StepCoverageBuild] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, &StepError{Code: "coverage_failed", Params: map[string]any{"cells": 1}, Message: "boom"}
	}

	err := h.run(context.Background(), tasks.TriggerSchedule)
	if err == nil || !strings.Contains(err.Error(), "1 of 2 areas failed") {
		t.Fatalf("run error = %v", err)
	}
	// routing_tiles depends on coverage and is skipped; brouter is not.
	if got := h.stepsOf("rc-fail"); !slices.Equal(got, []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich, StepDEMDownload, StepBRouterSegments, StepCoverageBuild}) {
		t.Fatalf("steps = %v", got)
	}
	a := h.area("rc-fail")
	if a.LastError == nil || a.LastError.Code != "coverage_failed" || a.LastError.Step != string(StepCoverageBuild) || a.LastError.Message != "boom" {
		t.Fatalf("last_error = %+v", a.LastError)
	}
	var due bool
	if err := h.tx.QueryRow(context.Background(),
		`SELECT next_attempt_at BETWEEN now() + interval '23 hours' AND now() + interval '25 hours' FROM geo_areas WHERE id = 'rc-fail'`).Scan(&due); err != nil || !due {
		t.Fatalf("next_attempt_at not in 24 h: %v %v", due, err)
	}
	if a.AppliedRev != 0 || a.ManualRequestedAt != nil || a.WorkingJobID != nil {
		t.Fatalf("after failure: applied %d marker %v working %v", a.AppliedRev, a.ManualRequestedAt, a.WorkingJobID)
	}
	if !slices.Equal(a.Attempt.Done, []string{"source_fetch", "osm_import", "osm_enrich", "dem_download", "brouter_segments"}) ||
		a.Attempt.StepStarted[string(StepCoverageBuild)].IsZero() || !a.Attempt.DEMAdded {
		t.Fatalf("attempt = %+v", a.Attempt)
	}
	if a.OSMGeneration != 1 || a.EnrichedGeneration != 1 {
		t.Fatalf("completed steps not recorded: %d/%d", a.OSMGeneration, a.EnrichedGeneration)
	}
	if b := h.area("rc-other"); b.Pending() {
		t.Fatal("independent area not applied")
	}
	// The area waits for its next attempt: a scheduled run leaves it alone.
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil || len(h.calls) != 0 {
		t.Fatalf("run before the next attempt: %v %v", err, h.calls)
	}

	// "Erneut versuchen" continues the attempt: the done steps are not
	// repeated, coverage keeps its first start time.
	started := a.Attempt.StepStarted[string(StepCoverageBuild)]
	if _, err := Retry(context.Background(), h.tx, "rc-fail", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	delete(h.override, StepCoverageBuild)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("retry run: %v", err)
	}
	if got := h.stepsOf("rc-fail"); !slices.Equal(got, []StepID{StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("retry steps = %v", got)
	}
	if in := h.calls[0].In; !in.Attempt.StepStarted[string(StepCoverageBuild)].Equal(started) {
		t.Fatalf("step start not kept: %v vs %v", in.Attempt.StepStarted, started)
	}
	a = h.area("rc-fail")
	if a.Pending() || a.LastError != nil || a.Attempt.Begun() || len(a.LastRunStats) != len(allSteps) {
		t.Fatalf("after retry: %+v error %v stats %v", a.Attempt, a.LastError, a.LastRunStats)
	}
}

func TestReconcile_KilledRunMarksInterruptedShutdownDoesNot(t *testing.T) {
	h := newRecHarness(t)
	started := time.Now().Add(-30 * time.Minute)
	killed := h.newJob("geodata.reconcile", "failed", "interrupted", started)
	stopped := h.newJob("geodata.reconcile", "failed", "shutdown", started)

	h.addArea("rc-killed", FeatureOSMData)
	h.addArea("rc-stopped", FeatureOSMData)
	for id, job := range map[string]string{"rc-killed": killed, "rc-stopped": stopped} {
		h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import',
			attempt = jsonb_build_object('rev', 1, 'done', jsonb_build_array('source_fetch')) WHERE id = $1`, id, job)
	}
	h.setSource("rc-killed", 7)
	h.setSource("rc-stopped", 7)

	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil {
		t.Fatalf("run: %v", err)
	}
	k := h.area("rc-killed")
	if k.LastError == nil || k.LastError.Code != CodeInterrupted || k.LastError.Step != string(StepOSMImport) || k.LastError.At == nil {
		t.Fatalf("killed area error = %+v", k.LastError)
	}
	if k.WorkingJobID != nil || k.ManualRequestedAt != nil || len(h.stepsOf("rc-killed")) != 0 || !k.Pending() {
		t.Fatalf("killed area: working %v marker %v steps %v", k.WorkingJobID, k.ManualRequestedAt, h.stepsOf("rc-killed"))
	}
	// The stopped area continues its attempt in the same run: the done step
	// is not repeated.
	s := h.area("rc-stopped")
	if s.LastError != nil || s.Pending() {
		t.Fatalf("stopped area: error %+v pending %v", s.LastError, s.Pending())
	}
	if got := h.stepsOf("rc-stopped"); !slices.Equal(got, []StepID{StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("stopped area steps = %v", got)
	}
	// Not retried automatically.
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil || len(h.calls) != 0 {
		t.Fatalf("interrupted area retried: %v %v", err, h.calls)
	}
	// An admin action starts it again.
	if _, err := Retry(context.Background(), h.tx, "rc-killed", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run after retry: %v", err)
	}
	if got := h.stepsOf("rc-killed"); !slices.Equal(got, []StepID{StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("steps after retry = %v", got)
	}
}

func TestReconcile_InterruptedKeepsAMarkerSetAfterTheJobStarted(t *testing.T) {
	h := newRecHarness(t)
	killed := h.newJob("geodata.reconcile", "failed", "interrupted", time.Now().Add(-2*time.Hour))
	h.addArea("rc-later", FeatureOSMData) // marker one hour back: after the job started
	h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import' WHERE id = $1`, "rc-later", killed)
	if _, err := ReleaseStaleAreas(context.Background(), h.tx); err != nil {
		t.Fatal(err)
	}
	a := h.area("rc-later")
	if a.LastError == nil || a.LastError.Code != CodeInterrupted || a.ManualRequestedAt == nil {
		t.Fatalf("error %+v marker %v", a.LastError, a.ManualRequestedAt)
	}
}

// The end of a geodata run releases the areas it could not record (its
// worker died): they show interrupted right away instead of waiting to
// continue until the next run start, and the version is bumped.
func TestReconcile_RunEndReleasesAreasOfAKilledRun(t *testing.T) {
	h := newRecHarness(t)
	ctx := context.Background()
	gate := NewAdoptionGate(nil)
	gate.SetAdopted()
	def := ReconcileDefinition(NewReconciler(ReconcileConfig{DB: h.tx, Steps: StepSet{}}), gate)
	if def.Ended == nil {
		t.Fatal("no end hook")
	}
	before, err := ReadVersion(ctx, h.tx)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing to release: no bump.
	if err := def.Ended(ctx, h.tx); err != nil {
		t.Fatal(err)
	}
	if v, _ := ReadVersion(ctx, h.tx); v != before {
		t.Fatalf("version bumped without a released area: %d -> %d", before, v)
	}
	killed := h.newJob("geodata.reconcile", "failed", "interrupted", time.Now().Add(-30*time.Minute))
	h.addArea("rc-ended", FeatureOSMData)
	h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import' WHERE id = $1`, "rc-ended", killed)
	if err := def.Ended(ctx, h.tx); err != nil {
		t.Fatal(err)
	}
	a := h.area("rc-ended")
	if a.LastError == nil || a.LastError.Code != CodeInterrupted || a.WorkingJobID != nil || a.ManualRequestedAt != nil {
		t.Fatalf("area: error %+v working %v marker %v", a.LastError, a.WorkingJobID, a.ManualRequestedAt)
	}
	if v, _ := ReadVersion(ctx, h.tx); v != before+1 {
		t.Fatalf("version %d, want %d", v, before+1)
	}
}

func TestReconcile_EditDuringRunIsAppliedByTheNextPass(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-edit", FeatureOSMData)
	h.override[StepOSMImport] = func(ctx context.Context, in StepInput) (StepResult, error) {
		fs := []Feature{FeatureOSMData, FeatureElevation}
		if _, err := PatchArea(ctx, h.tx, in.Area.ID, AreaPatch{Features: fs}, ActionOptions{}); err != nil {
			return StepResult{}, err
		}
		return StepResult{Wrote: true}, nil
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	a := h.area("rc-edit")
	if a.AppliedRev != 1 || a.DesiredRev != 2 || a.ManualRequestedAt == nil {
		t.Fatalf("rev %d/%d marker %v", a.AppliedRev, a.DesiredRev, a.ManualRequestedAt)
	}
	if len(h.requests) != 1 || h.requests[0].mode != tasks.Manual {
		t.Fatalf("requests = %v", h.requests)
	}
	delete(h.override, StepOSMImport)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if got := h.stepsOf("rc-edit"); !slices.Equal(got, []StepID{StepDEMDownload}) {
		t.Fatalf("second pass steps = %v", got)
	}
	if a := h.area("rc-edit"); a.Pending() || a.ManualRequestedAt != nil {
		t.Fatalf("not applied: %d/%d", a.AppliedRev, a.DesiredRev)
	}
}

// recSettle applies an area through a run and returns it.
func (h *recHarness) settle(id string) Area {
	h.t.Helper()
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		h.t.Fatalf("settle run: %v", err)
	}
	a := h.area(id)
	if a.Pending() {
		h.t.Fatalf("area %s still pending", id)
	}
	return a
}

func TestReconcile_RefreshRunsTheOSMStepsOnly(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-refresh", AllFeatures...)
	h.settle("rc-refresh")
	// Grid cells vanished meanwhile: a refresh-only pass does not touch them.
	h.exec(`DELETE FROM geo_artifacts`)

	if _, err := RequestRefresh(context.Background(), h.tx, "rc-refresh", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("rc-refresh"); !slices.Equal(got, []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("refresh steps = %v", got)
	}
	a := h.area("rc-refresh")
	if a.RefreshRequestedAt != nil || a.OSMGeneration != 2 || a.DerivedGeneration[FeatureCoverage] != 1 {
		t.Fatalf("after refresh: flag %v gen %d derived %v", a.RefreshRequestedAt, a.OSMGeneration, a.DerivedGeneration)
	}
	// The derived data now lags; "rebuild" brings it up.
	if _, err := RequestRebuild(context.Background(), h.tx, "rc-refresh", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("rebuild run: %v", err)
	}
	if got := h.stepsOf("rc-refresh"); !slices.Equal(got, []StepID{StepDEMDownload, StepBRouterSegments, StepCoverageBuild, StepRoutingTiles}) {
		t.Fatalf("rebuild steps = %v", got)
	}
	if a := h.area("rc-refresh"); a.HasOp(OpRebuild) || a.DerivedGeneration[FeatureRoutingBadRouter] != 2 {
		t.Fatalf("after rebuild: ops %v derived %v", a.RequestedOps, a.DerivedGeneration)
	}
}

func TestReconcile_NoWorkStepIsNotRecorded(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-nowork", FeatureOSMData)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) { return StepResult{NoWork: true}, nil }
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("import failed")
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err == nil {
		t.Fatal("expected a failed run")
	}
	a := h.area("rc-nowork")
	if !slices.Equal(a.Attempt.Done, []string{"source_fetch"}) || a.LastError.Code != CodeStepFailed || a.LastError.Message != "import failed" {
		t.Fatalf("attempt %+v error %+v", a.Attempt, a.LastError)
	}
	delete(h.override, StepOSMImport)
	if _, err := Retry(context.Background(), h.tx, "rc-nowork", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.ageMarkers("rc-nowork")
	// Enrichment reports no work, and the area then fails in a later pass:
	// osm_enrich must not be in done.
	h.exec(`UPDATE geo_areas SET features = '{osm_data,coverage}' WHERE id = 'rc-nowork'`)
	h.override[StepCoverageBuild] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("coverage failed")
	}
	_ = h.run(context.Background(), tasks.TriggerManual)
	a = h.area("rc-nowork")
	if slices.Contains(a.Attempt.Done, string(StepOSMEnrich)) || !slices.Contains(a.Attempt.Done, string(StepOSMImport)) {
		t.Fatalf("done = %v", a.Attempt.Done)
	}
	if _, ok := a.Attempt.StepStarted[string(StepOSMEnrich)]; ok {
		t.Fatalf("no-work step kept a start time: %v", a.Attempt.StepStarted)
	}
}

func TestReconcile_InsufficientDiskFailsOnlyThatArea(t *testing.T) {
	h := newRecHarness(t)
	h.planner = recPlanner{"rc-big": 1 << 40, "rc-small": 1 << 20}
	h.disk = func(n tasks.DiskNeed) tasks.DiskCheck {
		if len(n.Volumes) > 0 && n.Volumes[0].Persistent > 1<<30 {
			return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Volumes: []string{"osm"}, Bytes: 5 << 30}}}
		}
		return tasks.DiskCheck{OK: true}
	}
	h.addArea("rc-big", FeatureOSMData)
	h.addArea("rc-small", FeatureOSMData)
	h.exec(`UPDATE geo_areas SET manual_requested_at = NULL`)

	err := h.run(context.Background(), tasks.TriggerSchedule)
	if err == nil {
		t.Fatal("first insufficient_disk counts as a failure")
	}
	big := h.area("rc-big")
	if big.LastError == nil || big.LastError.Code != CodeInsufficientDisk || big.NextAttemptAt != nil || len(h.stepsOf("rc-big")) != 0 {
		t.Fatalf("big: %+v next %v steps %v", big.LastError, big.NextAttemptAt, h.stepsOf("rc-big"))
	}
	if missing, ok := big.LastError.Params["missing"].([]any); !ok || len(missing) != 1 {
		t.Fatalf("params = %+v", big.LastError.Params)
	}
	if h.area("rc-small").Pending() {
		t.Fatal("small area not applied")
	}
	if len(h.requests) != 0 {
		t.Fatalf("an area that does not fit must not request a rerun: %v", h.requests)
	}
	// Checked again at the next automatic attempt; still no room: recorded,
	// but the run does not fail again.
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil {
		t.Fatalf("second attempt without room: %v", err)
	}
	if big = h.area("rc-big"); big.LastError == nil || big.LastError.Code != CodeInsufficientDisk {
		t.Fatalf("second attempt: %+v", big.LastError)
	}
	// Room again: applied by itself.
	h.disk = nil
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil {
		t.Fatalf("run with room: %v", err)
	}
	if big = h.area("rc-big"); big.Pending() || big.LastError != nil {
		t.Fatalf("big not applied: %+v", big.LastError)
	}
}

// recPlanner returns a plan whose osm volume needs the given bytes per area,
// and the same for its import step.
type recPlanner map[string]int64

func (p recPlanner) DiskPlan(_ context.Context, a Area) (AreaPlan, error) {
	return AreaPlan{ID: a.ID, Steps: []PlanStep{{
		Step: StepOSMImport, Volumes: []PlanVolume{{Name: tasks.VolumeOSM, Persistent: p[a.ID]}},
	}}}, nil
}

func TestReconcile_OverrideHoldsForOneAttempt(t *testing.T) {
	h := newRecHarness(t)
	h.planner = recPlanner{"rc-force": 1 << 40, "rc-plain": 1 << 40}
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Bytes: 1}}}
	}
	n := newTestArea("rc-force", FeatureOSMData)
	n.BBox = recBBox
	if _, err := CreateArea(context.Background(), h.tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	h.ageMarkers("rc-force")
	h.addArea("rc-plain", FeatureOSMData)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("enrich failed")
	}
	h.override[StepOSMImport] = func(_ context.Context, in StepInput) (StepResult, error) {
		if in.Area.ID == "rc-force" && !in.IgnoreDisk {
			t.Errorf("override not passed to the step")
		}
		return StepResult{Wrote: true}, nil
	}
	_ = h.run(context.Background(), tasks.TriggerManual)
	if got := h.stepsOf("rc-force"); !slices.Equal(got, []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("forced area steps = %v", got)
	}
	if got := h.stepsOf("rc-plain"); len(got) != 0 {
		t.Fatalf("the override leaked to another area: %v", got)
	}
	if p := h.area("rc-plain"); p.LastError == nil || p.LastError.Code != CodeInsufficientDisk {
		t.Fatalf("plain area: %+v", p.LastError)
	}
	f := h.area("rc-force")
	if f.ManualRequestedAt != nil || f.ManualIgnoreDisk {
		t.Fatalf("override kept after the failed attempt: %v %v", f.ManualRequestedAt, f.ManualIgnoreDisk)
	}
	// The next attempt checks the disk again.
	if _, err := Retry(context.Background(), h.tx, "rc-force", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err == nil {
		t.Fatal("expected insufficient_disk")
	}
	if f := h.area("rc-force"); f.LastError == nil || f.LastError.Code != CodeInsufficientDisk || len(h.stepsOf("rc-force")) != 0 {
		t.Fatalf("second attempt: %+v %v", f.LastError, h.stepsOf("rc-force"))
	}
}

func TestReconcile_StopCauses(t *testing.T) {
	cases := []struct {
		name      string
		cause     error
		code      string
		retry     bool
		request   bool
		keepMark  bool
		noRecord  bool
		wantError bool
	}{
		{name: "cancelled", cause: tasks.ErrCauseCancelled, code: CodeCancelled, retry: true, wantError: true},
		{name: "timeout", cause: tasks.ErrCauseTimeout, code: CodeTimeout, request: true, wantError: true},
		{name: "disk_low", cause: tasks.ErrCauseDiskLow, code: CodeDiskLow, wantError: true},
		{name: "shutdown", cause: tasks.ErrCauseShutdown, keepMark: true},
		{name: "ownership_lost", cause: tasks.ErrCauseOwnershipLost, keepMark: true, noRecord: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecHarness(t)
			h.limiter = fixedLimit(25 * time.Hour)
			h.addArea("rc-a", FeatureOSMData, FeatureElevation)
			h.addArea("rc-b", FeatureElevation)
			h.exec(`UPDATE geo_areas SET manual_requested_at = manual_requested_at - interval '1 minute' WHERE id = 'rc-a'`)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			h.override[StepOSMEnrich] = func(ctx context.Context, _ StepInput) (StepResult, error) {
				cancel(tc.cause)
				return StepResult{}, ctx.Err()
			}
			err := h.run(ctx, tasks.TriggerManual)
			if !errors.Is(err, tc.cause) {
				t.Fatalf("run error = %v", err)
			}
			if got := h.stepsOf("rc-b"); len(got) != 0 {
				t.Fatalf("a further area started after the stop: %v", got)
			}
			a := h.area("rc-a")
			if tc.noRecord {
				if a.WorkingJobID == nil || *a.WorkingJobID != h.jobID || a.LastError != nil {
					t.Fatalf("ownership lost must write nothing: working %v error %+v", a.WorkingJobID, a.LastError)
				}
				return
			}
			if a.WorkingJobID != nil || a.WorkingStep != nil {
				t.Fatalf("working_* not cleared: %v %v", a.WorkingJobID, a.WorkingStep)
			}
			if tc.code == "" {
				if a.LastError != nil {
					t.Fatalf("shutdown left an error: %+v", a.LastError)
				}
			} else if a.LastError == nil || a.LastError.Code != tc.code || a.LastError.Step != string(StepOSMEnrich) {
				t.Fatalf("last_error = %+v", a.LastError)
			}
			if tc.code == CodeTimeout && a.LastError.Params["limit_seconds"] != float64(25*3600) {
				t.Fatalf("timeout params = %+v", a.LastError.Params)
			}
			if (a.NextAttemptAt != nil) != tc.retry {
				t.Fatalf("next_attempt_at = %v", a.NextAttemptAt)
			}
			if (a.ManualRequestedAt != nil) != tc.keepMark {
				t.Fatalf("manual marker = %v", a.ManualRequestedAt)
			}
			if !slices.Equal(a.Attempt.Done, []string{"source_fetch", "osm_import"}) {
				t.Fatalf("attempt not kept: %+v", a.Attempt)
			}
			if (len(h.requests) == 1) != tc.request {
				t.Fatalf("requests = %v", h.requests)
			}
			if tc.request && h.requests[0].mode != tasks.Manual {
				t.Fatalf("the waiting area carries the marker: request must be manual, got %v", h.requests[0].mode)
			}
			if a.LastError != nil && a.LastError.Code == CodeInterrupted {
				t.Fatal("marked interrupted")
			}
			// The next run start does not mark it interrupted either.
			h.exec(`UPDATE background_jobs SET status = 'failed', error = $2 WHERE id = $1`, h.jobID, tc.name)
			h.jobID = h.newJob("geodata.reconcile", "running", "", time.Time{})
			if _, err := ReleaseStaleAreas(context.Background(), h.tx); err != nil {
				t.Fatal(err)
			}
			if b := h.area("rc-a"); b.LastError != nil && b.LastError.Code == CodeInterrupted {
				t.Fatal("next run start marked the area interrupted")
			}
		})
	}
}

func TestReconcile_ShutdownResumesWithoutRepeatingDoneSteps(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-resume", FeatureOSMData, FeatureElevation, FeatureCoverage)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var firstStart time.Time
	h.override[StepCoverageBuild] = func(ctx context.Context, in StepInput) (StepResult, error) {
		firstStart = in.Attempt.StepStarted[string(StepCoverageBuild)]
		cancel(tasks.ErrCauseShutdown)
		return StepResult{}, ctx.Err()
	}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseShutdown) {
		t.Fatalf("run = %v", err)
	}
	a := h.area("rc-resume")
	if a.ManualRequestedAt == nil || a.LastError != nil || a.WorkingJobID != nil {
		t.Fatalf("after shutdown: marker %v error %+v working %v", a.ManualRequestedAt, a.LastError, a.WorkingJobID)
	}
	// The engine starts the run again after the restart.
	h.exec(`UPDATE background_jobs SET status = 'failed', error = 'shutdown' WHERE id = $1`, h.jobID)
	h.jobID = h.newJob("geodata.reconcile", "running", "", time.Time{})
	delete(h.override, StepCoverageBuild)
	if err := h.run(context.Background(), tasks.TriggerStart); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	if got := h.stepsOf("rc-resume"); !slices.Equal(got, []StepID{StepCoverageBuild}) {
		t.Fatalf("resumed steps = %v", got)
	}
	if got := h.calls[0].In.Attempt.StepStarted[string(StepCoverageBuild)]; firstStart.IsZero() || !got.Equal(firstStart) {
		t.Fatalf("step_started %v, first %v", got, firstStart)
	}
	if h.area("rc-resume").Pending() {
		t.Fatal("not applied after resume")
	}
}

func TestReconcile_NewWorkAfterAFailedAttemptStartsFromStepOne(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-bind", FeatureOSMData)
	h.settle("rc-bind")
	if _, err := RequestRefresh(context.Background(), h.tx, "rc-bind", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.ageMarkers("rc-bind")
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("import failed")
	}
	_ = h.run(context.Background(), tasks.TriggerManual)
	if a := h.area("rc-bind"); !slices.Equal(a.Attempt.Done, []string{"source_fetch"}) {
		t.Fatalf("attempt = %+v", a.Attempt)
	}
	// A re-download asked after the failure is carried out: a new attempt
	// starts from step 1 with the op.
	if _, err := RequestRedownload(context.Background(), h.tx, "rc-bind", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	delete(h.override, StepOSMImport)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("rc-bind"); !slices.Equal(got, []StepID{StepSourceFetch, StepOSMImport, StepOSMEnrich}) {
		t.Fatalf("steps = %v", got)
	}
	if in := h.calls[0].In; !in.Work.HasOp(OpRedownload) || in.Work.RefreshAt == nil {
		t.Fatalf("work passed to source_fetch: %+v", in.Work)
	}
	if a := h.area("rc-bind"); a.Pending() || len(a.RequestedOps) != 0 {
		t.Fatalf("after: ops %v pending %v", a.RequestedOps, a.Pending())
	}
}

func TestReconcile_WindowClosedAppliesOnlyRequestedAreas(t *testing.T) {
	h := newRecHarness(t)
	h.window = false
	h.addArea("rc-manual", FeatureElevation)
	h.addArea("rc-auto", FeatureElevation)
	h.exec(`UPDATE geo_areas SET manual_requested_at = NULL WHERE id = 'rc-auto'`)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(h.stepsOf("rc-auto")) != 0 || len(h.stepsOf("rc-manual")) != 1 {
		t.Fatalf("calls = %v", h.calls)
	}
	if len(h.requests) != 1 || h.requests[0].mode != tasks.Automatic {
		t.Fatalf("requests = %v", h.requests)
	}

	// "Run now" on the reconcile schedule marks every waiting area, so all
	// are applied with the window closed.
	n, err := MarkPendingManual(context.Background(), h.tx)
	if err != nil || n != 1 {
		t.Fatalf("MarkPendingManual = %d, %v", n, err)
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if h.area("rc-auto").Pending() || len(h.requests) != 0 {
		t.Fatalf("calls %v requests %v", h.calls, h.requests)
	}
}

func TestReconcile_MarkPendingManualRules(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rm-plain", FeatureElevation)
	h.addArea("rm-blocked", FeatureElevation)
	h.addArea("rm-marked", FeatureElevation)
	h.addArea("rm-done", FeatureElevation)
	h.addArea("rm-working", FeatureElevation)
	h.exec(`UPDATE geo_areas SET manual_requested_at = NULL WHERE id <> 'rm-marked'`)
	h.exec(`UPDATE geo_areas SET manual_ignore_disk = true WHERE id = 'rm-marked'`)
	h.exec(`UPDATE geo_areas SET last_error = '{"code":"source_too_old"}', next_attempt_at = now() + interval '1 day' WHERE id = 'rm-blocked'`)
	h.exec(`UPDATE geo_areas SET applied_rev = desired_rev WHERE id = 'rm-done'`)
	h.exec(`UPDATE geo_areas SET working_job_id = $1 WHERE id = 'rm-working'`, h.newJob("x", "running", "", time.Time{}))
	h.exec(`UPDATE geo_areas SET last_error = '{"code":"step_failed"}', next_attempt_at = now() + interval '1 day' WHERE id = 'rm-plain'`)
	before := h.area("rm-marked").ManualRequestedAt
	if n, err := MarkPendingManual(context.Background(), h.tx); err != nil || n != 1 {
		t.Fatalf("marked %d, %v", n, err)
	}
	if h.area("rm-plain").ManualRequestedAt == nil {
		t.Fatal("waiting area not marked")
	}
	for _, id := range []string{"rm-blocked", "rm-done", "rm-working"} {
		if h.area(id).ManualRequestedAt != nil {
			t.Fatalf("%s marked", id)
		}
	}
	if m := h.area("rm-marked"); !m.ManualRequestedAt.Equal(*before) || !m.ManualIgnoreDisk {
		t.Fatalf("existing marker changed: %v %v", m.ManualRequestedAt, m.ManualIgnoreDisk)
	}
}

func TestReconcile_DeleteRemovesTheAreaWithTheGuardPaused(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-del", FeatureOSMData, FeatureElevation)
	h.addArea("rc-keep", FeatureElevation)
	h.settle("rc-keep")
	h.settle("rc-del")
	if _, err := RequestDelete(context.Background(), h.tx, "rc-del", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReimport(context.Background(), h.tx, "rc-keep", ActionOptions{}); err == nil {
		t.Fatal("rc-keep has no osm_data")
	}
	h.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1, manual_requested_at = now() - interval '2 hours' WHERE id = 'rc-keep'`)
	h.planner = recPlanner{}
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Bytes: 1}}}
	}
	h.rep.paused = nil
	err := h.run(context.Background(), tasks.TriggerManual)
	if err == nil {
		t.Fatal("rc-keep must fail for lack of room")
	}
	// The removal ran first (before the earlier manual request of rc-keep),
	// without a disk check, with the guard paused.
	if len(h.calls) < 2 || h.calls[0].Step != StepOSMRemove || h.calls[1].Step != StepSourceRemove || h.calls[0].Area != "rc-del" {
		t.Fatalf("calls = %v", h.calls)
	}
	if !slices.Equal(h.rep.paused, []bool{true, false}) {
		t.Fatalf("guard pauses = %v", h.rep.paused)
	}
	if _, err := GetArea(context.Background(), h.tx, "rc-del"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("area not deleted: %v", err)
	}
	if len(h.versions) == 0 {
		t.Fatal("no version bump after the removal")
	}
}

func TestReconcile_DeleteFailureKeepsTheArea(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-delfail", FeatureOSMData)
	h.settle("rc-delfail")
	if _, err := RequestDelete(context.Background(), h.tx, "rc-delfail", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.override[StepOSMRemove] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("remove failed")
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err == nil {
		t.Fatal("expected failure")
	}
	if got := h.stepsOf("rc-delfail"); !slices.Equal(got, []StepID{StepOSMRemove}) {
		t.Fatalf("steps = %v", got)
	}
	a := h.area("rc-delfail")
	if !a.HasOp(OpDelete) || a.LastError == nil || a.LastError.Step != string(StepOSMRemove) {
		t.Fatalf("area: ops %v error %+v", a.RequestedOps, a.LastError)
	}
}

func TestReconcile_RemoveOSMResetsAndKeepsTheArea(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-rmosm", FeatureOSMData, FeatureElevation, FeatureCoverage)
	h.settle("rc-rmosm")
	h.exec(`UPDATE geo_areas SET last_run_stats = jsonb_set(last_run_stats, '{osm_read}',
		'{"generation":1,"latest":{"reason":"memory"},"interrupted":true}') WHERE id='rc-rmosm'`)
	if a := h.area("rc-rmosm"); !a.Import.Interrupted || a.Import.Latest == nil {
		t.Fatalf("missing prior interruption: %+v", a.Import)
	}
	if _, err := PatchArea(context.Background(), h.tx, "rc-rmosm",
		AreaPatch{Features: []Feature{FeatureElevation}, ConfirmRemoveOSM: true}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.exec(`DELETE FROM geo_artifacts WHERE kind = 'dem_cell'`)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := h.stepsOf("rc-rmosm"); !slices.Equal(got, []StepID{StepOSMRemove, StepSourceRemove, StepDEMDownload}) {
		t.Fatalf("steps = %v", got)
	}
	a := h.area("rc-rmosm")
	if a.OSMGeneration != 0 || a.EnrichedGeneration != 0 || len(a.OSMImportedSources) != 0 || a.OSMSourceTimestamp != nil ||
		len(a.DerivedGeneration) != 0 || a.Pending() || len(a.RequestedOps) != 0 {
		t.Fatalf("after remove_osm: %+v", a)
	}
	if _, err := PatchArea(t.Context(), h.tx, a.ID,
		AreaPatch{Features: []Feature{FeatureElevation, FeatureOSMData}}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := h.area(a.ID).Import; got != (ImportState{}) {
		t.Fatalf("old read after adding map data again: %+v", got)
	}
	// An older importer can reuse generation one without writing its path.
	h.exec(`UPDATE geo_areas SET osm_generation = 1 WHERE id=$1`, a.ID)
	if got := h.area(a.ID).Import; got != (ImportState{}) {
		t.Fatalf("old read revived by a legacy import: %+v", got)
	}
}

func TestReconcile_NoDataSurvivesALaterFailure(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-empty", FeatureOSMData, FeatureCoverage)
	h.override[StepOSMImport] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{Wrote: true, NoData: true}, nil
	}
	h.override[StepCoverageBuild] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{}, errors.New("coverage failed")
	}
	_ = h.run(context.Background(), tasks.TriggerManual)
	if _, err := Retry(context.Background(), h.tx, "rc-empty", ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	delete(h.override, StepCoverageBuild)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	a := h.area("rc-empty")
	if a.Pending() || a.LastError == nil || a.LastError.Code != CodeNoData {
		t.Fatalf("pending %v error %+v", a.Pending(), a.LastError)
	}
}

func TestReconcile_AreaVolumes(t *testing.T) {
	h := newRecHarness(t)
	if v, err := AreaVolumes(context.Background(), h.tx); err != nil || len(v) != 0 {
		t.Fatalf("no areas: %v %v", v, err)
	}
	h.addArea("rv-a", FeatureRoutingBRouter)
	h.addArea("rv-b", FeatureOSMData, FeatureCoverage)
	v, err := AreaVolumes(context.Background(), h.tx)
	if err != nil || !slices.Equal(v, []string{tasks.VolumeOSM, tasks.VolumeBRouter, tasks.VolumeCoverage}) {
		t.Fatalf("volumes = %v, %v", v, err)
	}
}

// countingPlanner counts its calls and returns a plan with a measured
// duration; planLimit returns that duration as the limit.
type countingPlanner struct{ calls *int }

func (p countingPlanner) DiskPlan(_ context.Context, a Area) (AreaPlan, error) {
	*p.calls++
	return AreaPlan{ID: a.ID, Seconds: 7200}, nil
}

type planLimit struct{}

func (planLimit) TimeLimit(p AreaPlan) time.Duration { return time.Duration(p.Seconds) * time.Second }

func TestReconcile_EstimateComputedOncePerArea(t *testing.T) {
	h := newRecHarness(t)
	calls := 0
	h.planner = countingPlanner{&calls}
	h.limiter = planLimit{}
	h.addArea("rc-once", FeatureOSMData)
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	// The area's clock starts before planning, with the limit of an empty
	// estimate (the lower bound), and is restarted with the estimate's.
	if calls != 1 || !slices.Equal(h.rep.limits, []time.Duration{0, 2 * time.Hour}) ||
		!slices.Equal(h.rep.units, []string{"rc-once", "rc-once"}) {
		t.Fatalf("planner calls %d, units %v, limits %v", calls, h.rep.units, h.rep.limits)
	}
}

// slowPlanner stops the run with a timeout while it plans, as the engine
// does when the area's clock runs out during the probes.
type slowPlanner struct {
	cancel context.CancelCauseFunc
	rep    *recReporter
	units  *int
}

func (p slowPlanner) DiskPlan(ctx context.Context, a Area) (AreaPlan, error) {
	p.rep.mu.Lock()
	*p.units = len(p.rep.units)
	p.rep.mu.Unlock()
	p.cancel(tasks.ErrCauseTimeout)
	return AreaPlan{}, context.Cause(ctx)
}

// A timeout while the area is planned is the area's own: its clock started
// before planning, and the stored limit is the lower bound in force then.
func TestReconcile_PlanningRunsOnTheAreasClock(t *testing.T) {
	h := newRecHarness(t)
	h.limiter = fixedLimit(25 * time.Hour)
	h.addArea("rc-plan", FeatureOSMData)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	unitsWhilePlanning := 0
	h.planner = slowPlanner{cancel: cancel, rep: h.rep, units: &unitsWhilePlanning}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseTimeout) {
		t.Fatalf("run error = %v", err)
	}
	if unitsWhilePlanning != 1 || h.rep.units[0] != "rc-plan" {
		t.Fatalf("units begun before planning: %d (%v)", unitsWhilePlanning, h.rep.units)
	}
	a := h.area("rc-plan")
	if a.LastError == nil || a.LastError.Code != CodeTimeout || a.LastError.Params["limit_seconds"] != float64(25*3600) {
		t.Fatalf("last_error = %+v", a.LastError)
	}
}

// A run start that releases the area of an ended run bumps the version: the
// ended run may have changed data without bumping.
func TestReconcile_ReleasingAnEndedRunBumpsTheVersion(t *testing.T) {
	h := newRecHarness(t)
	killed := h.newJob("geodata.reconcile", "failed", "interrupted", time.Now().Add(-time.Hour))
	h.addArea("rc-bump", FeatureOSMData)
	h.exec(`UPDATE geo_areas SET working_job_id = $2, working_step = 'osm_import' WHERE id = $1`, "rc-bump", killed)
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(h.calls) != 0 || len(h.versions) != 1 {
		t.Fatalf("steps %v, version bumps %v", h.calls, h.versions)
	}
	// Nothing released: no bump.
	h.versions = nil
	if err := h.run(context.Background(), tasks.TriggerSchedule); err != nil || len(h.versions) != 0 {
		t.Fatalf("run without release: %v, bumps %v", err, h.versions)
	}
}

// step_started comes from the worker's clock, which the builders compare
// with file times, not from the database (inside the test transaction the
// database time stands still at its start).
func TestReconcile_StepStartUsesTheWorkerClock(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-clock", FeatureOSMData)
	time.Sleep(20 * time.Millisecond)
	before := time.Now()
	var seen time.Time
	h.override[StepOSMImport] = func(_ context.Context, in StepInput) (StepResult, error) {
		seen = in.Attempt.StepStarted[string(StepOSMImport)]
		return StepResult{Wrote: true}, nil
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if seen.Before(before) || seen.After(time.Now()) {
		t.Fatalf("step started %v, run began %v", seen, before)
	}
}

// coveragePlanner plans a disk need for coverage_build, so that the run
// checks the disk right before that step starts.
type coveragePlanner struct{}

func (coveragePlanner) DiskPlan(_ context.Context, a Area) (AreaPlan, error) {
	return AreaPlan{ID: a.ID, Steps: []PlanStep{{
		Step: StepCoverageBuild, Volumes: []PlanVolume{{Name: tasks.VolumeCoverage, Persistent: 1}},
	}}}, nil
}

// After a step that found no work the area names no working step until the
// next one starts: a stop in between must not report the idle step.
func TestReconcile_NoWorkClearsTheWorkingStep(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-idle", FeatureOSMData, FeatureCoverage)
	h.override[StepOSMEnrich] = func(context.Context, StepInput) (StepResult, error) {
		return StepResult{NoWork: true}, nil
	}
	h.planner = coveragePlanner{}
	var stored *string
	checked, calls := false, 0
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		// The first check is the area's, before any step; the second is
		// the one before coverage_build, between the idle step and the
		// next one.
		if calls++; calls == 2 {
			checked = true
			if err := h.tx.QueryRow(context.Background(),
				`SELECT working_step FROM geo_areas WHERE id = 'rc-idle'`).Scan(&stored); err != nil {
				h.t.Errorf("read working step: %v", err)
			}
		}
		return tasks.DiskCheck{OK: true}
	}
	if err := h.run(context.Background(), tasks.TriggerManual); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !checked || stored != nil {
		t.Fatalf("checked %v, working step after the idle step = %v", checked, stored)
	}
}

// freeBytesCause is a disk guard cause as the engine sends it.
type freeBytesCause struct{ free int64 }

func (c freeBytesCause) Error() string    { return "disk low" }
func (c freeBytesCause) Unwrap() error    { return tasks.ErrCauseDiskLow }
func (c freeBytesCause) FreeBytes() int64 { return c.free }

func TestReconcile_DiskLowRecordsTheFreeBytes(t *testing.T) {
	h := newRecHarness(t)
	h.addArea("rc-low", FeatureOSMData)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	h.override[StepOSMImport] = func(ctx context.Context, _ StepInput) (StepResult, error) {
		cancel(freeBytesCause{free: 3 << 30})
		return StepResult{}, ctx.Err()
	}
	if err := h.run(ctx, tasks.TriggerManual); !errors.Is(err, tasks.ErrCauseDiskLow) {
		t.Fatalf("run error = %v", err)
	}
	a := h.area("rc-low")
	if a.LastError == nil || a.LastError.Code != CodeDiskLow || a.LastError.Params["free_bytes"] != float64(3<<30) {
		t.Fatalf("last_error = %+v", a.LastError)
	}
}

// preparingSteps is a StepRunner that also prepares runs.
type preparingSteps struct {
	StepSet
	started *[]time.Time
}

func (p preparingSteps) PrepareRun(_ context.Context, started time.Time) {
	*p.started = append(*p.started, started)
}

func TestReconcile_RunStartPreparesTheSteps(t *testing.T) {
	h := newRecHarness(t)
	var calls []time.Time
	before := time.Now()
	r := NewReconciler(ReconcileConfig{DB: h.tx, Steps: preparingSteps{StepSet: h.steps(), started: &calls},
		RequestRun: func(context.Context, tasks.RequestMode) error { return nil }})
	if err := r.Run(context.Background(), tasks.RunContext{JobID: h.jobID, UserID: tasks.SystemUserID}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(calls) != 1 || calls[0].Before(before) || calls[0].After(time.Now()) {
		t.Fatalf("PrepareRun calls %v", calls)
	}
}
