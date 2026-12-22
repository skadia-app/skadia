package database

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

// validEnrichmentCols is the allowlist of column names that may be passed to
// UpdateEnrichmentFields / UpdateEnrichmentFieldsSafe. Any column not in this
// set is skipped with a warning log so that a future caller passing user-
// controlled input cannot inject arbitrary SQL identifiers.
var validEnrichmentCols = map[string]bool{
	// Scalar metrics (from importer/enrich.go buildEnrichFields / buildReplaceFields).
	// The governed totals (distance_m, elevation_gain_m, elevation_loss_m,
	// moving_time_s, avg_speed_ms, max_speed_ms) and their source mirrors
	// (distance_source, elevation_source) are deliberately absent: they are
	// written only by the totals write path (ApplyActivityTotalsTx);
	// TestValidEnrichmentColsExcludeGovernedTotals keeps them out.
	"avg_heart_rate":    true,
	"max_heart_rate":    true,
	"avg_power_w":       true,
	"max_power_w":       true,
	"avg_cadence":       true,
	"avg_temperature_c": true,
	"max_elevation_m":   true,
	"min_elevation_m":   true,
	"tss":               true,
	"has_gps":           true, "fit_sport_id": true, "fit_sub_sport_id": true,
	// Stage-1 enrichment fields (from enrichment/stage1.go)
	"time_of_day":          true,
	"sunrise_at":           true,
	"sunset_at":            true,
	"trimp":                true,
	"variability_index":    true,
	"efficiency_factor":    true,
	"aerobic_decoupling":   true,
	"intensity":            true,
	"start_city":           true,
	"start_state":          true,
	"start_country":        true,
	"start_country_code":   true,
	"end_city":             true,
	"end_country":          true,
	"end_country_code":     true,
	"title_auto":           true,
	"tags":                 true,
	"sub_type":             true,
	"exclude_from_heatmap": true,
	"sport_type":           true,
	"parsed_sport_type":    true,
	"parsed_sub_type":      true,
	"is_indoor":            true,
	"is_electric":          true,
	"is_virtual":           true,
	"is_commute":           true,
	// Activity metadata (manual activity, recompute, importers)
	"title":           true,
	"title_is_manual": true,
	"description":     true,
	// Timezone from GPS start position (tzf library)
	"timezone": true,
}

// UpdateEnrichmentFields updates enrichment-related fields on an activity.
// Always overwrites existing values — use UpdateEnrichmentFieldsSafe for lock-free fill-in semantics.
func (db *DB) UpdateEnrichmentFields(ctx context.Context, activityID string, fields map[string]any) error {
	return updateEnrichmentFieldsExec(ctx, db.Pool, activityID, "", fields)
}

// UpdateImportedSport writes the sport fields an import adds to a stored
// activity, unless the user has chosen the sport in the meantime.
func (db *DB) UpdateImportedSport(ctx context.Context, activityID string, fields map[string]any) error {
	return updateEnrichmentFieldsExec(ctx, db.Pool, activityID, "sport_type_is_manual IS NOT TRUE", fields)
}

// enrichmentAssignments returns the SET clauses of the allowed columns, built
// from format with the column and its parameter number, and all parameters
// after activityID as $1.
func enrichmentAssignments(activityID string, fields map[string]any, format string) (sets []string, args []any) {
	args = []any{activityID}
	for col, val := range fields {
		if !validEnrichmentCols[col] {
			slog.Warn("enrichment: unknown column skipped", "col", col)
			continue
		}
		args = append(args, val)
		sets = append(sets, fmt.Sprintf(format, col, len(args)))
	}
	return sets, args
}

// updateEnrichmentFieldsExec runs the UpdateEnrichmentFields SQL against any
// pgx querier (pool, tx, or the systemModifierTagSyncQuerier interface). This
// is the tx-aware path used by the WithSystemModifierTagSyncSuspended helper
// when a caller needs to write enrichment fields atomically alongside system
// modifier tag updates. The activity must also meet condition, if given.
func updateEnrichmentFieldsExec(ctx context.Context, q systemModifierTagSyncQuerier, activityID, condition string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}

	sets, args := enrichmentAssignments(activityID, fields, "%[1]s = $%[2]d")
	if len(sets) == 0 {
		return nil
	}

	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", "))
	if condition != "" {
		query += " AND " + condition
	}
	if _, err := q.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update enrichment fields: %w", err)
	}
	return nil
}

// UpdateEnrichmentFieldsSafe updates enrichment-related fields on an activity using
// COALESCE semantics: each column is only written if the existing DB value is NULL.
// This is safe for concurrent imports — parallel importers cannot overwrite each
// other's data and will never replace a real value with a zero/null.
func (db *DB) UpdateEnrichmentFieldsSafe(ctx context.Context, activityID string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}

	// Keeps an existing non-NULL value, writes $N only when NULL.
	sets, args := enrichmentAssignments(activityID, fields, "%[1]s = COALESCE(%[1]s, $%[2]d)")
	if len(sets) == 0 {
		return nil
	}

	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", "))
	_, err := db.Pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update enrichment fields safe: %w", err)
	}
	return nil
}
