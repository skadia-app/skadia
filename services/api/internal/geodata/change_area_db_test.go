package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// changeHarness runs geodata.change_area inside one rolled-back
// transaction, with one test admin, one plain user and a recorded reconcile
// request.
type changeHarness struct {
	t          *testing.T
	tx         pgx.Tx
	admin      string
	user       string
	requests   []tasks.RequestMode
	offline    []tasks.RequestMode // requests of geodata.offline_map
	gate       *OfflineGate        // ChangeAreaConfig.OfflineGate answers this
	notOffered map[string]bool
	changer    *AreaChanger
	reporter   *messageReporter
}

// messageReporter records the last message a run set.
type messageReporter struct {
	code   string
	params map[string]any
}

func (r *messageReporter) SetPhase(string)                 {}
func (r *messageReporter) SetTotal(int64)                  {}
func (r *messageReporter) SetProgress(int64)               {}
func (r *messageReporter) BeginUnit(string, time.Duration) {}
func (r *messageReporter) PauseDiskGuard(bool)             {}
func (r *messageReporter) SetMessage(code string, params map[string]any) {
	r.code, r.params = code, params
}

func newChangeHarness(t *testing.T) *changeHarness {
	t.Helper()
	h := &changeHarness{t: t, tx: storeTestTx(t), notOffered: map[string]bool{}, reporter: &messageReporter{}}
	ctx := context.Background()
	for _, admin := range []bool{true, false} {
		id := uuid.NewString()
		if _, err := h.tx.Exec(ctx, `
			INSERT INTO users (id, username, email, email_verified, registration_source, is_admin)
			VALUES ($1, $2, $3, true, 'test', $4)`, id, "chg_"+id[:8], "chg_"+id[:8]+"@example.com", admin); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if admin {
			h.admin = id
		} else {
			h.user = id
		}
	}
	h.changer = NewAreaChanger(ChangeAreaConfig{
		DB:         h.tx,
		Configured: func(c string) bool { return !h.notOffered[c] },
		RequestRun: func(_ context.Context, mode tasks.RequestMode) error {
			h.requests = append(h.requests, mode)
			return nil
		},
		RequestOfflineRun: func(_ context.Context, mode tasks.RequestMode) error {
			h.offline = append(h.offline, mode)
			return nil
		},
		OfflineGate: func(context.Context) (*OfflineGate, error) { return h.gate, nil },
	})
	return h
}

// area creates a settled area with the features and returns it.
func (h *changeHarness) area(id string, fs ...Feature) Area {
	h.t.Helper()
	if _, err := CreateArea(context.Background(), h.tx, newTestArea(id, fs...), ActionOptions{}); err != nil {
		h.t.Fatal(err)
	}
	settle(h.t, h.tx, id)
	return mustArea(h.t, h.tx, id)
}

// run runs the task with params p, as a run without a row, and returns its
// result.
func (h *changeHarness) run(p ChangeAreaParams) error {
	h.t.Helper()
	return h.runJob(uuid.NewString(), p)
}

// runJob runs the task with params p as run jobID and returns its result.
func (h *changeHarness) runJob(jobID string, p ChangeAreaParams) error {
	h.t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := ParseChangeAreaParams(raw); err != nil {
		h.t.Fatalf("params %s refused: %v", raw, err)
	}
	return h.changer.Run(context.Background(), tasks.RunContext{
		JobID: jobID, UserID: tasks.SystemUserID, Params: raw, TriggeredBy: tasks.TriggerSchedule, Reporter: h.reporter,
	})
}

// schedule stores a once schedule of the task with params p and returns
// its id.
func (h *changeHarness) schedule(p ChangeAreaParams) string {
	h.t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		h.t.Fatal(err)
	}
	var id string
	if err := h.tx.QueryRow(context.Background(), `
		INSERT INTO task_schedules (task_key, scope, params, kind, timezone, run_at, next_run_at)
		VALUES ($1, 'system', $2::jsonb, 'once', 'UTC', now(), now()) RETURNING id::text`, ChangeAreaKey, raw).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// job stores a run of schedule scheduleID with metadata meta and returns
