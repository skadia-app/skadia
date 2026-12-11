package geodata

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// offlineWorkers makes the transaction see one live task worker that
// builds the offline map (available) or none, and no failed store probe.
func offlineWorkers(t *testing.T, tx pgx.Tx, available bool) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{`DELETE FROM task_workers`, `UPDATE geo_offline_state SET store_probe_errors = '{}'`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if available {
		if _, err := tx.Exec(ctx, `INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes)
			VALUES ('w-fr-om', 'h', true, '{offline_map}')`); err != nil {
			t.Fatalf("insert worker: %v", err)
		}
	}
}

func TestOfflineFirstRunCheck(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)
	offlineWorkers(t, tx, true)

	box := BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	for _, n := range []NewArea{offlineTestArea("fr-a", box, 10, true), newTestArea("fr-osm", FeatureOSMData),
		offlineTestArea("fr-polar", box, 10, true)} {
		if _, err := CreateArea(ctx, tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
			t.Fatalf("create %s: %v", n.ID, err)
		}
	}
	// An area stored before writes refused geometries without cells.
	if _, err := tx.Exec(ctx, `UPDATE geo_areas SET min_lon = 0, min_lat = 86, max_lon = 10, max_lat = 89
		WHERE id = 'fr-polar'`); err != nil {
		t.Fatal(err)
	}
	spec, err := OfflineAreaSpec("fr-a", AreaKindCatalog, box, 10)
	if err != nil {
		t.Fatal(err)
	}
	cells := offlinemap.CellsOf(spec)
	if len(cells) != 1 {
		t.Fatalf("cells of the test box = %v", cells)
	}
	cell := cells[0].String()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	check := func(what, id string, wantSettled, wantFailed bool) {
		t.Helper()
		a, err := GetArea(ctx, tx, id)
		if err != nil {
			t.Fatal(err)
		}
		settled, failed, err := OfflineFirstRunCheck(ctx, tx, a)
		if err != nil || settled != wantSettled || failed != wantFailed {
			t.Fatalf("%s: settled %v failed %v err %v, want settled %v failed %v",
				what, settled, failed, err, wantSettled, wantFailed)
		}
	}

	check("area without offline_map", "fr-osm", true, false)
	check("area without cells", "fr-polar", true, true)
	check("nothing built", "fr-a", false, false)

	// A run builds the cell for the first time: not settled, also with a
	// failure of an earlier attempt on the row.
	exec(`INSERT INTO geo_offline_cells (cell, working_job_id, error)
		VALUES ($1, gen_random_uuid(), '{"code":"upstream_unavailable"}')`, cell)
	check("first build running", "fr-a", false, false)
	// The attempt failed: settled and failed once the overview settled.
	exec(`UPDATE geo_offline_cells SET working_job_id = NULL WHERE cell = $1`, cell)
	check("cell failed, overview pending", "fr-a", false, false)
	offlineViewOverview(t, tx, "20261207")
	check("cell failed", "fr-a", true, true)

	built := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	exec(`DELETE FROM geo_offline_cells`)
	offlineViewCell(t, tx, cells[0], "20261207", []offlinemap.InputRef{spec.Ref()}, built, 4096)
	check("cell built, overview missing", "fr-a", false, false)
	exec(`INSERT INTO geo_offline_cells (cell, error) VALUES ('overview', '{"code":"verify_failed"}')`)
	check("overview failed", "fr-a", true, true)
	exec(`DELETE FROM geo_offline_cells WHERE cell = 'overview'`)
	offlineViewOverview(t, tx, "20261207")
	check("cell and overview built", "fr-a", true, false)

	// A cell built for another detail of the area does not count.
	stale := spec.Ref()
	stale.MaxZoom = 9
	offlineViewCell(t, tx, cells[0], "20261207", []offlinemap.InputRef{stale}, built, 4096)
	check("another detail", "fr-a", false, false)

	// The area's archive stays served while a run rebuilds the cell and
	// after the rebuild failed.
	offlineViewCell(t, tx, cells[0], "20261207", []offlinemap.InputRef{spec.Ref()}, built, 4096)
	exec(`UPDATE geo_offline_cells SET working_job_id = gen_random_uuid() WHERE cell = $1`, cell)
	check("rebuild running", "fr-a", true, false)
	exec(`UPDATE geo_offline_cells SET working_job_id = NULL, error = '{"code":"upstream_unavailable"}' WHERE cell = $1`, cell)
	check("rebuild failed", "fr-a", true, false)

	// No worker can build the map: the waiting area is settled and failed;
	// an area whose map is served stays ok.
	exec(`DELETE FROM geo_offline_cells WHERE cell = $1`, cell)
	offlineWorkers(t, tx, false)
	check("no worker", "fr-a", true, true)
	exec(`INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ('w-fr-bad', 'h', true, '{osm}')`)
	exec(`UPDATE geo_offline_state SET store_probe_errors = '{"w-fr-bad": {"code": "store_unwritable"}}'`)
	check("store unwritable", "fr-a", true, true)
	offlineViewCell(t, tx, cells[0], "20261207", []offlinemap.InputRef{spec.Ref()}, built, 4096)
	check("built, no worker", "fr-a", true, false)
}

