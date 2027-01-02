package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

type GearMaintenanceFilter struct {
	GearID         string
	GearScope      string
	GearPattern    string // escaped ILIKE pattern, empty to match any name
	ComponentType  string
	ComponentID    string
	Status         string
	IncludeRetired bool
	// OwnTasks leaves only the tasks of the gear itself and pages them like
	// those of one component. Only a workshop has such tasks.
	OwnTasks bool
}

func (f GearMaintenanceFilter) args(userID string) pgx.StrictNamedArgs {
	return pgx.StrictNamedArgs{
		"user_id": userID, "gear_id": nilIfEmpty(f.GearID), "gear_scope": f.GearScope,
		"gear_pattern": f.GearPattern,
		"component_id": nilIfEmpty(f.ComponentID), "component_type": f.ComponentType,
		"status": f.Status, "include_retired": f.IncludeRetired,
	}
}

// Both readers classify each configured interval once, before applying any
// display limit. GREATEST alone would turn missing readings into zero.
// Rank using decimal representations so even extreme finite thresholds
// cannot overflow float division. Only the displayed ratio is rounded.
var maintenanceEvaluationSQL = `
WITH matched_gear AS (
	SELECT id, name, ` + workshop.ProposalStatusSQL("") + ` AS gear_review_status
	FROM gear
	WHERE user_id = @user_id
	  AND (@gear_id::uuid IS NULL OR id = @gear_id)
	  AND (@gear_scope::text = '' OR scope = @gear_scope)
	  AND (@gear_pattern::text = '' OR name ILIKE @gear_pattern ESCAPE '\')
	  AND (@include_retired OR status != 'retired')
), components AS (
	SELECT gc.id AS component_id, gc.gear_id, g.name AS gear_name, g.gear_review_status, gc.name AS component_name,
	       ` + workshop.ProposalStatusSQL("gc") + ` AS review_status,
	       gc.type AS component_type, gc.status, gc.is_retired, gc.installed_at, gc.removed_at,
	       gc.total_distance_m, gc.total_time_s, gc.total_moving_time_s, gc.total_activities,
	       gc.total_elevation_gain_m, gc.total_elevation_loss_m
	FROM matched_gear g JOIN gear_components gc ON gc.gear_id = g.id
	WHERE (@component_id::uuid IS NULL OR gc.id = @component_id)
	  AND (@component_type::text = '' OR gc.type = @component_type OR gc.type_key = @component_type)
	  AND CASE WHEN @status::text != '' THEN gc.status = @status
	           ELSE @include_retired OR gc.is_retired = false END
), readings AS (
	SELECT c.gear_id, c.gear_name, c.component_id, c.component_name,
	       i.id AS interval_id, i.name AS interval_name, i.last_service_at, i.next_due_at,
	       i.last_service_metric_value, COALESCE(i.metric_key, i.interval_type) AS metric_key,
	       CASE WHEN i.interval_value > 0 AND i.interval_value < 'Infinity'
	            THEN i.interval_value END AS threshold_value,
	       CASE COALESCE(i.metric_key, i.interval_type)
	         WHEN 'distance_m' THEN c.total_distance_m - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'moving_time_s' THEN c.total_moving_time_s - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'elapsed_time_s' THEN c.total_time_s - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'activity_count' THEN c.total_activities - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'elevation_gain_m' THEN c.total_elevation_gain_m - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'elevation_loss_m' THEN c.total_elevation_loss_m - COALESCE(i.last_service_metric_value, 0)
	         WHEN 'elapsed_days' THEN EXTRACT(EPOCH FROM (now() - COALESCE(i.last_service_at, c.installed_at))) / 86400.0
	       END AS delta
	FROM components c JOIN gear_service_intervals i ON i.component_id = c.component_id
), progress AS (
	SELECT readings.*,
	       CASE WHEN delta > '-Infinity' AND delta < 'Infinity' THEN GREATEST(delta, 0) END AS current_value
	FROM readings
), evaluated AS (
	SELECT progress.*, current_value::text::numeric / threshold_value::text::numeric AS ratio,
	       CASE WHEN threshold_value IS NULL OR current_value IS NULL THEN 'unknown'
	            WHEN current_value >= threshold_value THEN 'overdue'
	            WHEN current_value >= threshold_value * 0.9 THEN 'due_soon'
	            ELSE 'ok' END AS due_status
	FROM progress
)`