// its id.
func (h *changeHarness) job(scheduleID, status, meta string) string {
	h.t.Helper()
	var id string
	if err := h.tx.QueryRow(context.Background(), `
		INSERT INTO background_jobs (user_id, job_type, status, task_key, schedule_id, triggered_by, attempt, metadata)
		VALUES ('system', $1, $2, $1, $3::uuid, 'schedule', 1, $4::jsonb) RETURNING id::text`,
		ChangeAreaKey, status, scheduleID, meta).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

type changeNote struct {
	Key    string         `json:"key"`
	Params map[string]any `json:"params"`
}

// notes returns the notifications of userID in the order they were created
// and removes them, so that each step sees its own.
func (h *changeHarness) notes(userID string) []changeNote {
	h.t.Helper()
	ctx := context.Background()
	rows, err := h.tx.Query(ctx, `SELECT category, data FROM notifications WHERE user_id = $1 ORDER BY created_at, id`, userID)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []changeNote
	for rows.Next() {
		var (
			cat string
			raw []byte
			n   changeNote
		)
		if err := rows.Scan(&cat, &raw); err != nil {
			h.t.Fatal(err)
		}
		if cat != NotificationCategory {
			h.t.Errorf("category = %q", cat)
		}
		if err := json.Unmarshal(raw, &n); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.tx.Exec(ctx, `DELETE FROM notifications WHERE user_id = $1`, userID); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// expectNote checks that the admin got exactly one notification with key
// and reason, and the plain user none.
func (h *changeHarness) expectNote(key, label, reason string) changeNote {
	h.t.Helper()
	if n := h.notes(h.user); len(n) != 0 {
		h.t.Errorf("plain user got %d notifications", len(n))
	}
	n := h.notes(h.admin)
	if len(n) != 1 {
		h.t.Fatalf("admin got %d notifications, want 1: %+v", len(n), n)
	}
	got := n[0]
	if got.Key != key || got.Params["label"] != label {
		h.t.Fatalf("notification = %+v, want key %s label %q", got, key, label)
	}
	if reason == "" && got.Params["reason"] != nil || reason != "" && got.Params["reason"] != reason {
		h.t.Fatalf("reason = %v, want %q", got.Params["reason"], reason)
	}
	return got
}

func skipOf(err error) *tasks.SkippedError {
	se, _ := errors.AsType[*tasks.SkippedError](err)
	return se
}

func TestChangeArea_FeaturesWithoutManualMarker(t *testing.T) {
	h := newChangeHarness(t)
	a := h.area("ca-feat", FeatureOSMData, FeatureElevation, FeatureRoutingBRouter)

	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Label: "Old label",
		AddFeatures: []Feature{FeatureCoverage}, RemoveFeatures: []Feature{FeatureRoutingBRouter}})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	got := mustArea(t, h.tx, a.ID)
	if !slices.Equal(got.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage}) {
		t.Fatalf("features = %v", got.Features)
	}
	if got.DesiredRev != a.DesiredRev+1 || !got.Pending() || got.ManualRequestedAt != nil {
		t.Fatalf("rev %d→%d, pending %v, manual %v", a.DesiredRev, got.DesiredRev, got.Pending(), got.ManualRequestedAt)
	}
	if !slices.Equal(h.requests, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests = %v", h.requests)
	}
	// The label is the area's current one, not the planned one.
	n := h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
	if fs, _ := n.Params["add_features"].([]any); len(fs) != 1 || fs[0] != "coverage" {
		t.Errorf("add_features = %v", n.Params["add_features"])
	}
	if fs, _ := n.Params["remove_features"].([]any); len(fs) != 1 || fs[0] != "routing_brouter" {
		t.Errorf("remove_features = %v", n.Params["remove_features"])
	}
	if n.Params["auto_update"] != nil || n.Params["delete"] != false || n.Params["run_requested"] != true ||
		n.Params["area_id"] != a.ID || n.Params["kind"] != a.Kind {
		t.Errorf("params = %v", n.Params)
	}
	if _, ok := n.Params["region_id"]; !ok {
		t.Errorf("params lack region_id: %v", n.Params)
	}

	// A change that is in place already changes nothing and requests no
	// run; it is reported as applied with an empty change.
	settle(t, h.tx, a.ID)
	h.requests = nil
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureCoverage}}); err != nil {
		t.Fatal(err)
	}
	if again := mustArea(t, h.tx, a.ID); again.DesiredRev != got.DesiredRev || again.Pending() || len(h.requests) != 0 {
		t.Fatalf("no-op change: rev %d, pending %v, requests %v", again.DesiredRev, again.Pending(), h.requests)
	}
	n = h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
	if fs, _ := n.Params["add_features"].([]any); len(fs) != 0 || n.Params["run_requested"] != false {
		t.Errorf("no-op params = %v", n.Params)
	}

	// Only the part of a change that is not in place is reported.
	h.requests = nil
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt,
		AddFeatures: []Feature{FeatureCoverage, FeatureRoutingBRouter}, RemoveFeatures: []Feature{FeatureRoutingBadRouter}}); err != nil {
		t.Fatal(err)
	}
	n = h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
	if fs, _ := n.Params["add_features"].([]any); len(fs) != 1 || fs[0] != "routing_brouter" {
		t.Errorf("add_features = %v", n.Params["add_features"])
	}
	if fs, _ := n.Params["remove_features"].([]any); len(fs) != 0 || n.Params["run_requested"] != true {
		t.Errorf("params = %v", n.Params)
	}
}

