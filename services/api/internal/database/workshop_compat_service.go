package database

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gearmetrics"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// task finds a task by the identity older endpoints list it by: the ID of
// the imported interval or of the entry that planned it.
func (d *workshopDraft) task(id string) (workshop.ServiceTask, bool) {
	services := d.s.projection.Services
	for _, t := range services.Tasks {
		if workshop.SourceTaskID(t.ID) == id {
			return t, true
		}
	}
	return workshop.ServiceTask{}, false
}

func (d *workshopDraft) service(target workshop.Target, at time.Time, supersedes string, change workshop.ServiceChange) error {
	return d.addData("service", target, at, supersedes, map[string]any{"service": change})
}

// removeService cancels an entry of the service log or a task. An imported
// record stays as removed: a mere cancellation would bring back its original.
func (d *workshopDraft) removeService(target workshop.Target, operationID string, source *workshop.LegacyReference) error {
	if source != nil {
		return d.service(target, d.at, operationID, workshop.ServiceChange{Legacy: source})
	}
	return d.addData("cancel", target, d.at, operationID, struct{}{})
}

// firstRecord is the earliest time the history knows of an item.
func (d *workshopDraft) firstRecord(t workshop.Target) time.Time {
	first := d.at
	earlier := func(at time.Time) {
		if !at.IsZero() && at.Before(first) {
			first = at
		}
	}
	for _, c := range d.s.projection.Statuses {
		if c.Target == t {
			earlier(c.At)
		}
	}
	for _, span := range d.s.projection.Timeline.Direct {
		if workshopPart(span.PartID) == t {
			earlier(span.Start)
		}
	}
	for _, op := range d.s.projection.Operations {
		if op.Target == t {
			earlier(op.At)
		}
	}
	return first
}

// serviceEventDerived records completed work on a part. The interval names
// the task it resets.
func (db *DB) serviceEventDerived(ctx context.Context, userID, componentID string, create *ServiceEventCreate) (*model.GearServiceEvent, error) {
	if create.Cost != nil {
		return nil, workshopConflict(WorkshopConflictCost)
	}
	result, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		at, err := d.statedTime(create.PerformedAt)
		if err != nil {
			return err
		}
		work := workshop.ServiceWork{Description: trimmedValue(create.Description), Notes: trimmedValue(create.Notes), DistanceM: create.DistanceAtM}
		if id := trimmedValue(create.IntervalID); id != "" {
			task, ok := d.task(id)
			if !ok {
				return ErrWorkshopTarget
			}
			if !task.UnknownStart {
				if at, err = d.following(at, create.PerformedAt, task.Start); err != nil {
					return err
				}
			}
			work.TaskIDs = []string{task.ID}
		}
		return d.service(workshopPart(componentID), at, "", workshop.ServiceChange{Event: &work})
	})
	if err != nil {
		return nil, err
	}
	return &model.GearServiceEvent{ID: result.OperationIDs[0], ComponentID: componentID, IntervalID: create.IntervalID,
		PerformedAt: create.PerformedAt, DistanceAtM: create.DistanceAtM, Description: create.Description, Notes: create.Notes,
		CreatedAt: time.Now().UTC().Format(time.RFC3339)}, nil
}

// deleteServiceEventDerived cancels an entry of the service log with the
// amounts booked for it. Its photos and receipts stay with the history.
func (db *DB) deleteServiceEventDerived(ctx context.Context, userID, id string) error {
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		i := slices.IndexFunc(d.s.projection.Services.Events, func(e workshop.ServiceEvent) bool { return e.ID == id })
		if i < 0 {
			return ErrServiceEventNotFound
		}
		event := d.s.projection.Services.Events[i]
		if event.AssemblyWork() {
			return workshopConflict(WorkshopConflictHistory)
		}
		if err := d.removeService(event.Target, event.OperationID, event.Source()); err != nil {
			return err
		}
		for _, p := range d.s.projection.Costs.ServicePostings(id) {
			decision := workshop.CostDecision{PostingID: p.ID, Action: workshop.ReverseCost}
			if err := d.addData("cost", p.Target, d.at, "", map[string]any{"cost": workshop.CostChange{Decision: &decision}}); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// createServiceIntervalDerived plans a task on the part. Like an older
// interval without a stated last service it counts the whole use so far.
func (db *DB) createServiceIntervalDerived(ctx context.Context, userID, componentID string, create *model.GearServiceIntervalCreate) (*model.GearServiceInterval, error) {
	part := workshopPart(componentID)
	result, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		task := workshop.TaskDefinition{Name: strings.TrimSpace(create.Name), Start: d.firstRecord(part), Zone: d.s.zone,
			OneOff:     create.IsRecurring != nil && !*create.IsRecurring,
			Conditions: []workshop.MaintenanceCondition{serviceLimit(create.MetricKey, create.IntervalValue)}}
		if last := trimmedValue(create.LastServiceAt); last != "" {
			at, err := d.statedTime(last)
			if err != nil {
				return err
			}
			task.Start, task.StartStated = at, true
		}
		return d.service(part, d.at, "", workshop.ServiceChange{Task: &task})
	})
	if err != nil {
		return nil, err
	}
	return db.serviceInterval(ctx, userID, componentID, result.OperationIDs[0])
}