// recHarnessOn returns a reconcile harness on tx, so that a test runs
// geodata.reconcile and geodata.offline_map on the same rows.
func recHarnessOn(t *testing.T, tx pgx.Tx) *recHarness {
	h := &recHarness{t: t, tx: tx, window: true, override: map[StepID]StepFunc{}, rep: &recReporter{}, seq: 100}
	h.jobID = h.newJob("geodata.reconcile", "running", "", time.Time{})
	return h
}

// firstRunHarness runs both tasks that serve the features of requested
// areas on one transaction, each telling requesters at its end as the
// server wires them: geodata.reconcile with OfflineFirstRunCheck among its
// FirstRunChecks, geodata.offline_map through its AfterRun hook with the
// same checks.
type firstRunHarness struct {
	*omHarness
	rec   *recHarness
	admin string
}

func newFirstRunHarness(t *testing.T) *firstRunHarness {
	h := &firstRunHarness{omHarness: newOmHarness(t)}
	offlineWorkers(t, h.tx, true)
	h.rec = recHarnessOn(t, h.tx)
	h.admin = requestTestUser(t, h.tx, true)
	h.b.cfg.AfterRun = func(ctx context.Context, _ Querier) error {
		_, err := NotifyRequestedAreasReady(ctx, h.tx, nil, OfflineFirstRunCheck)
		return err
	}
	return h
}

// requestedArea creates area n for an approved request of a new user and
// returns the request and the user.
func (h *firstRunHarness) requestedArea(n NewArea) (AreaRequest, string) {
	h.t.Helper()
	user := requestTestUser(h.t, h.tx, false)
	r := mustCreateRequest(h.t, h.tx, catalogRequest(user, "luxembourg"))
	n.Approve = &RequestApproval{RequestID: r.ID, AdminID: h.admin}
	if _, err := CreateArea(h.ctx, h.tx, n, ActionOptions{IgnoreDisk: true}); err != nil {
		h.t.Fatalf("create area %s: %v", n.ID, err)
	}
	return r, user
}

func (h *firstRunHarness) reconcile() {
	h.t.Helper()
	rec := h.rec.reconciler()
	rec.cfg.FirstRunChecks = []FirstRunCheck{OfflineFirstRunCheck}
	h.rec.calls, h.rec.requests = nil, nil
	if err := rec.Run(h.ctx, tasks.RunContext{JobID: h.rec.jobID, UserID: tasks.SystemUserID,
		Reporter: h.rec.rep, TriggeredBy: tasks.TriggerManual}); err != nil {
		h.t.Fatalf("reconcile run: %v", err)
	}
}

// notified returns the outcomes of the ready notifications of request r.
func (h *firstRunHarness) notified(r AreaRequest, user string) []any {
	h.t.Helper()
	var out []any
	for _, n := range requestNotifications(h.t, h.tx, user, NotifyAreaRequestReady, r.ID) {
		out = append(out, n["outcome"])
	}
	return out
}

// state returns the area state of request r in its requester's list, as
// the API derives it with checks.
func (h *firstRunHarness) state(r AreaRequest, user string, checks ...FirstRunCheck) string {
	h.t.Helper()
	own, err := ListOwnAreaRequests(h.ctx, h.tx, user, checks...)
	if err != nil {
		h.t.Fatal(err)
	}
	for _, o := range own {
		if o.ID == r.ID {
			return o.AreaState
		}
	}
	h.t.Fatalf("request %s not in its requester's list", r.ID)
	return ""
}

