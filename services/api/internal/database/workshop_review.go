package database

import (
	"context"
	"maps"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// after includes proposed mounts and newly declared identities, before
// applying the conversion. The caller runs this in both planning snapshots.
func planWorkshopConversion(ctx context.Context, q Querier, s *workshopSnapshot, c gear.AccountCatalog, source workshop.Target, input workshop.ConversionInput, after workshop.Projection, events []workshop.ConversionEvent, prior, proposed workshopUsage) (workshop.Conversion, []WorkshopIssue, error) {
	item := s.byTarget[source]
	v := workshop.Conversion{ConversionInput: input, SourceGearID: source.ID, SourceTypeKey: item.TypeKey}
	if _, err := s.resolve(source.Kind, source.ID); err != nil || source.Kind != workshop.GearTarget {
		return v, nil, ErrWorkshopTarget
	}
	known := s.projection.WithRecordedTypes(c)
	classification := workshop.ClassifyGearType(known, item.TypeKey)
	if classification == "" || classification != "componentOnly" && input.Action != "keep" {
		return v, nil, invalidWorkshop(WorkshopInvalidData, nil)
	}
	r := c.WorkshopCatalog()
	if input.Action == "keep" {
		v.Scope = r.GearTypes[input.TypeKey].Scope
		if v.Scope == "" || workshop.ClassifyGearType(c, input.TypeKey) != "" {
			return v, nil, invalidWorkshop(WorkshopInvalidData, nil)
		}
	}
	if err := v.Validate(source); err != nil {
		return v, nil, invalidWorkshop(WorkshopInvalidData, err)
	}
	if input.Action == "keep" {
		return v, nil, nil
	}
	dst := v.Destination()
	if _, err := s.resolve(dst.Kind, dst.ID); err != nil {
		return v, nil, ErrWorkshopTarget
	}
	targetType := s.byTarget[dst].TypeKey
	if !known.WorkshopCatalog().Accepts(gear.WorkshopSlot{ComponentType: item.TypeKey}, targetType) {
		return v, nil, invalidWorkshop(WorkshopInvalidData, nil)
	}
	var existing bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT FROM gear_components WHERE user_id=$1 AND id=$2)`, s.owner, dst.ID).Scan(&existing); err != nil {
		return v, nil, err
	}
	if existing != (input.Action == "link") {
		return v, nil, invalidWorkshop(WorkshopInvalidData, nil)
	}
	if err := loadWorkshopConversionEvidence(ctx, q, s.owner, &v); err != nil {
		return v, nil, err
	}
	issues, err := workshopConversionDependencies(ctx, q, s.owner, source.ID)
	if err != nil {
		return v, nil, err
	}
	issues = append(issues, s.conversionBinding(after, source)...)
	conflicts := v.CheckActivities(prior.uses, proposed.uses)
	conflicts = append(conflicts, v.CheckMounts(s.projection.Timeline, after.Timeline)...)
	_, duplicates := v.MergeEvents(events)
	conflicts = append(conflicts, duplicates...)
	for i, conflict := range conflicts {
		issues = append(issues, conversionBlocker(source.ID, conflict.Code, strconv.Itoa(i), map[string]any{"conflict": conflict}))
	}
	after.Openings = maps.Clone(after.Openings)
	if err := v.ApplyOpenings(&after); err != nil {
		issues = append(issues, conversionBlocker(source.ID, "conversionOpening", dst.ID, map[string]any{"source": after.Openings[source], "target": after.Openings[dst]}))
	} else {
		counters, err := proposed.lifetime(after, dst)
		if err != nil {
			return v, nil, err
		}
		for _, metric := range workshop.UsageMetrics() {
			counter := counters[metric]
			if counter.Conflict {
				issues = append(issues, conversionBlocker(source.ID, "conversionCounterConflict", string(metric), map[string]any{"metric": metric, "counter": counter}))
			}
		}
	}
	return v, issues, nil
}

func loadWorkshopConversionEvidence(ctx context.Context, q Querier, owner string, v *workshop.Conversion) error {
	rows, err := q.Query(ctx, `SELECT a.id,a.activity_id,a.role_key,a.slot_key,a.quantity,a.source,a.attributes,
 a.start_offset_s,a.end_offset_s,a.distance_m_override,a.moving_time_s_override,
 a.created_at,a.updated_at
 FROM activity_gear_assignments a JOIN activities act ON act.id=a.activity_id AND act.user_id=a.user_id
 WHERE a.user_id=$1 AND a.gear_id=$2 ORDER BY a.id`, owner, v.SourceGearID)
	if err != nil {
		return err
	}
	v.Assignments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[workshop.ConversionAssignment])
	if err != nil {
		return err
	}
	for i := range v.Assignments {
		a := &v.Assignments[i]
		if len(a.Attributes) == 0 {
			a.Attributes = nil
		}
		a.CreatedAt, a.UpdatedAt = a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	}
	docs, err := q.Query(ctx, `SELECT d.id FROM gear_documents d
 WHERE d.user_id=$1 AND (d.gear_id=$2 OR d.id=(SELECT source_document_id FROM gear WHERE id=$2 AND user_id=$1))
 ORDER BY d.id`, owner, v.SourceGearID)
	if err != nil {
		return err
	}
	v.DocumentIDs, err = pgx.CollectRows(docs, pgx.RowTo[string])
	return err
}