func serviceLimit(metric string, value float64) workshop.MaintenanceCondition {
	return workshop.MaintenanceCondition{Metric: gearmetrics.LimitMetric(workshop.Metric(metric)), Limit: value}
}

func (db *DB) serviceInterval(ctx context.Context, userID, componentID, id string) (*model.GearServiceInterval, error) {
	intervals, err := db.ListServiceIntervals(ctx, userID, componentID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(intervals, func(i model.GearServiceInterval) bool { return i.ID == id })
	if i < 0 {
		return nil, nil
	}
	return &intervals[i], nil
}

// updateServiceIntervalDerived corrects a task. It returns nil for one the
// account does not have.
func (db *DB) updateServiceIntervalDerived(ctx context.Context, userID, id string, update *model.GearServiceIntervalUpdate) (*model.GearServiceInterval, error) {
	var target workshop.Target
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		task, ok := d.task(id)
		if !ok {
			return ErrServiceEventNotFound
		}
		target = task.Target
		planned := task.Definition()
		setTrimmed(&planned.Name, update.Name)
		if update.IsRecurring != nil {
			planned.OneOff = !*update.IsRecurring
		}
		if err := changeServiceLimit(&planned, update.MetricKey, update.IntervalValue); err != nil {
			return err
		}
		if err := d.restartTask(&planned, task, trimmedValue(update.LastServiceAt)); err != nil {
			return err
		}
		if reflect.DeepEqual(planned, task.Definition()) {
			return nil
		}
		return d.service(target, d.at, task.OperationID, workshop.ServiceChange{Task: &planned, Legacy: task.Source()})
	})
	if errors.Is(err, ErrServiceEventNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return db.serviceInterval(ctx, userID, target.ID, id)
}

// changeServiceLimit applies the one limit older requests know. A task with
// several takes a value only together with the metric it is for.
func changeServiceLimit(task *workshop.TaskDefinition, metric *string, value *float64) error {
	if metric == nil && value == nil {
		return nil
	}
	i := 0
	if metric != nil {
		wanted := serviceLimit(*metric, 0).Metric
		i = slices.IndexFunc(task.Conditions, func(c workshop.MaintenanceCondition) bool { return c.Metric == wanted })
	}
	switch {
	case i >= 0 && i < len(task.Conditions) && (metric != nil || len(task.Conditions) == 1):
		if value != nil {
			task.Conditions[i].Limit = *value
		}
		return nil
	case metric == nil || len(task.Conditions) > 1 || value == nil && len(task.Conditions) == 0:
		return workshopConflict(WorkshopConflictLimit)
	}
	limit := serviceLimit(*metric, 0)
	if value != nil {
		limit.Limit = *value
	} else {
		limit.Limit = task.Conditions[0].Limit
	}
	task.Conditions = []workshop.MaintenanceCondition{limit}
	return nil
}

// restartTask applies a stated last service. Until work is recorded it is
// the start of the task; afterwards the log says when that was.
func (d *workshopDraft) restartTask(planned *workshop.TaskDefinition, task workshop.ServiceTask, last string) error {
	if last == "" {
		return nil
	}
	at, err := d.statedTime(last)
	if err != nil {
		return err
	}
	var done time.Time
	for _, e := range d.s.projection.Services.Events {
		if slices.Contains(e.TaskIDs, task.ID) && e.At.After(done) {
			done = e.At
		}
	}
	switch {
	case done.IsZero():
		if !at.Equal(planned.Start) {
			planned.Start, planned.UnknownStart, planned.StartStated = at, false, true
		}
	case !at.Equal(done):
		return workshopConflict(WorkshopConflictHistory)
	}
	return nil
}

// deleteServiceIntervalDerived removes a task. Work done for it stays in the
// log and keeps its name.
func (db *DB) deleteServiceIntervalDerived(ctx context.Context, userID, id string) error {
	_, err := db.commitWorkshopDraft(ctx, userID, func(_ context.Context, _ pgx.Tx, d *workshopDraft) error {
		task, ok := d.task(id)
		if !ok {
			return ErrServiceEventNotFound
		}
		if err := d.removeService(task.Target, task.OperationID, task.Source()); err != nil {
			return err
		}
		for _, e := range d.s.projection.Services.Events {
			if !slices.Contains(e.TaskIDs, task.ID) {
				continue
			}
			if e.AssemblyWork() {
				return workshopConflict(WorkshopConflictHistory)
			}
			work := e.ServiceWork
			work.TaskIDs = slices.DeleteFunc(slices.Clone(work.TaskIDs), func(id string) bool { return id == task.ID })
			if work.Description == "" {
				work.Description = task.Name
			}
			if err := d.service(e.Target, e.At, e.OperationID, workshop.ServiceChange{Event: &work, Legacy: e.Source()}); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}