func (h *firstRunHarness) wantNotified(what string, r AreaRequest, user string, outcomes ...string) {
	h.t.Helper()
	got := h.notified(r, user)
	ok := len(got) == len(outcomes)
	for i := 0; ok && i < len(got); i++ {
		ok = got[i] == outcomes[i]
	}
	if !ok {
		h.t.Fatalf("%s: outcomes %v, want %v", what, got, outcomes)
	}
}

func TestFirstRun_MapOnlyAreaIsReadyAfterItsArchive(t *testing.T) {
	h := newFirstRunHarness(t)
	r, user := h.requestedArea(offlineTestArea("fr-map", omA, 9, true))
	if a, err := GetArea(h.ctx, h.tx, "fr-map"); err != nil || a.AppliedRev != a.DesiredRev {
		t.Fatalf("map-only area = %+v %v, want nothing for the reconcile run", a, err)
	}

	// The reconcile run has nothing to do for the area and tells nobody.
	h.reconcile()
	h.wantNotified("after the reconcile run", r, user)
	if got := h.state(r, user, OfflineFirstRunCheck); got != RequestAreaPreparing {
		t.Fatalf("state before the archive = %q", got)
	}
	// Without the check the area would count as ready already.
	if got := h.state(r, user); got != RequestAreaReady {
		t.Fatalf("state without the check = %q", got)
	}

	// The offline run builds the area's cells and tells the requester once.
	h.mustRun(false)
	h.wantNotified("after the offline run", r, user, FirstRunOK)
	if got := h.state(r, user, OfflineFirstRunCheck); got != RequestAreaReady {
		t.Fatalf("state after the archive = %q", got)
	}
	h.mustRun(false)
	h.reconcile()
	h.wantNotified("after further runs", r, user, FirstRunOK)
}

func TestFirstRun_FailedCellsNotifyTheFailure(t *testing.T) {
	h := newFirstRunHarness(t)
	r, user := h.requestedArea(offlineTestArea("fr-fail", omWide, 8, true))
	h.disk = func(tasks.DiskNeed) tasks.DiskCheck {
		return tasks.DiskCheck{Missing: []tasks.DiskShortfall{{Volumes: []string{tasks.VolumeOfflineMap}, Bytes: 1}}}
	}
	if err := h.run(false); err == nil {
		t.Fatal("run without disk space ended without error")
	}
	h.wantNotified("after the failed run", r, user, FirstRunFailed)
	// The failure carries the inputs of its attempt.
	a, err := GetArea(h.ctx, h.tx, "fr-fail")
	if err != nil {
		t.Fatal(err)
	}
	ref, cells, _ := offlineCellsOf(a)
	for _, c := range cells {
		if row := h.row(c.String()); row == nil || row.Err == nil || !slices.Contains(row.ErrInputs, ref) {
			t.Fatalf("failed cell %s = %+v, want an error with the area's input", c, row)
		}
	}
	if got := h.state(r, user, OfflineFirstRunCheck); got != RequestAreaFailed {
		t.Fatalf("state after the failure = %q", got)
	}

	// A later success is not told again; the list shows it.
	h.disk = nil
	h.mustRun(false)
	h.wantNotified("after the successful run", r, user, FirstRunFailed)
	if got := h.state(r, user, OfflineFirstRunCheck); got != RequestAreaReady {
		t.Fatalf("state after the success = %q", got)
	}
}

// mixedArea is an area in bbox with elevation (reconcile work) and the
// offline map.
func mixedArea(id string, bbox BBox) NewArea {
	n := offlineArea(id, new(9), FeatureElevation)
	n.BBox = bbox
	return n
}

