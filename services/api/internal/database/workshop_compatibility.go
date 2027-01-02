package database

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Use the same snapshot to choose the reader and to load its evidence.
// An account still using the original editor has none and retains the
// original response.
func takenOverEvidence(ctx context.Context, tx pgx.Tx, owner string) (*workshopSnapshot, error) {
	if active, err := workshopActive(ctx, tx, owner); err != nil || !active {
		return nil, err
	}
	return loadWorkshopEvidence(ctx, tx, owner)
}

func currentWorkshop(ctx context.Context, tx pgx.Tx, owner string) (*workshopSelection, error) {
	s, err := takenOverEvidence(ctx, tx, owner)
	if s == nil || err != nil {
		return nil, err
	}
	usage, err := s.usage(s.projection)
	if err != nil {
		return nil, err
	}
	x := s.selection(usage, &WorkshopView{Now: time.Now().UTC()})
	if err = x.today(); err != nil {
		return nil, err
	}
	return x, nil
}

// WorkshopChainRotation returns the only rotation of the gear, if it has one.
func (db *DB) WorkshopChainRotation(ctx context.Context, owner, gearID string) (*model.ChainRotationGroup, error) {
	return db.chainRotation(ctx, owner, gearID, "")
}

// chainRotation returns the rotation of the gear, or the one named by its ID
// among several.
func (db *DB) chainRotation(ctx context.Context, owner, gearID, groupID string) (group *model.ChainRotationGroup, err error) {
	err = withMaintenanceReader(ctx, db.Pool, owner, func(tx pgx.Tx) error {
		x, err := currentWorkshop(ctx, tx, owner)
		if err != nil {
			return err
		}
		if x == nil {
			group, err = readChainRotation(ctx, tx, gearID)
		} else {
			views := x.v.Rotations
			if groupID != "" {
				views = slices.DeleteFunc(slices.Clone(views), func(v workshop.RotationView) bool { return v.ID != groupID })
			}
			group, err = x.legacyRotation(gearID, views)
		}
		return err
	})
	return group, err
}

func (x *workshopSelection) legacyAlert(n workshop.Notice) model.MaintenanceAlert {
	a := model.MaintenanceAlert{IntervalID: workshop.SourceTaskID(n.ID), IntervalName: n.Name, IntervalKey: n.Key, GearID: n.GearID, GearName: x.byTarget[workshopGear(n.GearID)].Name, IsOverdue: n.State == workshop.Overdue || n.State == workshop.Due || n.State == workshop.WearLimit}
	if n.Target.Kind == workshop.PartTarget {
		a.ComponentID = n.Target.ID
		a.ComponentName = n.TargetName
	}
	switch {
	case n.Rotation != nil:
		a.IntervalType, a.CurrentValue, a.ThresholdValue = string(n.Rotation.Metric), n.Rotation.Minimum, n.Rotation.Limit
	case n.Measurement != nil:
		a.IntervalType, a.CurrentValue, a.ThresholdValue = n.Measurement.Key, n.Measurement.Latest.Value, *n.Measurement.Limit
		a.Unit = n.Measurement.Unit
	case n.Task != nil && n.Task.Primary >= 0:
		condition := n.Task.Conditions[n.Task.Primary]
		a.IntervalType, a.CurrentValue, a.ThresholdValue = string(condition.Metric), condition.Minimum, condition.Limit
		for _, c := range n.Task.Conditions {
			if c.Reported != nil && c.Reported.State == n.Task.Reported {
				a.IntervalType, a.CurrentValue, a.ThresholdValue, a.Unconfirmed = string(c.Metric), c.Reported.Value, c.Limit, true
				break
			}
		}
	default:
		a.IntervalType = "deadline"
		// The instant carries the zone of the task, so this is its local date.
		a.DueOn = n.DueAt.Format(time.DateOnly)
	}
	return a
}

func (x *workshopSelection) legacyAlerts(scope string) ([]model.MaintenanceAlert, error) {
	page, err := x.board.Page(workshop.NoticeQuery{Category: scope, Limit: 20})
	if err != nil {
		return nil, err
	}
	out := make([]model.MaintenanceAlert, 0, len(page.Rows))
	for _, n := range page.Rows {
		out = append(out, x.legacyAlert(n))
	}
	return out, nil
}