func TestChangeArea_AutoUpdateOnlyAndAdminMarkerKept(t *testing.T) {
	h := newChangeHarness(t)
	a := h.area("ca-auto", FeatureOSMData)
	off := false
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AutoUpdate: &off}); err != nil {
		t.Fatal(err)
	}
	got := mustArea(t, h.tx, a.ID)
	if got.AutoUpdate || got.DesiredRev != a.DesiredRev || got.Pending() || len(h.requests) != 0 {
		t.Fatalf("auto_update only: %+v, requests %v", got, h.requests)
	}
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["auto_update"] != false ||
		n.Params["run_requested"] != false {
		t.Fatalf("params = %v", n.Params)
	}
	// Automatic updates already as planned: reported as unchanged.
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AutoUpdate: &off}); err != nil {
		t.Fatal(err)
	}
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["auto_update"] != nil {
		t.Fatalf("unchanged auto_update = %v", n.Params["auto_update"])
	}

	// A marker an admin set stays.
	if _, err := RequestRefresh(context.Background(), h.tx, a.ID, ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	marked := mustArea(t, h.tx, a.ID)
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureElevation}}); err != nil {
		t.Fatal(err)
	}
	got = mustArea(t, h.tx, a.ID)
	if got.ManualRequestedAt == nil || !got.ManualRequestedAt.Equal(*marked.ManualRequestedAt) || !got.ManualIgnoreDisk {
		t.Fatalf("admin marker = %v / %v, want kept", got.ManualRequestedAt, got.ManualIgnoreDisk)
	}
	h.notes(h.admin)
}

func TestChangeArea_PlannedRemoval(t *testing.T) {
	h := newChangeHarness(t)
	a := h.area("ca-del", FeatureOSMData)
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	got := mustArea(t, h.tx, a.ID)
	if !got.HasOp(OpDelete) || got.DesiredRev != a.DesiredRev+1 || got.ManualRequestedAt != nil {
		t.Fatalf("after the planned removal: ops %v, rev %d, manual %v", got.RequestedOps, got.DesiredRev, got.ManualRequestedAt)
	}
	if !slices.Equal(h.requests, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests = %v", h.requests)
	}
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["delete"] != true || n.Params["run_requested"] != true {
		t.Fatalf("params = %v", n.Params)
	}

	// A second plan for the same area now ends for good: it is being
	// deleted.
	h.requests = nil
	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaDeleting {
		t.Fatalf("plan on an area being deleted = %v", err)
	}
	h.expectNote(NotifyPlannedChangeSkipped, a.Label, SkipAreaDeleting)
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureElevation}})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaDeleting {
		t.Fatalf("feature plan on an area being deleted = %v", err)
	}
	h.expectNote(NotifyPlannedChangeSkipped, a.Label, SkipAreaDeleting)
	if len(h.requests) != 0 {
		t.Fatalf("skips requested runs: %v", h.requests)
	}
}