func TestFirstRun_AreaWithBothTasksIsToldByTheLastOne(t *testing.T) {
	h := newFirstRunHarness(t)

	// The offline map first: the reconcile run tells the requester.
	first, firstUser := h.requestedArea(mixedArea("fr-mix-a", omA))
	h.mustRun(false)
	h.wantNotified("offline map built, elevation pending", first, firstUser)
	if got := h.state(first, firstUser, OfflineFirstRunCheck); got != RequestAreaPreparing {
		t.Fatalf("state with elevation pending = %q", got)
	}
	h.reconcile()
	h.wantNotified("both settled", first, firstUser, FirstRunOK)

	// The reconcile work first: the offline run tells the requester.
	second, secondUser := h.requestedArea(mixedArea("fr-mix-b", omEast))
	h.reconcile()
	if a, err := GetArea(h.ctx, h.tx, "fr-mix-b"); err != nil || a.Pending() {
		t.Fatalf("reconcile run left the area pending: %+v %v", a, err)
	}
	h.wantNotified("elevation applied, offline map pending", second, secondUser)
	if got := h.state(second, secondUser, OfflineFirstRunCheck); got != RequestAreaPreparing {
		t.Fatalf("state with the offline map pending = %q", got)
	}
	h.mustRun(false)
	h.wantNotified("both settled", second, secondUser, FirstRunOK)
	if got := h.state(second, secondUser, OfflineFirstRunCheck); got != RequestAreaReady {
		t.Fatalf("state after both = %q", got)
	}

	// Later runs of either task tell nobody again.
	h.reconcile()
	h.mustRun(false)
	h.wantNotified("first after further runs", first, firstUser, FirstRunOK)
	h.wantNotified("second after further runs", second, secondUser, FirstRunOK)
}

// An admin action that gives an area cells to be built clears the errors of
// those cells (and of the unpublished overview) that no run holds; other
// cells, a held cell and a published overview keep theirs.
func TestOfflineErrorsClearedWhenAnAreaGainsCells(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)
	box := BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	spec, err := OfflineAreaSpec("fr-clr-a", AreaKindCatalog, box, 10)
	if err != nil {
		t.Fatal(err)
	}
	cells := offlinemap.CellsOf(spec)
	if len(cells) != 1 {
		t.Fatalf("cells of the test box = %v", cells)
	}
	cell, other := cells[0].String(), "6/40/22"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	failAll := func() {
		t.Helper()
		exec(`DELETE FROM geo_offline_cells`)
		exec(`INSERT INTO geo_offline_cells (cell, error, next_attempt_at) VALUES
			($1, '{"code":"interrupted"}', NULL),
			($2, '{"code":"timeout"}', NULL),
			('overview', '{"code":"upstream_unavailable"}', now() + interval '1 day')`, cell, other)
	}
	failed := func() []string {
		t.Helper()
		rows, err := tx.Query(ctx, `SELECT cell FROM geo_offline_cells
			WHERE error IS NOT NULL OR next_attempt_at IS NOT NULL ORDER BY cell`)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := func(what string, cells ...string) {
		t.Helper()
		if got := failed(); !slices.Equal(got, cells) {
			t.Fatalf("%s: failed cells %v, want %v", what, got, cells)
		}
	}
	opts := ActionOptions{IgnoreDisk: true}

	// Added with offline_map.
	failAll()
	n := offlineTestArea("fr-clr-a", box, 10, true)
	if _, err := CreateArea(ctx, tx, n, opts); err != nil {
		t.Fatal(err)
	}
	want("area added", other)

	// Added without offline_map: nothing changes; gaining it clears.
	failAll()
	b := newTestArea("fr-clr-b", FeatureOSMData)
	b.BBox = box
	if _, err := CreateArea(ctx, tx, b, opts); err != nil {
		t.Fatal(err)
	}
	want("area without offline_map added", cell, other, "overview")
	if _, err := PatchArea(ctx, tx, "fr-clr-b", AreaPatch{Label: new("B")}, opts); err != nil {
		t.Fatal(err)
	}
	want("label edited", cell, other, "overview")
	if _, err := PatchArea(ctx, tx, "fr-clr-b",
		AreaPatch{Features: []Feature{FeatureOSMData, FeatureOfflineMap}}, opts); err != nil {
		t.Fatal(err)
	}
	want("feature gained", other)

	// A detail change clears; a cell a run holds keeps its error.
	failAll()
	exec(`UPDATE geo_offline_cells SET working_job_id = gen_random_uuid() WHERE cell = $1`, cell)
	if _, err := PatchArea(ctx, tx, "fr-clr-a", AreaPatch{OfflineMaxZoom: new(11)}, opts); err != nil {
		t.Fatal(err)
	}
	want("detail changed while a run holds the cell", cell, other)

	// The error of a published overview stays: it does not decide anything
	// for the area.
	failAll()
	exec(`DELETE FROM geo_offline_cells WHERE cell = 'overview'`)
	offlineViewOverview(t, tx, "20261207")
	exec(`UPDATE geo_offline_cells SET error = '{"code":"verify_failed"}' WHERE cell = 'overview'`)
	if _, err := PatchArea(ctx, tx, "fr-clr-a", AreaPatch{OfflineMaxZoom: new(12)}, opts); err != nil {
		t.Fatal(err)
	}
	want("detail changed with a published overview", other, "overview")
}

