package geodata

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// plannedDay is a day far ahead, at 00:00 in loc.
func plannedDay(t *testing.T, loc *time.Location, day int) time.Time {
	t.Helper()
	return time.Date(2031, 3, day, 0, 0, 0, 0, loc)
}

// storedPlanParams reads the params of planned change id as the task does.
func storedPlanParams(t *testing.T, h *changeHarness, id string) []byte {
	t.Helper()
	var raw []byte
	if err := h.tx.QueryRow(context.Background(), `SELECT params FROM task_schedules WHERE id = $1::uuid`, id).
		Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestPlannedChange_CreateRunsAsPlanned(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	if _, err := h.tx.Exec(ctx, `DELETE FROM task_schedules WHERE task_key = $1`, ChangeAreaKey); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC)
	a := h.area("plan-a", FeatureOSMData)
	configured := func(c string) bool { return !h.notOffered[c] }

	c, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{
		Day: plannedDay(t, loc, 5), AddFeatures: []string{"coverage", "elevation"},
	}, loc, now, configured)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Params.AddFeatures, []Feature{FeatureElevation, FeatureCoverage}) || c.Params.Confirmed {
		t.Errorf("params = %+v", c.Params)
	}
	// Same day in the zone, another instant: refused. The day before: fine.
	if _, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{
		Day: plannedDay(t, loc, 5).Add(23 * time.Hour), AutoUpdate: new(true),
	}, loc, now, configured); !errors.Is(err, ErrPlannedChangeExists) {
		t.Errorf("same day: %v", err)
	}
	early, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{Day: plannedDay(t, loc, 4), AutoUpdate: new(true)},
		loc, now, configured)
	if err != nil {
		t.Fatal(err)
	}
	// A day that has begun.
	if _, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{
		Day: time.Date(2031, 3, 1, 0, 0, 0, 0, loc), AutoUpdate: new(true),
	}, loc, now, configured); !errors.Is(err, ErrRunAtInPast) {
		t.Errorf("past day: %v", err)
	}

	got, err := ListPlannedChanges(ctx, h.tx, []Area{a})
	if err != nil {
		t.Fatal(err)
	}
	if ids := []string{got[a.ID][0].ID, got[a.ID][1].ID}; len(got[a.ID]) != 2 || ids[0] != early.ID || ids[1] != c.ID {
		t.Fatalf("listed = %+v", got)
	}

	// The stored schedule is what the task runs: the change applies as an
	// automatic edit.
	raw := storedPlanParams(t, h, c.ID)
	if err := h.changer.Run(ctx, tasks.RunContext{
		JobID: uuid.NewString(), UserID: tasks.SystemUserID, Params: raw, TriggeredBy: tasks.TriggerSchedule,
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	after := mustArea(t, h.tx, a.ID)
	if !slices.Equal(after.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage}) ||
		after.ManualRequestedAt != nil {
		t.Errorf("area after the run: features %v, marker %v", after.Features, after.ManualRequestedAt)
	}
	h.expectNote(NotifyPlannedChangeApplied, a.Label, "")
}

func TestPlannedChange_RemovalStoresConfirmation(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	a := h.area("plan-b", FeatureOSMData, FeatureElevation)
	now := time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC)
	day := plannedDay(t, time.UTC, 6)

	if _, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{Day: day, Delete: true}, time.UTC, now, nil); !errors.Is(err, ErrConfirmRequired) {
		t.Errorf("removal without confirmation: %v", err)
	}
	// A confirmation not needed is not stored.
	c, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{Day: day, RemoveFeatures: []string{"elevation"},
		Confirmed: true}, time.UTC, now, nil)
	if err != nil || c.Params.Confirmed {
		t.Fatalf("change %+v, %v", c.Params, err)
	}
	d, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{Day: day.AddDate(0, 0, 1), Delete: true,
		Confirmed: true}, time.UTC, now, nil)
	if err != nil || !d.Params.Delete || !d.Params.Confirmed {
		t.Fatalf("removal %+v, %v", d.Params, err)
	}
	if _, err := ParseChangeAreaParams(storedPlanParams(t, h, d.ID)); err != nil {
		t.Errorf("stored removal refused by the task: %v", err)
	}
	if _, err := CreatePlannedChange(ctx, h.tx, "plan-none", PlannedChangeInput{Day: day, Delete: true, Confirmed: true},
		time.UTC, now, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown area: %v", err)
	}
}

