package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

func (f takeoverFixture) intervals(t *testing.T, part string) map[string]model.GearServiceInterval {
	t.Helper()
	list, err := f.db.ListServiceIntervals(t.Context(), f.owner, part)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]model.GearServiceInterval{}
	for _, i := range list {
		out[i.ID] = i
	}
	return out
}

func (f takeoverFixture) events(t *testing.T, part string) []model.GearServiceEvent {
	t.Helper()
	events, err := f.db.ListServiceEvents(t.Context(), f.owner, part)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// Intervals of the older endpoints are tasks in the workshop, whether they
// were imported or planned there.
func TestWorkshopCompatServiceIntervals(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	part := insertComponentForUsageTest(t, db, f.gear, "Chain")
	imported, err := db.CreateServiceInterval(ctx, part, &model.GearServiceIntervalCreate{Name: "Clean", MetricKey: "distance_m", IntervalValue: 300000})
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2024-02-03", "2024-04-05"} {
		if _, err := db.CreateServiceEvent(ctx, part, &ServiceEventCreate{IntervalID: &imported.ID, PerformedAt: day, DistanceAtM: new(1200.)}); err != nil {
			t.Fatal(err)
		}
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	planned, err := db.CreateServiceInterval(ctx, part, &model.GearServiceIntervalCreate{Name: "Replace", MetricKey: "distance_m", IntervalValue: 2500000, IsRecurring: new(false)})
	if err != nil || planned == nil || planned.Name != "Replace" || planned.IntervalValue != 2500000 || planned.IsRecurring {
		t.Fatalf("planned: %+v %v", planned, err)
	}
	for _, id := range []string{imported.ID, planned.ID} {
		got, err := db.UpdateServiceInterval(ctx, f.owner, id, &model.GearServiceIntervalUpdate{Name: new("Check"), MetricKey: new("moving_time_s"), IntervalValue: new(36000.), IsRecurring: new(true)})
		if err != nil || got == nil || got.ID != id || got.Name != "Check" || got.MetricKey != "moving_time_s" || got.IntervalValue != 36000 || !got.IsRecurring {
			t.Fatalf("update: %+v %v", got, err)
		}
	}
	// A client sends back what it read.
	before, read := f.operations(t), f.intervals(t, part)[imported.ID]
	if _, err := db.UpdateServiceInterval(ctx, f.owner, imported.ID, &model.GearServiceIntervalUpdate{Name: &read.Name, MetricKey: &read.MetricKey,
		IntervalValue: &read.IntervalValue, LastServiceAt: read.LastServiceAt}); err != nil || f.operations(t) != before {
		t.Fatalf("an unchanged interval records nothing: %v", err)
	}
	_, err = db.UpdateServiceInterval(ctx, f.owner, imported.ID, &model.GearServiceIntervalUpdate{LastServiceAt: new("2024-01-01")})
	wantConflict(t, WorkshopConflictHistory, err)

	other := insertTestUser(t, db)
	if got, err := db.UpdateServiceInterval(ctx, other, imported.ID, &model.GearServiceIntervalUpdate{Name: new("Mine")}); got != nil || err != nil {
		t.Fatalf("interval of another account: %+v %v", got, err)
	}
	if err := db.DeleteServiceInterval(ctx, other, planned.ID); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("delete for another account: %v", err)
	}
	if _, err := db.CreateServiceEvent(ctx, part, &ServiceEventCreate{IntervalID: &planned.ID, PerformedAt: time.Now().UTC().Format(time.DateOnly), DistanceAtM: new(1500.)}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	for _, id := range []string{imported.ID, planned.ID} {
		if err := db.DeleteServiceInterval(ctx, f.owner, id); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if left := f.intervals(t, part); len(left) != 0 {
		t.Fatalf("intervals left: %+v", left)
	}
	events := f.events(t, part)
	if len(events) != 3 {
		t.Fatalf("the work done stays: %+v", events)
	}
	for _, e := range events {
		if e.IntervalID != nil || e.Description == nil || *e.Description != "Check" || e.DistanceAtM == nil {
			t.Fatalf("kept work: %+v", e)
		}
	}
}

// A task counting several things states no single limit to change.
func TestWorkshopCompatIntervalWithSeveralLimits(t *testing.T) {
	db := mapLayerTestDB(t)
	f := switchedCompatFixture(t, db)
	ctx := t.Context()
	part := f.part(t, f.gear, "Chain", "bike.chain")
	task := workshop.TaskDefinition{Name: "Clean", Start: time.Now().UTC(), Zone: "UTC",
		Conditions: []workshop.MaintenanceCondition{{Metric: "distance_m", Limit: 100}, {Metric: "moving_time_s", Limit: 200}}}
	result, err := db.commitWorkshopDraft(ctx, f.owner, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		return d.service(workshopPart(part), d.at, "", workshop.ServiceChange{Task: &task})
	})
	if err != nil {
		t.Fatal(err)
	}
	id := result.OperationIDs[0]
	_, err = db.UpdateServiceInterval(ctx, f.owner, id, &model.GearServiceIntervalUpdate{IntervalValue: new(300.)})
	wantConflict(t, WorkshopConflictLimit, err)
	got, err := db.UpdateServiceInterval(ctx, f.owner, id, &model.GearServiceIntervalUpdate{MetricKey: new("moving_time_s"), IntervalValue: new(300.)})
	if err != nil || len(got.Conditions) != 2 || got.Conditions[0].IntervalValue != 100 || got.Conditions[1].IntervalValue != 300 {
		t.Fatalf("named limit: %+v %v", got, err)
	}
}

// A deletion with a charge needs an explicit decision in the workshop.
func TestWorkshopCompatDeleteServiceEvent(t *testing.T) {
	db := mapLayerTestDB(t)
	f := newTakeoverFixture(t, db)
	ctx := t.Context()
	part := insertComponentForUsageTest(t, db, f.gear, "Chain")
	imported, err := db.CreateServiceEvent(ctx, part, &ServiceEventCreate{PerformedAt: "2024-02-03", Description: new("Waxed"), Cost: new(12.5), DistanceAtM: new(1200.)})
	if err != nil {
		t.Fatal(err)
	}
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	recorded, err := db.CreateServiceEvent(ctx, part, &ServiceEventCreate{PerformedAt: time.Now().UTC().Format(time.RFC3339), Description: new("Oiled"), DistanceAtM: new(1500.)})
	if err != nil || recorded.DistanceAtM == nil || *recorded.DistanceAtM != 1500 {
		t.Fatalf("recorded: %+v %v", recorded, err)
	}
	events := f.events(t, part)
	if len(events) != 2 || events[0].DistanceAtM == nil || *events[0].DistanceAtM != 1500 || events[1].DistanceAtM == nil || *events[1].DistanceAtM != 1200 {
		t.Fatalf("stated distances: %+v", events)
	}
	if events[1].Cost == nil || *events[1].Cost != 12.5 {
		t.Fatalf("imported cost: %+v", events[1])
	}
	if _, err := db.DeleteServiceEvent(ctx, insertTestUser(t, db), imported.ID); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("work of another account: %v", err)
	}
	before := f.operations(t)
	_, err = db.DeleteServiceEvent(ctx, f.owner, imported.ID)
	wantConflict(t, WorkshopConflictHistory, err)
	if f.operations(t) != before {
		t.Fatal("declined deletion changed the journal")
	}
	if files, err := db.DeleteServiceEvent(ctx, f.owner, recorded.ID); err != nil || len(files) > 0 {
		t.Fatalf("delete: %v %v", files, err)
	}
	if _, err := db.DeleteServiceEvent(ctx, f.owner, recorded.ID); !errors.Is(err, ErrServiceEventNotFound) {
		t.Fatalf("delete again: %v", err)
	}
	if left := f.events(t, part); len(left) != 1 || left[0].ID != imported.ID {
		t.Fatalf("work left: %+v", left)
	}
	if left := f.snapshot(t).projection.Costs.ServicePostings(imported.ID); len(left) != 1 {
		t.Fatalf("amounts left: %+v", left)
	}
}