// maintenanceCondition names its exact calendar date as such.
type maintenanceCondition struct {
	workshop.ConditionStatus
	DueEstimated *bool `json:"dueEstimated,omitempty"`
}

// maintenanceConditions shows when a condition started in the zone of the
// workshop, like the work that started it.
func maintenanceConditions(conditions []workshop.ConditionStatus, zone *time.Location) []maintenanceCondition {
	out := make([]maintenanceCondition, len(conditions))
	for i, c := range conditions {
		if !c.Since.IsZero() {
			c.Since = c.Since.In(zone)
		}
		out[i].ConditionStatus = c
		if !c.DueAt.IsZero() {
			out[i].DueEstimated = new(false)
		}
	}
	return out
}

// maintenanceDue states the next date together with whether it is an
// estimate. An estimate is a range of days of the workshop, its first day
// being the next date, and leaves a fixed date of the task visible. A fixed
// date carries the zone of its task.
func maintenanceDue(fields map[string]any, n workshop.Notice, zone *time.Location) {
	var fixed time.Time
	if n.Task != nil {
		fixed = n.Task.DueAt
	}
	f := n.Forecast
	switch {
	case f != nil && f.Estimated:
		from, through := f.DueWindow.From.In(zone).Format(time.DateOnly), f.DueWindow.Through.In(zone).Format(time.DateOnly)
		fields["next_due_at"], fields["next_due_estimated"] = from, true
		fields["next_due_window"] = map[string]any{"from": from, "through": through}
		if !fixed.IsZero() {
			fields["fixed_due_at"] = fixed.Format(time.DateOnly)
		}
	case !fixed.IsZero():
		fields["next_due_at"], fields["next_due_estimated"] = fixed.Format(time.DateOnly), false
	}
	if f != nil && f.MissingDays > 0 {
		fields["estimate_missing_days"] = f.MissingDays
	}
	if f != nil && f.MissingUses > 0 {
		fields["estimate_missing_uses"] = f.MissingUses
	}
}

func legacyMaintenanceInterval(n workshop.Notice, a model.MaintenanceAlert, zone *time.Location, page *GearMaintenancePage) map[string]any {
	status := "ok"
	page.IntervalsTotal++
	switch {
	case a.IsOverdue:
		page.Overdue++
		status = "overdue"
	case n.State == workshop.DueSoon:
		page.DueSoon++
		status = "due_soon"
	case n.State == workshop.Unclear:
		page.Unknown++
		status = "unknown"
	default:
		page.OK++
	}
	fields := map[string]any{"kind": n.Kind, "interval_id": a.IntervalID, "interval_name": a.IntervalName, "metric_key": a.IntervalType, "current_value": a.CurrentValue, "threshold_value": a.ThresholdValue, "due_status": status}
	if a.Unconfirmed {
		// Earlier records state this value, but not when its interval began.
		fields["reported_status"] = map[workshop.DueState]string{workshop.DueSoon: "due_soon"}[n.Task.Reported]
		if n.Task.Reported != workshop.DueSoon {
			fields["reported_status"] = "overdue"
		}
	}
	if n.Measurement != nil {
		fields["unit"] = n.Measurement.Unit
		fields["direction"] = n.Measurement.Direction
	} else {
		if unit := workshop.Metric(a.IntervalType).Unit(); unit != "" {
			fields["unit"] = unit
		} else {
			fields["current_value"] = nil
			fields["threshold_value"] = nil
		}
		if n.Task != nil {
			fields["conditions"] = maintenanceConditions(n.Task.Conditions, zone)
			if n.Task.LastServiceID != "" {
				fields["last_service_at"] = n.Task.Since.In(zone).Format(time.DateOnly)
			}
		}
	}
	maintenanceDue(fields, n, zone)
	if a.ThresholdValue > 0 {
		ratio := a.CurrentValue / a.ThresholdValue
		if !math.IsInf(ratio, 0) {
			fields["due_ratio"] = ratio
		}
	}
	return fields
}

