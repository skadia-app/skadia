package database

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Use one snapshot for both the original component and its dated successors.
func (db *DB) readComponentService(ctx context.Context, owner, part string, read func(pgx.Tx, *workshopSelection) error) error {
	return withMaintenanceReader(ctx, db.Pool, owner, func(tx pgx.Tx) error {
		var id string
		if err := tx.QueryRow(ctx, `SELECT id FROM gear_components WHERE user_id=$1 AND id=$2`, owner, part).Scan(&id); err != nil {
			return err
		}
		x, err := currentWorkshop(ctx, tx, owner)
		if err != nil {
			return err
		}
		return read(tx, x)
	})
}

func (db *DB) ListServiceIntervals(ctx context.Context, owner, part string) ([]model.GearServiceInterval, error) {
	out := []model.GearServiceInterval{}
	err := db.readComponentService(ctx, owner, part, func(tx pgx.Tx, x *workshopSelection) error {
		if x == nil {
			rows, err := readServiceIntervals(ctx, tx, owner, part)
			out = rows
			return err
		}
		care := x.care[workshopPart(part)]
		if care == nil {
			return nil
		}
		statuses := map[string]workshop.TaskStatus{}
		for _, s := range care.Tasks {
			statuses[s.ID] = s
		}
		for _, d := range care.Definitions {
			s := statuses[d.ID]
			i := model.GearServiceInterval{ID: workshop.SourceTaskID(d.ID), ComponentID: part, Name: d.Name, IsRecurring: !d.OneOff, IntervalType: "deadline", MetricKey: "deadline"}
			for _, c := range d.Conditions {
				i.Conditions = append(i.Conditions, model.ServiceCondition{MetricKey: string(c.Metric), IntervalValue: c.Limit})
			}
			if len(i.Conditions) > 0 {
				c := i.Conditions[0]
				if s.Primary >= 0 && s.Primary < len(s.Conditions) {
					p := s.Conditions[s.Primary]
					c = model.ServiceCondition{MetricKey: string(p.Metric), IntervalValue: p.Limit}
					i.CurrentValue = &p.Minimum
				}
				i.MetricKey, i.IntervalType, i.IntervalValue = c.MetricKey, c.MetricKey, c.IntervalValue
			}
			zone, err := workshop.LoadZone(d.Zone)
			if err != nil {
				return err
			}
			// An imported one-off can have a completion date without a log entry.
			if s.LastServiceID != "" || s.State == workshop.Completed {
				i.LastServiceAt = new(s.Since.In(zone).Format(time.RFC3339Nano))
			}
			if !s.DueAt.IsZero() {
				i.NextDueAt = new(s.DueAt.In(zone).Format(time.RFC3339Nano))
			}
			out = append(out, i)
		}
		slices.SortFunc(out, func(a, b model.GearServiceInterval) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
		})
		return nil
	})
	return out, err
}

func (db *DB) ListServiceEvents(ctx context.Context, owner, part string) ([]model.GearServiceEvent, error) {
	out := []model.GearServiceEvent{}
	err := db.readComponentService(ctx, owner, part, func(tx pgx.Tx, x *workshopSelection) (err error) {
		if x == nil {
			out, err = readServiceEvents(ctx, tx, part)
			return err
		}
		out, err = x.serviceEvents(ctx, tx, workshopPart(part))
		return err
	})
	return out, err
}

// ServiceHistoryEntry is completed work with the equipment or part it was
// done on. Work on the equipment itself names GearID and no component.
type ServiceHistoryEntry struct {
	model.GearServiceEvent
	GearID, ItemName, ItemType string
	// ReviewStatus is set only for suggested equipment, see
	// workshop.ProposalStatusSQL.
	ReviewStatus *string
}

// GetServiceHistory lists the work done on one part, or on the gear and the
// parts on it now, newest first. Items of other accounts have none. A taken
// over workshop states the time of its work in its own zone, so that work
// recorded with a date only keeps its day.
func GetServiceHistory(ctx context.Context, pool *pgxpool.Pool, owner, gearID, componentID string) ([]ServiceHistoryEntry, error) {
	out := []ServiceHistoryEntry{}
	err := withMaintenanceReader(ctx, pool, owner, func(tx pgx.Tx) error {
		x, err := currentWorkshop(ctx, tx, owner)
		if err != nil {
			return err
		}
		if x == nil {
			out, err = readServiceHistory(ctx, tx, owner, gearID, componentID)
			return err
		}
		out, err = x.workHistory(ctx, tx, gearID, componentID)
		return err
	})
	return out, err
}

