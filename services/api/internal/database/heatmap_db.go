package database

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Group membership, fusion and exclusions affect readers, never storage.
const heatmapStoredSQL = `a.has_gps AND NOT a.is_virtual`

// heatmapTrackLinesSQL yields the lines l.geom stored for the
// track of an activity (skadia_heatmap_track_lines). Only the owner sees them, so
// they follow the full track, also inside privacy zones. What is shown to others
// must not come from here (TestHeatmapLinesReaders).
const heatmapTrackLinesSQL = `FROM activity_tracks t
		CROSS JOIN LATERAL skadia_heatmap_track_lines(t.track_full) AS l(geom)
		WHERE t.track_full IS NOT NULL AND l.geom IS NOT NULL`

// StaleHeatmapActivities finds missing lines of real GPS recordings or
// obsolete rows of recordings that can no longer supply a track.
func (db *DB) StaleHeatmapActivities(ctx context.Context, userID string, ids []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text
		FROM activities a
		CROSS JOIN LATERAL (
			SELECT EXISTS (SELECT FROM heatmap_lines h WHERE h.activity_id = a.id) AS lines
		) stored
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		  AND CASE WHEN `+heatmapStoredSQL+`
		           THEN NOT stored.lines
		                AND EXISTS (SELECT `+heatmapTrackLinesSQL+` AND t.activity_id = a.id)
		           ELSE stored.lines END
		ORDER BY a.id`, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("find stale heatmap rows: %w", err)
	}
	stale, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find stale heatmap rows: %w", err)
	}
	return stale, nil
}

// BackfillHeatmapAll rebuilds the heatmap rows of all activities of the user
// for which they are missing or out of date and returns their number. It works
// in small portions, so what is done stays if it is interrupted.
func (db *DB) BackfillHeatmapAll(ctx context.Context, userID string) (int, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id::text FROM activities WHERE user_id = $1 ORDER BY id`, userID)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: %w", err)
	}
	done := 0
	for portion := range slices.Chunk(ids, 50) {
		stale, err := db.StaleHeatmapActivities(ctx, userID, portion)
		if err != nil {
			return done, fmt.Errorf("backfill heatmap: %w", err)
		}
		for _, id := range stale {
			if err := db.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
				return done, fmt.Errorf("backfill heatmap: %w", err)
			}
			done++
		}
	}
	return done, nil
}

// GetHeatmapSettings returns all heatmap-related settings for a user. Only an
// unknown user gets the defaults; any other error is returned, so that the
// defaults cannot replace stored settings.
func (db *DB) GetHeatmapSettings(ctx context.Context, userID string) (*model.HeatmapSettings, error) {
	s := model.HeatmapSettings{TeleportThresholdM: 2000, TeleportFilterMap: true, TeleportFilterActivity: true}
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(teleport_threshold_m, $2),
		       COALESCE(teleport_filter_map, $3),
		       COALESCE(teleport_filter_activity, $4)
		FROM users WHERE id = $1`,
		userID, s.TeleportThresholdM, s.TeleportFilterMap, s.TeleportFilterActivity,
	).Scan(&s.TeleportThresholdM, &s.TeleportFilterMap, &s.TeleportFilterActivity)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load heatmap settings: %w", err)
	}
	return &s, nil
}

// UpdateHeatmapSettings writes all heatmap-related settings for a user.
func (db *DB) UpdateHeatmapSettings(ctx context.Context, userID string, s *model.HeatmapSettings) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE users SET
		    teleport_threshold_m = $2,
		    teleport_filter_map = $3,
		    teleport_filter_activity = $4
		WHERE id = $1`,
		userID, s.TeleportThresholdM, s.TeleportFilterMap, s.TeleportFilterActivity,
	)
	return err
}

// RebuildActivityHeatmapAtomic replaces one recording's lines under a
// per-activity advisory lock. Hold its row for share while reading the GPS
// and virtual flags. Other recordings cannot affect the stored result.
func (db *DB) RebuildActivityHeatmapAtomic(ctx context.Context, userID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("rebuild activity heatmap: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtext('skadia_heatmap_activity'), hashtext($1::text))`,
		activityID,
	); err != nil {
		return fmt.Errorf("rebuild activity heatmap: advisory lock: %w", err)
	}

	var ownerID string
	err = tx.QueryRow(ctx, `SELECT user_id::text FROM activities WHERE id = $1 FOR SHARE`, activityID).Scan(&ownerID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("rebuild activity heatmap: load activity: %w", err)
	}
	if err == nil && ownerID != userID {
		return nil
	}

	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1 AND user_id = $2`, activityID, userID); err != nil {
		return fmt.Errorf("rebuild activity heatmap: clear lines: %w", err)
	}
	if ownerID == userID {
		if err := insertHeatmapLinesTx(ctx, tx, activityID); err != nil {
			return fmt.Errorf("rebuild activity heatmap: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("rebuild activity heatmap: commit: %w", err)
	}
	if err := db.InvalidateTerraIncognitaCacheErr(ctx, userID); err != nil {
		return fmt.Errorf("rebuild activity heatmap: invalidate cache: %w", err)
	}
	return nil
}

// insertHeatmapLinesTx inserts the heatmap lines of an activity from its track
// (heatmapTrackLinesSQL). A jump of the GPS position starts a new line. The
// caller removes old rows.
func insertHeatmapLinesTx(ctx context.Context, tx pgx.Tx, activityID string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT a.user_id, a.id, a.sport_type, a.sub_type, l.geom, ST_Transform(l.geom, 3857), a.started_at::date
		FROM (SELECT t.activity_id, l.geom `+heatmapTrackLinesSQL+` AND t.activity_id = $1) l
		JOIN activities a ON a.id = l.activity_id WHERE `+heatmapStoredSQL,
		activityID,
	); err != nil {
		return fmt.Errorf("insert lines: %w", err)
	}
	return nil
}

// HeatmapExclusionSQL returns the value of exclude_from_heatmap for an UPDATE
// of activities that sets is_virtual to the user's choice, given as a boolean
// SQL expression (NULL keeps the flag). Only a change from virtual to real
// lifts the exclusion, any other one was set on its own. qualifier is the
// table alias with its dot, or empty. Writes that are not a choice of the
// user leave the column out: they never lift the exclusion, and the trigger
// sync_system_flags_and_tags excludes every activity that becomes virtual. The
// exception is a multisport activity: its flag follows its legs, whoever set it
// (aggregateParentMetrics).
func HeatmapExclusionSQL(qualifier, isVirtual string) string {
	return "CASE WHEN " + isVirtual + " IS TRUE THEN TRUE WHEN " + isVirtual + " IS FALSE AND " +
		qualifier + "is_virtual THEN FALSE ELSE " + qualifier + "exclude_from_heatmap END"
}