func TestChangeArea_RemovalWhileWorkingWaits(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	a := h.area("ca-busy", FeatureOSMData)
	jobID := uuid.NewString()
	if _, err := h.tx.Exec(ctx, `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'ca_geodata_test', 'running')`, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = $2 WHERE id = $1`, a.ID, jobID); err != nil {
		t.Fatal(err)
	}
	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true})
	se := skipOf(err)
	if se == nil || se.Final || se.Reason != SkipAreaWorking || se.RetryAfter != 10*time.Minute {
		t.Fatalf("removal while working = %v", err)
	}
	if got := mustArea(t, h.tx, a.ID); got.HasOp(OpDelete) || got.DesiredRev != a.DesiredRev {
		t.Fatalf("area changed: %+v", got)
	}
	if n := h.notes(h.admin); len(n) != 0 || len(h.requests) != 0 {
		t.Fatalf("a waiting removal notified (%v) or requested (%v)", n, h.requests)
	}

	// A change of features does not wait for the run (as the API).
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureElevation}}); err != nil {
		t.Fatalf("feature change while working: %v", err)
	}
	h.expectNote(NotifyPlannedChangeApplied, a.Label, "")

	// Once the run ended, the removal goes through.
	if _, err := h.tx.Exec(ctx, `UPDATE background_jobs SET status = 'completed' WHERE id = $1`, jobID); err != nil {
		t.Fatal(err)
	}
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true}); err != nil {
		t.Fatalf("removal after the run: %v", err)
	}
	if !mustArea(t, h.tx, a.ID).HasOp(OpDelete) {
		t.Fatal("removal not requested")
	}
}

func TestChangeArea_AreaGoneOrAddedAgain(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()

	// Never existed (or deleted): the planned label and kind are used.
	err := h.run(ChangeAreaParams{AreaID: "andorra", AreaCreatedAt: time.Now(), Label: "Planned land", Kind: AreaKindCatalog,
		Delete: true, Confirmed: true})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaGone {
		t.Fatalf("missing area = %v", err)
	}
	if n := h.expectNote(NotifyPlannedChangeSkipped, "Planned land", SkipAreaGone); n.Params["area_id"] != "andorra" ||
		n.Params["kind"] != AreaKindCatalog || n.Params["region_id"] != "andorra" ||
		fmt.Sprint(n.Params["iso"]) != "[AD]" || n.Params["label_default"] != false {
		t.Errorf("params = %v", n.Params)
	}
	// Without a planned label the id stands in.
	err = h.run(ChangeAreaParams{AreaID: "ca-none", AreaCreatedAt: time.Now(), AddFeatures: []Feature{FeatureElevation}})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaGone {
		t.Fatalf("missing area = %v", err)
	}
	h.expectNote(NotifyPlannedChangeSkipped, "ca-none", SkipAreaGone)

	// Added again under the same id: the plan does not apply to it.
	a := h.area("ca-again", FeatureOSMData)
	planned := a.CreatedAt.Add(-time.Hour)
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: planned, Label: "Former land", AddFeatures: []Feature{FeatureElevation}})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaGone {
		t.Fatalf("area added again = %v", err)
	}
	// The notification names the planned area, not the new one.
	h.expectNote(NotifyPlannedChangeSkipped, "Former land", SkipAreaGone)
	if got := mustArea(t, h.tx, a.ID); got.HasFeature(FeatureElevation) || got.DesiredRev != a.DesiredRev {
		t.Fatalf("the new area was changed: %+v", got)
	}

	// The binding holds on the locked row as well.
	if _, err := EditArea(ctx, h.tx, a.ID, EditRequest{AddFeatures: []string{"elevation"}}, nil,
		ActionOptions{Automatic: true, CreatedAt: &planned}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("EditArea bound to another creation = %v", err)
	}
	if _, err := RequestDelete(ctx, h.tx, a.ID, ActionOptions{Automatic: true, CreatedAt: &planned}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RequestDelete bound to another creation = %v", err)
	}
	if len(h.requests) != 0 {
		t.Fatalf("skips requested runs: %v", h.requests)
	}
}

func TestChangeArea_RefusedChangeFailsWithoutRetry(t *testing.T) {
	h := newChangeHarness(t)
	a := h.area("ca-refuse", FeatureOSMData, FeatureCoverage)

	// refused checks a refusal: permanent and notified, the run's message
	// and exactly one admin notification with the same params.
	refused := func(what string, err error, reason string, feature, requires any) {
		t.Helper()
		if fe, ok := errors.AsType[*FeatureError](err); !tasks.IsPermanent(err) || !tasks.IsNotified(err) || !ok || fe.Code != reason {
			t.Fatalf("%s = %v", what, err)
		}
		if h.reporter.code != MessagePlannedChangeRefused {
			t.Fatalf("%s: message %q", what, h.reporter.code)
		}
		want := map[string]any{"label": a.Label, "area_id": a.ID, "kind": a.Kind, "region_id": nil,
			"label_default": false, "reason": reason, "feature": feature, "requires": requires}
		n := h.expectNote(NotifyPlannedChangeFailed, a.Label, reason)
		for k, v := range want {
			if h.reporter.params[k] != v || n.Params[k] != v {
				t.Errorf("%s: %s = %v (message) / %v (notification), want %v", what, k, h.reporter.params[k], n.Params[k], v)
			}
		}
		// The test area is no catalogue region: no codes.
		if fmt.Sprint(h.reporter.params["iso"]) != "[]" || fmt.Sprint(n.Params["iso"]) != "[]" {
			t.Errorf("%s: iso %v / %v", what, h.reporter.params["iso"], n.Params["iso"])
		}
		if len(h.reporter.params) != len(want)+1 || len(n.Params) != len(want)+1 {
			t.Errorf("%s: params %v / %v", what, h.reporter.params, n.Params)
		}
		h.reporter.code, h.reporter.params = "", nil
	}
	// A feature this server no longer offers.
	h.notOffered[capabilities.KeyDEMCorrection] = true
	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureElevation}})
	refused("not offered", err, CodeFeatureNotOffered, "elevation", nil)
	// A broken requirement: coverage needs osm_data.
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, RemoveFeatures: []Feature{FeatureOSMData}, Confirmed: true})
	refused("requirement", err, CodeRequirementMissing, "coverage", "osm_data")
	// Nothing left.
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt,
		RemoveFeatures: []Feature{FeatureOSMData, FeatureCoverage}, Confirmed: true})
	refused("empty set", err, CodeNoFeature, nil, nil)
	// Params the engine would refuse fail without retry as well; the engine
	// reports that failure.
	err = h.changer.Run(context.Background(), tasks.RunContext{Params: json.RawMessage(`{"area_id":"ca-refuse"}`)})
	if !tasks.IsPermanent(err) || tasks.IsNotified(err) || !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("invalid params = %v", err)
	}
	if got := mustArea(t, h.tx, a.ID); got.DesiredRev != a.DesiredRev || !slices.Equal(got.Features, a.Features) {
		t.Fatalf("refused change was stored: %+v", got)
	}
	if n := h.notes(h.admin); len(n) != 0 || len(h.requests) != 0 {
		t.Fatalf("invalid params notified (%v) or requested (%v)", n, h.requests)
	}

	// The feature the area keeps is accepted although no longer offered.
	h.notOffered[capabilities.KeyCoverage] = true
	off := false
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AutoUpdate: &off}); err != nil {
		t.Fatalf("change keeping a feature no longer offered: %v", err)
	}
}

// A retry of a run whose change was committed (its completion failed after
// the commit) neither applies nor reports the change again: the first run
// marked itself in the same transaction.
func TestChangeArea_RetryAfterCommitIsIdempotent(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	a := h.area("ca-retry", FeatureOSMData)
	p := ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true}
	sid := h.schedule(p)
	first := h.job(sid, "running", "{}")
	if err := h.runJob(first, p); err != nil {
		t.Fatal(err)
	}
	h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
	var marked bool
	if err := h.tx.QueryRow(ctx, `SELECT metadata->'planned_change_applied' = 'true'::jsonb FROM background_jobs WHERE id = $1::uuid`,
		first).Scan(&marked); err != nil || !marked {
		t.Fatalf("first run not marked: %v, %v", marked, err)
	}
	if _, err := h.tx.Exec(ctx, `UPDATE background_jobs SET status = 'failed', error = 'interrupted' WHERE id = $1::uuid`, first); err != nil {
		t.Fatal(err)
	}
	h.requests = nil
	retry := h.job(sid, "running", "{}")
	if err := h.runJob(retry, p); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := h.notes(h.admin); len(n) != 0 || len(h.requests) != 0 {
		t.Fatalf("retry notified (%v) or requested (%v)", n, h.requests)
	}

	if _, err := h.tx.Exec(ctx, `UPDATE background_jobs SET status = 'completed' WHERE id = $1::uuid`, retry); err != nil {
		t.Fatal(err)
	}

	// A run of another schedule is not affected.
	b := h.area("ca-retry-b", FeatureOSMData)
	q := ChangeAreaParams{AreaID: b.ID, AreaCreatedAt: b.CreatedAt, AddFeatures: []Feature{FeatureElevation}}
	if err := h.runJob(h.job(h.schedule(q), "running", "{}"), q); err != nil {
		t.Fatal(err)
	}
	if !mustArea(t, h.tx, b.ID).HasFeature(FeatureElevation) {
		t.Fatal("change of another schedule not applied")
	}
	h.expectNote(NotifyPlannedChangeApplied, b.Label, "")
}

// A planned removal that keeps waiting for a run backs off: 10 min, 30 min,
// 1 h, then 2 h, counted from the schedule's earlier area_working skips.
func TestChangeArea_WorkingRetryBacksOff(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	a := h.area("ca-backoff", FeatureOSMData)
	busy := uuid.NewString()
	if _, err := h.tx.Exec(ctx, `INSERT INTO background_jobs (id, user_id, job_type, status) VALUES ($1, 'system', 'ca_geodata_test', 'running')`, busy); err != nil {
		t.Fatal(err)
	}
	if _, err := h.tx.Exec(ctx, `UPDATE geo_areas SET working_job_id = $2 WHERE id = $1`, a.ID, busy); err != nil {
		t.Fatal(err)
	}
	p := ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, Delete: true, Confirmed: true}
	sid := h.schedule(p)
	for i, want := range []time.Duration{10 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 2 * time.Hour} {
		run := h.job(sid, "running", "{}")
		se := skipOf(h.runJob(run, p))
		if se == nil || se.Reason != SkipAreaWorking || se.RetryAfter != want {
			t.Fatalf("skip %d = %+v, want retry after %s", i+1, se, want)
		}
		// What the engine records for the skipped run.
		if _, err := h.tx.Exec(ctx, `UPDATE background_jobs SET status = 'completed',
			metadata = metadata || '{"skipped": true, "skip_reason": "area_working"}'::jsonb WHERE id = $1::uuid`, run); err != nil {
			t.Fatal(err)
		}
	}
	if n := h.notes(h.admin); len(n) != 0 {
		t.Fatalf("waiting removal notified: %v", n)
	}
}

func TestChangeArea_OfflineMap(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	resetOfflineState(t, h.tx)
	a := h.area("ca-off", FeatureOSMData)

	// Adding offline_map: no reconcile run, an offline run, the default
	// detail; the notification names it.
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureOfflineMap}}); err != nil {
		t.Fatalf("add offline_map: %v", err)
	}
	got := mustArea(t, h.tx, a.ID)
	if !got.HasFeature(FeatureOfflineMap) || *got.OfflineMaxZoom != DefaultOfflineDetail || got.DesiredRev != a.DesiredRev ||
		got.Pending() || got.ManualRequestedAt != nil {
		t.Fatalf("after adding: %+v", got)
	}
	if len(h.requests) != 0 || !slices.Equal(h.offline, []tasks.RequestMode{tasks.Automatic}) {
		t.Fatalf("requests reconcile %v offline %v", h.requests, h.offline)
	}
	n := h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
	if fs, _ := n.Params["add_features"].([]any); len(fs) != 1 || fs[0] != "offline_map" ||
		n.Params["offline_detail"] != float64(DefaultOfflineDetail) || n.Params["run_requested"] != true {
		t.Fatalf("params = %v", n.Params)
	}

	// The detail alone.
	h.offline = nil
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, OfflineDetail: new(15)}); err != nil {
		t.Fatalf("detail: %v", err)
	}
	if got := mustArea(t, h.tx, a.ID); *got.OfflineMaxZoom != 15 || len(h.offline) != 1 || len(h.requests) != 0 {
		t.Fatalf("detail 15: %v, offline %v reconcile %v", got.OfflineMaxZoom, h.offline, h.requests)
	}
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["offline_detail"] != float64(15) {
		t.Fatalf("detail params = %v", n.Params)
	}
	// The same detail again: nothing to do.
	h.offline = nil
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, OfflineDetail: new(15)}); err != nil {
		t.Fatal(err)
	}
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["offline_detail"] != nil ||
		n.Params["run_requested"] != false || len(h.offline) != 0 {
		t.Fatalf("same detail: %v, offline %v", n.Params, h.offline)
	}

	// A detail for an area that lost the feature meanwhile is refused.
	if _, err := EditArea(ctx, h.tx, a.ID, EditRequest{RemoveFeatures: []string{"offline_map"}}, nil, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, OfflineDetail: new(12)})
	if err == nil || h.reporter.code != MessagePlannedChangeRefused || h.reporter.params["reason"] != CodeOfflineDetailWithoutFeature {
		t.Fatalf("detail without feature: %v, message %s %v", err, h.reporter.code, h.reporter.params)
	}
	h.expectNote(NotifyPlannedChangeFailed, a.Label, CodeOfflineDetailWithoutFeature)

	// A planned change never confirms the legacy replacement, and an
	// unavailable offline map refuses it.
	h.gate = &OfflineGate{LegacyArchive: true}
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureOfflineMap}})
	if err == nil || h.reporter.params["reason"] != CodeOfflineLegacyConfirmRequired {
		t.Fatalf("over the legacy archive: %v, %v", err, h.reporter.params)
	}
	h.expectNote(NotifyPlannedChangeFailed, a.Label, CodeOfflineLegacyConfirmRequired)
	h.gate = &OfflineGate{Unavailable: OfflineNoWorker}
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureOfflineMap}})
	if err == nil || h.reporter.params["reason"] != CodeOfflineUnavailable {
		t.Fatalf("unavailable: %v, %v", err, h.reporter.params)
	}
	h.expectNote(NotifyPlannedChangeFailed, a.Label, CodeOfflineUnavailable)
	if got := mustArea(t, h.tx, a.ID); got.HasFeature(FeatureOfflineMap) || legacyConfirmed(t, h.tx) {
		t.Fatalf("refused changes were stored: %+v", got)
	}

	// A planned removal of an area with offline_map requests both runs.
	h.gate, h.offline, h.requests = nil, nil, nil
	m := h.area("ca-off-map", FeatureOfflineMap)
	if err := h.run(ChangeAreaParams{AreaID: m.ID, AreaCreatedAt: m.CreatedAt, Delete: true, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	if len(h.requests) != 1 || len(h.offline) != 1 {
		t.Fatalf("removal requests reconcile %v offline %v", h.requests, h.offline)
	}
	h.expectNote(NotifyPlannedChangeApplied, m.Label, "")
}
