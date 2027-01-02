package agent

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type SQLColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Unit string `json:"unit,omitempty"`
	Hint string `json:"hint,omitempty"`
}

// Laps and splits keep what the device recorded. Only the totals in activities
// follow a value decision.
const (
	recordedPart  = "As recorded by the device. The sum can differ from the effective total in activities; use that one for totals."
	recordedLifts = " Can include lifts."
)

// Notes annotate visible columns only. They never grant access.
var sqlColumnNotes = map[string]struct{ unit, hint string }{
	"activities.elapsed_time_s":             {"s", "Includes pauses."},
	"activities.moving_time_s":              {"s", "Time in motion."},
	"activities.distance_m":                 {"m", "Effective activity total including lifts."},
	"activities.elevation_gain_m":           {"m", "Effective activity total including lifts."},
	"activities.elevation_loss_m":           {"m", "Effective activity total including lifts."},
	"activities.avg_speed_ms":               {"m/s", "Multiply by 3.6 for km/h."},
	"activities.avg_heart_rate":             {"bpm", ""},
	"activities.avg_power_w":                {"W", ""},
	"activities.exclude_from_totals":        {"", "Exclude this activity and its children from totals when true."},
	"activity_stops.duration_s":             {"s", ""},
	"activity_intervals.duration_s":         {"s", ""},
	"activity_photos.duration_s":            {"s", "Video duration, otherwise null."},
	"activity_detected_laps.elapsed_time_s": {"s", ""},
	"activity_detected_laps.avg_heart_rate": {"bpm", ""},
	"activity_laps.total_elapsed_time_s":    {"s", recordedPart},
	"activity_laps.total_distance_m":        {"m", recordedPart + recordedLifts},
	"activity_laps.total_ascent_m":          {"m", recordedPart + recordedLifts},
	"activity_laps.total_descent_m":         {"m", recordedPart + recordedLifts},
	"activity_splits.total_elapsed_time_s":  {"s", recordedPart},
	"activity_splits.total_distance_m":      {"m", recordedPart + recordedLifts},
	"activity_splits.total_ascent_m":        {"m", recordedPart + recordedLifts},
	"activity_splits.total_descent_m":       {"m", recordedPart + recordedLifts},
	"segment_efforts.elapsed_time_s":        {"s", "Use query_segments for times, counts and records."},
	"segment_efforts.distance_m":            {"m", ""},
	"segment_efforts.elevation_gain_m":      {"m", ""},
	"segment_efforts.avg_speed_ms":          {"m/s", ""},
	"segment_efforts.avg_heart_rate":        {"bpm", ""},
	"segment_efforts.avg_power_w":           {"W", ""},
	"planned_routes.estimated_time_min":     {"min", ""},
	"planned_routes.total_distance_m":       {"m", ""},
	"automation_rules.name":                 {"", "Use list_automation_rules for what a rule does."},
	"tags.activity_count":                   {"", "Not maintained. Use resolve_entity."},
}

// DescribeSQL runs a fixed metadata query as the free-query role. User SQL
// still cannot name system catalogs. Read current grants and types on every call.
func (a *SQLAgent) DescribeSQL(ctx context.Context, userID string, rights AccessRights) (map[string][]SQLColumn, error) {
	if err := a.checkReader(ctx, userID); err != nil {
		return nil, err
	}
	var tables []string
	for table, allowed := range TableWhitelist {
		if _, closed := closedSQLArea(table, rights); allowed && !closed {
			tables = append(tables, table)
		}
	}
	tables, err := a.currentSQLTables(ctx, userID, tables)
	if err != nil {
		return nil, err
	}
	out := map[string][]SQLColumn{}
	err = a.withSQLReader(ctx, userID, rights.ReadableAreas(), func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT c.relname, a.attname, pg_catalog.format_type(a.atttypid, a.atttypmod)
			FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
			WHERE n.nspname = 'public' AND c.relname = ANY($1::text[])
				AND a.attnum > 0 AND NOT a.attisdropped
				AND pg_catalog.has_column_privilege(c.oid, a.attnum, 'SELECT')
			ORDER BY c.relname, a.attnum`, tables)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var table string
			var column SQLColumn
			if err := rows.Scan(&table, &column.Name, &column.Type); err != nil {
				return err
			}
			if !SQLColumnShown(table, column.Name) {
				continue
			}
			note := sqlColumnNotes[table+"."+column.Name]
			column.Unit, column.Hint = note.unit, note.hint
			out[table] = append(out[table], column)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