// A failure recorded by an attempt for other areas does not count for an
// area: only the area's own attempt, an unknown attempt or a cell that
// waits for a decision does.
func TestOfflineFirstRunCheck_ErrorOfAnotherAttempt(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	clearOfflineAreas(t, tx)
	offlineWorkers(t, tx, true)
	box := BBox{MinLon: 12.1, MinLat: 46.1, MaxLon: 12.4, MaxLat: 46.4}
	if _, err := CreateArea(ctx, tx, offlineTestArea("fr-oth-b", box, 10, true), ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	b, err := GetArea(ctx, tx, "fr-oth-b")
	if err != nil {
		t.Fatal(err)
	}
	ref, cells, ok := offlineCellsOf(b)
	if !ok || len(cells) != 1 {
		t.Fatalf("cells of the test box = %v", cells)
	}
	cell := cells[0].String()
	offlineViewOverview(t, tx, "20261207")
	other := offlinemap.InputRef{AreaID: "fr-oth-a", GeomHash: "h-a", MaxZoom: 10}
	setError := func(code string, inputs []offlinemap.InputRef) {
		t.Helper()
		raw, err := json.Marshal(offlineCellError{ErrorInfo: ErrorInfo{Code: code}, Inputs: inputs})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO geo_offline_cells (cell, error) VALUES ($1, $2::jsonb)
			ON CONFLICT (cell) DO UPDATE SET error = EXCLUDED.error`, cell, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, wantSettled, wantFailed bool) {
		t.Helper()
		settled, failed, err := OfflineFirstRunCheck(ctx, tx, b)
		if err != nil || settled != wantSettled || failed != wantFailed {
			t.Fatalf("%s: settled %v failed %v err %v, want settled %v failed %v",
				what, settled, failed, err, wantSettled, wantFailed)
		}
		states, err := OfflineAreaStates(ctx, tx, []Area{b})
		if err != nil {
			t.Fatal(err)
		}
		if got := states[b.ID].State == OfflineStateFailed; got != wantFailed {
			t.Fatalf("%s: view state %q, want failed %v", what, states[b.ID].State, wantFailed)
		}
	}

	setError(CodeUpstreamUnavailable, []offlinemap.InputRef{other})
	check("attempt for another area", false, false)
	setError(CodeUpstreamUnavailable, []offlinemap.InputRef{other, ref})
	check("attempt with the area", true, true)
	setError(CodeUpstreamUnavailable, nil)
	check("unknown attempt", true, true)
	setError(CodeTimeout, []offlinemap.InputRef{other})
	check("attempt for another area waiting for a decision", true, true)
}

// The scenario of an old failure: a cell failed for another area, then a
// requested area touches it. Neither the reconcile run nor the view treat
// the new area as failed; the offline run builds the cell and the
// requester is told once that the area is ready.
func TestFirstRun_OldErrorOfAnotherAreaDoesNotCount(t *testing.T) {
	h := newFirstRunHarness(t)
	h.area("fr-old-a", omA, 9, true)
	h.mustRun(false)
	h.exec(`UPDATE geo_offline_cells
	           SET error = '{"code":"upstream_unavailable"}', next_attempt_at = now() + interval '1 day'
	         WHERE cell = $1`, cellW.String())

	r, user := h.requestedArea(offlineTestArea("fr-old-b", omB, 9, true))
	b, err := GetArea(h.ctx, h.tx, "fr-old-b")
	if err != nil {
		t.Fatal(err)
	}
	if settled, failed, err := OfflineFirstRunCheck(h.ctx, h.tx, b); err != nil || settled || failed {
		t.Fatalf("check after the request: settled %v failed %v err %v", settled, failed, err)
	}
	states, err := OfflineAreaStates(h.ctx, h.tx, []Area{b})
	if err != nil {
		t.Fatal(err)
	}
	if s := states[b.ID].State; s == OfflineStateFailed {
		t.Fatalf("view state of the new area = %q", s)
	}
	h.reconcile()
	h.wantNotified("after the reconcile run", r, user)

	h.mustRun(false)
	h.wantNotified("after the offline run", r, user, FirstRunOK)
	h.mustRun(false)
	h.reconcile()
	h.wantNotified("after further runs", r, user, FirstRunOK)
}