func withMaintenanceReader(ctx context.Context, pool *pgxpool.Pool, userID string, read func(pgx.Tx) error) error {
	return withUserTx(ctx, pool, userID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
}

func (db *DB) GetMaintenanceAlerts(ctx context.Context, userID, scope string) ([]model.MaintenanceAlert, error) {
	pool := db.ReadonlyPool
	if pool == nil {
		pool = db.Pool
	}
	var alerts []model.MaintenanceAlert
	err := withMaintenanceReader(ctx, pool, userID, func(tx pgx.Tx) error {
		current, err := currentWorkshop(ctx, tx, userID)
		if err != nil {
			return err
		}
		if current != nil {
			alerts, err = current.legacyAlerts(scope)
			return err
		}
		rows, err := tx.Query(ctx, maintenanceEvaluationSQL+`
			SELECT interval_id, gear_id, gear_name, component_id, component_name, interval_name,
			       metric_key, due_status = 'overdue' AS is_overdue, current_value, threshold_value
			FROM evaluated
			WHERE due_status IN ('overdue', 'due_soon')
			ORDER BY is_overdue DESC, ratio DESC, interval_id
			LIMIT 20`, GearMaintenanceFilter{GearScope: scope}.args(userID))
		if err != nil {
			return err
		}
		alerts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.MaintenanceAlert])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get maintenance alerts: %w", err)
	}
	if alerts == nil {
		alerts = []model.MaintenanceAlert{}
	}
	return alerts, nil
}

type GearMaintenancePage struct {
	AsOf                                         time.Time
	GearMatches, ComponentsTotal, IntervalsTotal int
	Overdue, DueSoon, OK, Unknown                int
	Components                                   []GearMaintenanceComponent
}

type GearMaintenanceComponent struct {
	Fields map[string]any
	// Decode bigint counters directly to preserve integers beyond 2^53.
	TotalTimeS       *int64
	TotalMovingTimeS int64
	ServiceCount     int64
	IntervalCount    int
	Intervals        []map[string]any
}

