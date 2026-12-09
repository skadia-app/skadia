package geodata

import (
	"context"
	"encoding/json"
	"errors"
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
	notOffered map[string]bool
	changer    *AreaChanger
}

func newChangeHarness(t *testing.T) *changeHarness {
	t.Helper()
	h := &changeHarness{t: t, tx: storeTestTx(t), notOffered: map[string]bool{}}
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

// run runs the task with params p and returns its result.
func (h *changeHarness) run(p ChangeAreaParams) error {
	h.t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := ParseChangeAreaParams(raw); err != nil {
		h.t.Fatalf("params %s refused: %v", raw, err)
	}
	return h.changer.Run(context.Background(), tasks.RunContext{
		JobID: uuid.NewString(), UserID: tasks.SystemUserID, Params: raw, TriggeredBy: tasks.TriggerSchedule,
	})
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
	if n.Params["auto_update"] != nil || n.Params["delete"] != false {
		t.Errorf("params = %v", n.Params)
	}

	// A change that is in place already changes nothing and requests no
	// run, but is reported as applied.
	settle(t, h.tx, a.ID)
	h.requests = nil
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureCoverage}}); err != nil {
		t.Fatal(err)
	}
	if again := mustArea(t, h.tx, a.ID); again.DesiredRev != got.DesiredRev || again.Pending() || len(h.requests) != 0 {
		t.Fatalf("no-op change: rev %d, pending %v, requests %v", again.DesiredRev, again.Pending(), h.requests)
	}
	h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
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
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["auto_update"] != false {
		t.Fatalf("auto_update = %v", n.Params["auto_update"])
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
	if n := h.expectNote(NotifyPlannedChangeApplied, a.Label, ""); n.Params["delete"] != true {
		t.Fatalf("delete = %v", n.Params["delete"])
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

	// Never existed (or deleted): the planned label is used.
	err := h.run(ChangeAreaParams{AreaID: "ca-none", AreaCreatedAt: time.Now(), Label: "Planned land", Delete: true, Confirmed: true})
	if se := skipOf(err); se == nil || !se.Final || se.Reason != SkipAreaGone {
		t.Fatalf("missing area = %v", err)
	}
	h.expectNote(NotifyPlannedChangeSkipped, "Planned land", SkipAreaGone)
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

	// A feature this server no longer offers.
	h.notOffered[capabilities.KeyDEMCorrection] = true
	err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AddFeatures: []Feature{FeatureElevation}})
	var fe *FeatureError
	if !tasks.IsPermanent(err) || !errors.As(err, &fe) || fe.Code != CodeFeatureNotOffered {
		t.Fatalf("not offered = %v", err)
	}
	// A broken requirement: coverage needs osm_data.
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, RemoveFeatures: []Feature{FeatureOSMData}, Confirmed: true})
	if !tasks.IsPermanent(err) || !errors.As(err, &fe) || fe.Code != CodeRequirementMissing {
		t.Fatalf("requirement = %v", err)
	}
	// Nothing left.
	err = h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt,
		RemoveFeatures: []Feature{FeatureOSMData, FeatureCoverage}, Confirmed: true})
	if !tasks.IsPermanent(err) || !errors.As(err, &fe) || fe.Code != CodeNoFeature {
		t.Fatalf("empty set = %v", err)
	}
	// Params the engine would refuse fail without retry as well.
	err = h.changer.Run(context.Background(), tasks.RunContext{Params: json.RawMessage(`{"area_id":"ca-refuse"}`)})
	if !tasks.IsPermanent(err) || !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("invalid params = %v", err)
	}
	if got := mustArea(t, h.tx, a.ID); got.DesiredRev != a.DesiredRev || !slices.Equal(got.Features, a.Features) {
		t.Fatalf("refused change was stored: %+v", got)
	}
	if n := h.notes(h.admin); len(n) != 0 || len(h.requests) != 0 {
		t.Fatalf("a failure notified (%v) or requested (%v); the engine reports failures", n, h.requests)
	}

	// The feature the area keeps is accepted although no longer offered.
	h.notOffered[capabilities.KeyCoverage] = true
	off := false
	if err := h.run(ChangeAreaParams{AreaID: a.ID, AreaCreatedAt: a.CreatedAt, AutoUpdate: &off}); err != nil {
		t.Fatalf("change keeping a feature no longer offered: %v", err)
	}
}