func completedOneOffTasks(t *testing.T) (f takeoverFixture, part, imported, native string) {
	t.Helper()
	db := mapLayerTestDB(t)
	f = newTakeoverFixture(t, db)
	part = insertComponentForUsageTest(t, db, f.gear, "Chain")
	create := func(name, start string) string {
		t.Helper()
		task, err := db.CreateServiceInterval(t.Context(), part, &model.GearServiceIntervalCreate{
			Name: name, MetricKey: "distance_m", IntervalValue: 10000, IsRecurring: new(false), LastServiceAt: &start,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	const done = "2024-01-02T07:00:00Z"
	imported = create("Initial", done)
	if r := f.run(t, WorkshopTakeoverOptions{}); r.Outcome != WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v", r)
	}
	native = create("Check", "2024-01-02T01:00:00Z")
	if _, err := db.CreateServiceEvent(t.Context(), part, &ServiceEventCreate{IntervalID: &native, PerformedAt: done}); err != nil {
		t.Fatal(err)
	}
	return f, part, imported, native
}

func TestWorkshopCompatOneOffLastServiceRoundTrip(t *testing.T) {
	f, part, imported, native := completedOneOffTasks(t)
	for _, id := range []string{imported, native} {
		read := f.intervals(t, part)[id]
		if read.LastServiceAt == nil {
			t.Errorf("%s: last service missing", read.Name)
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, *read.LastServiceAt)
		if err != nil || !at.Equal(time.Date(2024, 1, 2, 7, 0, 0, 0, time.UTC)) {
			t.Errorf("%s: last service %q, want completion at 07:00 UTC", read.Name, *read.LastServiceAt)
		}
		before := f.operations(t)
		_, err = f.db.UpdateServiceInterval(t.Context(), f.owner, id, &model.GearServiceIntervalUpdate{LastServiceAt: read.LastServiceAt})
		if err != nil || f.operations(t) != before {
			t.Errorf("%s: unchanged last service must be a no-op: %v", read.Name, err)
		}
	}
}

func TestWorkshopRefusesRepeatOneOffCompletion(t *testing.T) {
	f, part, imported, native := completedOneOffTasks(t)
	ctx := t.Context()
	request := func(t *testing.T, id string, at time.Time, edit bool) WorkshopRequest {
		t.Helper()
		draft := workshopDraft{s: f.snapshot(t)}
		task, ok := draft.task(id)
		if !ok {
			t.Fatal("missing task")
		}
		change := workshop.ServiceChange{Event: &workshop.ServiceWork{TaskIDs: []string{task.ID}}}
		var prev string
		if edit {
			def := task.Definition()
			def.UnknownStart, def.StartStated = true, false
			change = workshop.ServiceChange{Task: &def, Legacy: task.Source()}
			prev = task.OperationID
		}
		if err := draft.service(task.Target, at, prev, change); err != nil {
			t.Fatal(err)
		}
		return WorkshopRequest{RequestID: uuid.NewString(), Revision: draft.s.revision, Changes: draft.changes}
	}
	check := func(t *testing.T, id string, hour int) {
		t.Helper()
		before := f.operations(t)
		at := time.Date(2024, 1, 2, hour, 0, 0, 0, time.UTC)
		r := request(t, id, at, false)
		refused := func(action string, err error) {
			t.Helper()
			if reason, _ := WorkshopViolation(err); !errors.Is(err, ErrWorkshopInvalid) || reason != WorkshopInvalidHistory {
				t.Errorf("%s: expected a history conflict, got %v", action, err)
			}
		}
		_, err := f.db.PreviewWorkshop(ctx, f.owner, r)
		refused("preview", err)
		// Commit rechecks the change before comparing its digest.
		r.Digest = "unused"
		_, err = f.db.CommitWorkshop(ctx, f.owner, r)
		refused("commit", err)
		_, err = f.db.CreateServiceEvent(ctx, part, &ServiceEventCreate{IntervalID: &id, PerformedAt: at.Format(time.RFC3339)})
		if hour < 7 {
			// The compatibility endpoint checks the known start before planning.
			wantConflict(t, WorkshopConflictHistory, err)
		} else {
			refused("compatibility write", err)
		}
		if f.operations(t) != before {
			t.Fatal("duplicate completion was recorded")
		}
	}
	t.Run("native", func(t *testing.T) { check(t, native, 8) })
	t.Run("imported", func(t *testing.T) { check(t, imported, 8) })
	if _, err := f.db.UpdateServiceInterval(ctx, f.owner, imported, &model.GearServiceIntervalUpdate{Name: new("Inspect")}); err != nil {
		t.Fatal(err)
	}
	t.Run("renamed", func(t *testing.T) { check(t, imported, 8) })

	// A correction with an open start must not let backdated work replace
	// the imported completion as the first evidence for the task.
	commitWorkshopTest(t, f.db, f.owner, request(t, imported, time.Now().UTC(), true))
	t.Run("backdated", func(t *testing.T) { check(t, imported, 6) })
}