// Rank before paging. Events and interval details are grouped independently
// for the visible component IDs only. The aggregate always returns one row,
// including the totals when the requested page is empty.
var maintenancePageSQL = maintenanceEvaluationSQL + `, ranked AS (
	SELECT e.*, row_number() OVER (PARTITION BY component_id ORDER BY priority, ratio DESC NULLS LAST, interval_id) AS position,
	       count(*) OVER (PARTITION BY component_id) AS interval_count
	FROM (
		SELECT evaluated.*, CASE due_status WHEN 'overdue' THEN 1 WHEN 'due_soon' THEN 2
		                                   WHEN 'unknown' THEN 3 ELSE 4 END AS priority
		FROM evaluated
	) e
), page AS (
	SELECT c.*, r.priority, r.ratio, COALESCE(r.interval_count, 0) AS interval_count
	FROM components c LEFT JOIN ranked r ON r.component_id = c.component_id AND r.position = 1
	ORDER BY r.priority, r.ratio DESC NULLS LAST, c.component_id
	LIMIT @page_limit OFFSET @page_offset
), services AS (
	SELECT e.component_id, count(*) AS service_count, max(e.performed_at) AS last_service_event_at
	FROM page p JOIN gear_service_events e USING (component_id)
	GROUP BY e.component_id
), details AS (
	SELECT r.component_id, json_agg(json_build_object(
		'interval_id', interval_id, 'interval_name', interval_name, 'metric_key', metric_key,
		'unit', CASE WHEN metric_key IN ('distance_m','elevation_gain_m','elevation_loss_m') THEN 'm'
		             WHEN metric_key IN ('moving_time_s','elapsed_time_s') THEN 's'
		             WHEN metric_key = 'elapsed_days' THEN 'days' WHEN metric_key = 'activity_count' THEN 'count' END,
		'current_value', current_value, 'threshold_value', threshold_value, 'due_status', due_status,
		'due_ratio', CASE WHEN r.ratio <= 1.7976931348623157e308 THEN round(r.ratio, 3) END,
		'last_service_at', (last_service_at AT TIME ZONE 'UTC')::date,
		'last_service_metric_value', ` + finiteSQL("last_service_metric_value") + `,
		'next_due_at', (next_due_at AT TIME ZONE 'UTC')::date,
		'next_due_estimated', CASE WHEN next_due_at IS NOT NULL THEN false END
	) ORDER BY r.position) AS intervals
	FROM page p JOIN ranked r USING (component_id)
	WHERE r.position > @interval_offset::bigint AND r.position - @interval_offset <= @interval_limit
	GROUP BY r.component_id
), visible AS (
	SELECT json_agg(json_build_object(
		'Fields', json_build_object(
			'component_id', p.component_id, 'component_name', component_name, 'component_type', component_type,
			'gear_id', gear_id, 'gear_name', gear_name, 'status', status,
			'review_status', review_status, 'gear_review_status', gear_review_status, 'is_retired', is_retired,
			'total_distance_km', round(((` + finiteSQL("total_distance_m") + `)/1000)::numeric, 1),
			'total_elevation_gain_m', ` + finiteSQL("total_elevation_gain_m") + `,
			'total_activities', total_activities,
			'installed_at', (installed_at AT TIME ZONE 'UTC')::date, 'removed_at', (removed_at AT TIME ZONE 'UTC')::date,
			'last_service_event_at', last_service_event_at
		),
		'TotalTimeS', total_time_s, 'TotalMovingTimeS', total_moving_time_s, 'ServiceCount', COALESCE(service_count, 0),
		'IntervalCount', p.interval_count, 'Intervals', COALESCE(d.intervals, '[]'::json)
	) ORDER BY p.priority, p.ratio DESC NULLS LAST, p.component_id) AS items
	FROM page p LEFT JOIN services s USING (component_id) LEFT JOIN details d USING (component_id)
)
SELECT now(), (SELECT count(*) FROM matched_gear), (SELECT count(*) FROM components),
       count(*), count(*) FILTER (WHERE due_status = 'overdue'), count(*) FILTER (WHERE due_status = 'due_soon'),
       count(*) FILTER (WHERE due_status = 'ok'), count(*) FILTER (WHERE due_status = 'unknown'),
       COALESCE((SELECT items FROM visible), '[]'::json)
FROM ranked`

func GetGearMaintenance(ctx context.Context, pool *pgxpool.Pool, userID string, filter GearMaintenanceFilter, limit, offset, intervalOffset int) (GearMaintenancePage, error) {
	var p GearMaintenancePage
	args := filter.args(userID)
	args["page_limit"], args["page_offset"] = limit, offset
	args["interval_offset"], args["interval_limit"] = intervalOffset, 2
	if filter.ComponentID != "" {
		args["interval_limit"] = 20
	}
	err := withMaintenanceReader(ctx, pool, userID, func(tx pgx.Tx) error {
		current, err := currentWorkshop(ctx, tx, userID)
		if err != nil {
			return err
		}
		if current != nil {
			p, err = current.legacyMaintenance(ctx, tx, filter, limit, offset, intervalOffset)
			return err
		}
		if filter.OwnTasks {
			return nil
		}
		return tx.QueryRow(ctx, maintenancePageSQL, args).Scan(
			&p.AsOf, &p.GearMatches, &p.ComponentsTotal, &p.IntervalsTotal, &p.Overdue, &p.DueSoon, &p.OK, &p.Unknown, &p.Components)
	})
	return p, err
}