func TestPlannedChange_ListLeavesOutOtherSchedules(t *testing.T) {
	h := newChangeHarness(t)
	ctx := context.Background()
	if _, err := h.tx.Exec(ctx, `DELETE FROM task_schedules WHERE task_key = $1`, ChangeAreaKey); err != nil {
		t.Fatal(err)
	}
	a := h.area("plan-c", FeatureOSMData)
	now := time.Date(2031, 3, 1, 12, 0, 0, 0, time.UTC)
	keep, err := CreatePlannedChange(ctx, h.tx, a.ID, PlannedChangeInput{Day: plannedDay(t, time.UTC, 9),
		AutoUpdate: new(false)}, time.UTC, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	ins := func(enabled, retired bool, key, params string) string {
		t.Helper()
		var id string
		if err := h.tx.QueryRow(ctx, `
			INSERT INTO task_schedules (task_key, scope, params, kind, run_at, next_run_at, enabled, retired)
			VALUES ($1, 'system', $2::jsonb, 'once', $3, $3, $4, $5) RETURNING id::text`,
			key, params, plannedDay(t, time.UTC, 10), enabled, retired).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	created := a.CreatedAt.UTC().Format(time.RFC3339Nano)
	own := `{"area_id":"plan-c","area_created_at":"` + created + `","auto_update":true}`
	ins(false, false, ChangeAreaKey, own)                                                                          // ran already
	ins(true, true, ChangeAreaKey, own)                                                                            // retired
	ins(true, false, RebuildDerivedKey, own)                                                                       // another task
	ins(true, false, ChangeAreaKey, `{"area_id":"plan-c","area_created_at":"2001-01-01T00:00:00Z","delete":true}`) // former area
	ins(true, false, ChangeAreaKey, `{"area_id":"plan-c","area_created_at":"`+created+`","add_features":"x"}`)     // broken shape
	edited := ins(true, false, ChangeAreaKey, `{"area_id":"plan-c","area_created_at":"`+created+`","add_features":["teleport"]}`)

	got, err := ListPlannedChanges(ctx, h.tx, []Area{a})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range got[a.ID] {
		ids = append(ids, c.ID)
	}
	if !slices.Equal(ids, []string{keep.ID, edited}) {
		t.Errorf("listed %v, want %v", ids, []string{keep.ID, edited})
	}
	if err := DiscardPlannedChange(ctx, h.tx, edited); err != nil {
		t.Errorf("discard an edited plan: %v", err)
	}
	if out, err := ListPlannedChanges(ctx, h.tx, nil); err != nil || len(out) != 0 {
		t.Errorf("no areas: %v, %v", out, err)
	}
}

func TestCheckPlannedChange(t *testing.T) {
	a := Area{ID: "x", Features: []Feature{FeatureOSMData, FeatureCoverage}}
	offeredAll := func(string) bool { return true }
	noBRouter := func(c string) bool { return c != FeatureRoutingBRouter.Capability() }
	noCoverage := func(c string) bool { return c != FeatureCoverage.Capability() }
	code := func(err error) string {
		if fe, ok := errors.AsType[*FeatureError](err); ok {
			return fe.Code
		}
		if err != nil {
			return err.Error()
		}
		return ""
	}
	for _, tc := range []struct {
		name       string
		p          ChangeAreaParams
		configured func(string) bool
		want       string
	}{
		{"add offered", ChangeAreaParams{AddFeatures: []Feature{FeatureElevation}}, offeredAll, ""},
		{"add not offered", ChangeAreaParams{AddFeatures: []Feature{FeatureRoutingBRouter}}, noBRouter, CodeFeatureNotOffered},
		{"kept not offered", ChangeAreaParams{AddFeatures: []Feature{FeatureElevation}}, noCoverage, ""},
		{"nil configured", ChangeAreaParams{AddFeatures: []Feature{FeatureRoutingBRouter}}, nil, ""},
		{"requirement", ChangeAreaParams{RemoveFeatures: []Feature{FeatureOSMData}}, offeredAll, CodeRequirementMissing},
		{"requirement of added", ChangeAreaParams{AddFeatures: []Feature{FeatureRoutingBadRouter}}, offeredAll, CodeRequirementMissing},
		{"none left", ChangeAreaParams{RemoveFeatures: []Feature{FeatureOSMData, FeatureCoverage}}, offeredAll, CodeNoFeature},
		{"removal", ChangeAreaParams{Delete: true}, offeredAll, ""},
		{"auto update", ChangeAreaParams{AutoUpdate: new(true)}, noCoverage, ""},
	} {
		if got := code(CheckPlannedChange(a, tc.p, tc.configured)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	deleting := a
	deleting.RequestedOps = []Op{OpDelete}
	if err := CheckPlannedChange(deleting, ChangeAreaParams{AutoUpdate: new(true)}, nil); !errors.Is(err, ErrAreaDeleting) {
		t.Errorf("deleting: %v", err)
	}
}