func (x *workshopSelection) workHistory(ctx context.Context, tx pgx.Tx, gearID, componentID string) ([]ServiceHistoryEntry, error) {
	zone, err := workshop.LoadZone(x.projection.Zone)
	if err != nil {
		return nil, err
	}
	out := []ServiceHistoryEntry{}
	for _, item := range x.items {
		t := item.Target
		switch {
		case !workshop.Confirmed(item.Review):
			continue
		case componentID != "":
			if t != workshopPart(componentID) {
				continue
			}
		case t != workshopGear(gearID) && x.projection.Lifecycle.At(t, x.v.Now).GearID != gearID:
			continue
		}
		events, err := x.serviceEvents(ctx, tx, t)
		if err != nil {
			return nil, err
		}
		for _, e := range events {
			entry := ServiceHistoryEntry{GearServiceEvent: e, ItemName: item.Name, ItemType: item.TypeKey}
			if t.Kind == workshop.GearTarget {
				entry.GearID = t.ID
			}
			entry.PerformedAt = entry.at().In(zone).Format(time.RFC3339Nano)
			out = append(out, entry)
		}
	}
	slices.SortStableFunc(out, func(a, b ServiceHistoryEntry) int { return b.at().Compare(a.at()) })
	return out, nil
}

func (e ServiceHistoryEntry) at() time.Time {
	at, _ := time.Parse(time.RFC3339Nano, e.PerformedAt)
	return at
}

func readServiceHistory(ctx context.Context, tx pgx.Tx, owner, gearID, componentID string) ([]ServiceHistoryEntry, error) {
	rows, err := tx.Query(ctx, `SELECT `+serviceEventSelectCols+`,c.name,c.type,`+workshop.ProposalStatusSQL("c")+`
 FROM gear_service_events e JOIN gear_components c ON c.id=e.component_id
 WHERE c.user_id=$1 AND CASE WHEN $3<>'' THEN c.id::text=$3 ELSE c.gear_id::text=$2 END
 ORDER BY e.performed_at DESC`, owner, gearID, componentID)
	if err != nil {
		return nil, fmt.Errorf("read service history: %w", err)
	}
	return scanList(rows, func(e *ServiceHistoryEntry, row pgx.Row) error {
		return row.Scan(append(serviceEventFields(&e.GearServiceEvent), &e.ItemName, &e.ItemType, &e.ReviewStatus)...)
	}, "service event", "service history")
}

// serviceEvents lists the work recorded for one item, newest first.
func (x *workshopSelection) serviceEvents(ctx context.Context, tx pgx.Tx, target workshop.Target) ([]model.GearServiceEvent, error) {
	out := []model.GearServiceEvent{}
	report, err := x.projection.Costs.Costs(workshop.CostQuery{Target: target, Openings: x.projection.Openings[target]}, x.usage.index)
	if err != nil {
		return nil, err
	}
	charges := map[string][]model.ServiceCharge{}
	for _, p := range report.Postings {
		if p.ServiceID != "" && p.State == workshop.CostBooked {
			charges[p.ServiceID] = append(charges[p.ServiceID], model.ServiceCharge{Amount: p.Amount, Currency: p.Currency})
		}
	}
	sources := map[string]workshop.LegacyServiceEvent{}
	for _, e := range x.projection.Legacy.Evidence.Services.Events {
		sources[e.ID] = e
	}
	rows, err := tx.Query(ctx, `SELECT o.id,r.recorded_at FROM workshop_operations o JOIN workshop_requests r ON (r.user_id,r.id)=(o.user_id,o.request_id)
 WHERE o.user_id=$1 AND o.kind='service' AND o.target_kind=$2 AND o.target_id=$3`, x.owner, target.Kind, target.ID)
	if err != nil {
		return nil, err
	}
	recorded := map[string]time.Time{}
	var id string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error { recorded[id] = at; return nil }); err != nil {
		return nil, err
	}
	for _, e := range slices.Backward(x.projection.Services.Events) {
		if e.Target != target {
			continue
		}
		v := model.GearServiceEvent{ID: e.ID, PerformedAt: e.At.Format(time.RFC3339Nano), DistanceAtM: e.DistanceM, Charges: charges[e.ID]}
		if target.Kind == workshop.PartTarget {
			v.ComponentID = target.ID
		}
		if e.Description != "" {
			v.Description = &e.Description
		}
		if e.Notes != "" {
			v.Notes = &e.Notes
		}
		if len(v.Charges) == 1 {
			amount, err := strconv.ParseFloat(v.Charges[0].Amount, 64)
			if err != nil {
				return nil, err
			}
			v.Cost = &amount
		}
		for _, id := range e.TaskIDs {
			v.IntervalIDs = append(v.IntervalIDs, workshop.SourceTaskID(id))
		}
		if len(v.IntervalIDs) == 1 {
			v.IntervalID = &v.IntervalIDs[0]
		}
		created := recorded[e.OperationID]
		if source, ok := sources[e.ID]; ok {
			created = source.CreatedAt
			if e.OperationID == "" && len(source.MetricSnapshot) > 0 {
				if err := json.Unmarshal(source.MetricSnapshot, &v.MetricSnapshot); err != nil {
					return nil, err
				}
			}
		}
		if !created.IsZero() {
			v.CreatedAt = created.Format(time.RFC3339Nano)
		}
		out = append(out, v)
	}
	return out, nil
}
