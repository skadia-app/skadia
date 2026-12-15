package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// legacyValueSourcesMaxMigration is the last export schema whose activities
// can carry the correction flags from before value decisions:
// distance_source = 'computed', elevation_source = 'dem' without decision
// rows, and elevation_source = 'gps' from the old elevation reset.
// Migration 000418 converts them in place in a database; an older archive
// brings them along unconverted.
const legacyValueSourcesMaxMigration = 417

// normalizeLegacyElevationSource maps an elevation_source outside the mirror
// domain (chk_elevation_source: device, recording, dem) to device, as
// migration 000418 does. 'gps' was written by the old elevation reset,
// which restores the device altitude. Left as is, the row would fail the
// constraint and the activity would not be imported.
func normalizeLegacyElevationSource(row map[string]any) map[string]any {
	src, ok := row["elevation_source"].(string)
	if !ok {
		return row
	}
	switch src {
	case "device", "recording", "dem":
		return row
	}
	row["elevation_source"] = "device"
	return row
}

// convertLegacyValueSources turns the legacy correction flags of the
// imported activities of an archive at schema <= 417 into value decisions,
// with the conversion of migration 000418 limited to the importing user:
// distance_source 'computed' becomes a user distance decision gps,
// elevation_source 'dem' a user elevation decision dem, both acknowledged,
// with reason 'migrated' and unknown file values (the next metrics
// reprocess fills them). The elevation decisions then get the fallback of
// every imported dem decision (markImportedDEMDecisionsFallbackTx): the
// imported streams come from the original files and hold the recorded
// altitude. Newer archives carry the decision rows themselves.
//
// The account was empty before the import (ValidateAccount), so every
// activity of the user is an imported one.
func convertLegacyValueSources(ctx context.Context, pool *pgxpool.Pool, userID string, exportMigration int) error {
	if exportMigration > legacyValueSourcesMaxMigration {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("convert legacy value sources: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := setImportUserRLS(ctx, tx, userID); err != nil {
		return fmt.Errorf("convert legacy value sources: set RLS context: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions (
		    activity_id, user_id, metric, source, origin,
		    file_value, file_avg_speed_ms, file_max_speed_ms,
		    applied_value, reason_code, reason_params, algorithm_version,
		    review_state, acknowledged_at
		)
		SELECT a.id, a.user_id, 'distance', 'gps', 'user',
		       NULL, NULL, NULL,
		       a.distance_m, 'migrated', '{"migrated": 1}'::jsonb, 1,
		       'acknowledged', now()
		FROM activities a
		WHERE a.user_id = $1 AND a.distance_source = 'computed'
		ON CONFLICT (activity_id, metric) DO NOTHING`, userID); err != nil {
		return fmt.Errorf("convert legacy distance sources: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_value_decisions (
		    activity_id, user_id, metric, source, origin,
		    file_value, file_loss_value,
		    applied_value, applied_loss_value, reason_code, reason_params, algorithm_version,
		    review_state, acknowledged_at
		)
		SELECT a.id, a.user_id, 'elevation', 'dem', 'user',
		       NULL, NULL,
		       a.elevation_gain_m, a.elevation_loss_m, 'migrated', '{"migrated": 1}'::jsonb, 1,
		       'acknowledged', now()
		FROM activities a
		WHERE a.user_id = $1 AND a.elevation_source = 'dem'
		ON CONFLICT (activity_id, metric) DO NOTHING`, userID); err != nil {
		return fmt.Errorf("convert legacy elevation sources: %w", err)
	}
	if err := markImportedDEMDecisionsFallbackTx(ctx, tx, userID); err != nil {
		return fmt.Errorf("convert legacy value sources: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("convert legacy value sources: commit: %w", err)
	}
	return nil
}