// Keep the original maintenance pagination contract. A direct equipment
// task has a gear ID and no component ID. Stored parts can have no gear.
func (x *workshopSelection) legacyMaintenance(ctx context.Context, tx pgx.Tx, f GearMaintenanceFilter, limit, offset, intervalOffset int) (GearMaintenancePage, error) {
	page := GearMaintenancePage{AsOf: x.v.Now, Components: []GearMaintenanceComponent{}}
	if limit < 1 || offset < 0 || intervalOffset < 0 {
		return page, invalidWorkshop(WorkshopInvalidQuery, nil)
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM gear WHERE user_id=$1 AND ($2::uuid IS NULL OR id=$2)
 AND ($3::text='' OR scope=$3) AND ($4::text='' OR name ILIKE $4 ESCAPE '\')
 AND ($5 OR status!='retired') AND `+workshop.ConfirmedSQL, x.owner, nilIfEmpty(f.GearID), f.GearScope, f.GearPattern, f.IncludeRetired)
	if err != nil {
		return page, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return page, err
	}
	page.GearMatches = len(ids)
	zone, err := workshop.LoadZone(x.projection.Zone)
	if err != nil {
		return page, err
	}
	roots := map[string]bool{"": f.GearPattern == "" && f.GearScope == "" && f.GearID == ""}
	for _, id := range ids {
		roots[id] = true
	}
	var targets []workshop.Target
	details := map[workshop.Target][]map[string]any{}
	for _, item := range x.items {
		t := item.Target
		state := x.projection.Lifecycle.At(t, x.v.Now)
		if !workshop.Confirmed(item.Review) || f.Status != "" && f.Status != state.State || f.Status == "" && !f.IncludeRetired && !state.Reminders {
			continue
		}
		if t.Kind == workshop.GearTarget {
			if !roots[t.ID] || f.ComponentID != "" || f.ComponentType != "" {
				continue
			}
			if _, ok := x.rank[t]; !ok {
				continue
			}
		} else if f.OwnTasks || !roots[cmp.Or(state.GearID, state.PresumedGearID)] || f.ComponentID != "" && t.ID != f.ComponentID || f.ComponentType != "" && item.TypeKey != f.ComponentType {
			continue
		}
		targets = append(targets, t)
		details[t] = []map[string]any{}
	}
	for _, n := range x.board.Ranked() {
		if _, ok := details[n.Target]; ok {
			details[n.Target] = append(details[n.Target], legacyMaintenanceInterval(n, x.legacyAlert(n), zone, &page))
		}
	}
	page.ComponentsTotal = len(targets)
	rank := func(t workshop.Target) int {
		if r, ok := x.rank[t]; ok {
			return r
		}
		return math.MaxInt
	}
	slices.SortFunc(targets, func(a, b workshop.Target) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.ID, b.ID)) })
	events := map[workshop.Target]int64{}
	last := map[workshop.Target]time.Time{}
	for _, e := range x.projection.Services.Events {
		events[e.Target]++
		last[e.Target] = e.At
	}
	for _, t := range targets[min(len(targets), offset):] {
		if len(page.Components) >= limit {
			break
		}
		loc := x.projection.Lifecycle.At(t, x.v.Now)
		gearID := cmp.Or(loc.GearID, loc.PresumedGearID)
		fields := map[string]any{"status": loc.State, "is_retired": !loc.Reminders, "target_kind": t.Kind}
		if t.Kind == workshop.GearTarget {
			gearID = t.ID
		} else {
			fields["component_id"], fields["component_name"], fields["component_type"] = t.ID, x.byTarget[t].Name, x.byTarget[t].TypeKey
		}
		fields["gear_id"], fields["gear_name"] = gearID, x.byTarget[workshopGear(gearID)].Name
		counters, err := x.usage.lifetime(x.projection, t)
		if err != nil {
			return page, err
		}
		totals := counterTotals(counters)
		fields["total_distance_km"] = totals.Distance / 1000
		fields["total_elevation_gain_m"] = totals.Gain
		fields["total_activities"] = totals.Uses
		if at := last[t]; !at.IsZero() {
			fields["last_service_event_at"] = at.In(zone)
		}
		cap := 2
		if f.ComponentID != "" || f.OwnTasks {
			cap = 20
		}
		intervals := details[t][min(intervalOffset, len(details[t])):]
		page.Components = append(page.Components, GearMaintenanceComponent{Fields: fields, TotalTimeS: new(totals.Elapsed), TotalMovingTimeS: totals.Moving, ServiceCount: events[t], IntervalCount: len(details[t]), Intervals: intervals[:min(cap, len(intervals))]})
	}
	return page, nil
}
