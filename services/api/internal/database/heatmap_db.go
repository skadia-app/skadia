package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// heatmapDrawnSQL is the condition that the heatmap draws the activity a.
const heatmapDrawnSQL = `a.has_gps AND NOT a.is_virtual AND NOT a.exclude_from_heatmap AND NOT a.is_group_secondary`

// StaleHeatmapActivities returns the user's activities whose heatmap rows do not
// match their settings: rows of an activity that is excluded or virtual, or
// missing rows of one that is drawn. ids limits the check to these activities;
// nil checks all. Recordings that became secondaries of a group keep their
// rows: all recordings of a group may be drawn, and counting each group once is
// tracked in #181.
func (db *DB) StaleHeatmapActivities(ctx context.Context, userID string, ids []string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text
		FROM activities a
		CROSS JOIN LATERAL (
			SELECT EXISTS (SELECT FROM heatmap_lines h WHERE h.activity_id = a.id) AS lines,
			       EXISTS (SELECT FROM heatmap_points h WHERE h.activity_id = a.id) AS points
		) stored
		WHERE a.user_id = $1 AND ($2::uuid[] IS NULL OR a.id = ANY($2::uuid[]))
		  AND CASE WHEN `+heatmapDrawnSQL+`
		           THEN NOT (stored.lines AND stored.points)
		                AND EXISTS (SELECT FROM activity_tracks t WHERE t.activity_id = a.id AND t.track_full IS NOT NULL
		                            AND NOT ST_IsEmpty(COALESCE(t.track_public, t.track_full)))
		           WHEN a.has_gps AND NOT a.is_virtual AND NOT a.exclude_from_heatmap THEN false
		           ELSE stored.lines OR stored.points END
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
// for which they are missing or out of date and returns their number.
func (db *DB) BackfillHeatmapAll(ctx context.Context, userID string) (int, error) {
	stale, err := db.StaleHeatmapActivities(ctx, userID, nil)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: %w", err)
	}
	for i, id := range stale {
		if err := db.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
			return i, fmt.Errorf("backfill heatmap: %w", err)
		}
	}
	return len(stale), nil
}

// GetHeatmapSettings returns all heatmap-related settings for a user.
func (db *DB) GetHeatmapSettings(ctx context.Context, userID string) (*model.HeatmapSettings, error) {
	return loadHeatmapSettings(ctx, db.Pool, userID)
}

// loadHeatmapSettings returns the defaults for an unknown user only. Any other
// error is returned: rows built with the wrong settings would stay.
func loadHeatmapSettings(ctx context.Context, q rowQuerier, userID string) (*model.HeatmapSettings, error) {
	s := model.HeatmapSettings{SamplingIntervalM: 20, TeleportThresholdM: 2000, TeleportFilterMap: true, TeleportFilterActivity: true}
	err := q.QueryRow(ctx, `
		SELECT COALESCE(heatmap_sample_interval_m, $2),
		       COALESCE(teleport_threshold_m, $3),
		       COALESCE(teleport_filter_map, $4),
		       COALESCE(teleport_filter_activity, $5)
		FROM users WHERE id = $1`,
		userID, s.SamplingIntervalM, s.TeleportThresholdM, s.TeleportFilterMap, s.TeleportFilterActivity,
	).Scan(&s.SamplingIntervalM, &s.TeleportThresholdM, &s.TeleportFilterMap, &s.TeleportFilterActivity)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load heatmap settings: %w", err)
	}
	return &s, nil
}

// UpdateHeatmapSettings writes all heatmap-related settings for a user.
func (db *DB) UpdateHeatmapSettings(ctx context.Context, userID string, s *model.HeatmapSettings) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE users SET
		    heatmap_sample_interval_m = $2,
		    teleport_threshold_m = $3,
		    teleport_filter_map = $4,
		    teleport_filter_activity = $5
		WHERE id = $1`,
		userID, s.SamplingIntervalM, s.TeleportThresholdM, s.TeleportFilterMap, s.TeleportFilterActivity,
	)
	return err
}

// RebuildActivityHeatmapAtomic is the only writer of heatmap_lines and
// heatmap_points. It replaces the rows of one activity of the user in one
// transaction, which holds an advisory lock per activity and a share lock on
// the activity: concurrent rebuilds cannot duplicate rows, and flags cannot
// change in between. An activity that is not drawn (heatmapDrawnSQL) or no
// longer exists only loses its rows; that of another user is left alone. The
// user's Terra Incognita cache is invalidated after the commit.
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

	for _, table := range []string{"heatmap_lines", "heatmap_points"} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE activity_id = $1 AND user_id = $2`, activityID, userID); err != nil {
			return fmt.Errorf("rebuild activity heatmap: clear %s: %w", table, err)
		}
	}
	// A statement of its own: it sees what was committed while the lock was
	// awaited, also in other rows.
	var drawn bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM activities a WHERE a.id = $1 AND `+heatmapDrawnSQL+`)`, activityID).Scan(&drawn); err != nil {
		return fmt.Errorf("rebuild activity heatmap: check activity: %w", err)
	}
	if drawn {
		settings, err := loadHeatmapSettings(ctx, tx, userID)
		if err != nil {
			return fmt.Errorf("rebuild activity heatmap: %w", err)
		}
		if err := insertHeatmapRowsTx(ctx, tx, activityID, settings.SamplingIntervalM); err != nil {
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

// insertHeatmapRowsTx inserts both kinds of heatmap rows of an activity from one
// decomposition of its track (skadia_heatmap_track_lines). The public track is
// used if there is one, so privacy zones are respected: every part of a masked
// track is decomposed on its own, and no line bridges a masked gap. A jump of
// the GPS position starts a new line. The caller removes old rows.
func insertHeatmapRowsTx(ctx context.Context, tx pgx.Tx, activityID string, intervalM int) error {
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE _heatmap_rebuild ON COMMIT DROP AS
		SELECT a.user_id, a.id AS activity_id, a.sport_type, a.sub_type, a.started_at::date AS activity_date, l.geom
		FROM activities a
		JOIN activity_tracks t ON t.activity_id = a.id
		CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)
		WHERE a.id = $1 AND t.track_full IS NOT NULL AND l.geom IS NOT NULL`,
		activityID,
	); err != nil {
		return fmt.Errorf("decompose track: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT user_id, activity_id, sport_type, sub_type, geom, ST_Transform(geom, 3857), activity_date
		FROM _heatmap_rebuild`,
	); err != nil {
		return fmt.Errorf("insert lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
		SELECT user_id, activity_id, sport_type, sub_type, activity_date,
		       (ST_DumpPoints(ST_Segmentize(geom::geography, $1)::geometry)).geom
		FROM _heatmap_rebuild`,
		intervalM,
	); err != nil {
		return fmt.Errorf("insert points: %w", err)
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
