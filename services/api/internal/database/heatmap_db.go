package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// InsertHeatmapData inserts both heatmap_lines and heatmap_points for an
// activity in a single transaction, sharing the expensive track decomposition
// (skadia_heatmap_track_lines). Uses COALESCE(track_public, track_full) so
// privacy zones are respected: every part of a masked track is decomposed on
// its own, so no line bridges a masked gap. Segments longer than 2000 m (GPS
// teleportation jumps) are treated as group boundaries: each contiguous group
// of points is stored as a separate row so that straight "teleportation
// lines" never appear in the heatmap.
func (db *DB) InsertHeatmapData(ctx context.Context, userID, activityID, sportType string, subType *string, startedAt time.Time, intervalM int) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("insert heatmap data: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Step 1: Shared track decomposition into temp table (dropped on commit).
	_, err = tx.Exec(ctx, `
		CREATE TEMP TABLE _heatmap_groups ON COMMIT DROP AS
		SELECT l.geom
		FROM activity_tracks t
		CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)
		WHERE t.activity_id = $1
		  AND t.track_full IS NOT NULL`,
		activityID,
	)
	if err != nil {
		return fmt.Errorf("insert heatmap data: create temp table: %w", err)
	}

	// Step 2: Insert into heatmap_lines from the shared decomposition.
	_, err = tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT $1, $2, $3, $5, geom, ST_Transform(geom, 3857), $4::date
		FROM _heatmap_groups
		WHERE geom IS NOT NULL`,
		userID, activityID, sportType, startedAt, subType,
	)
	if err != nil {
		return fmt.Errorf("insert heatmap data: insert lines: %w", err)
	}

	// Step 3: Insert into heatmap_points (with ST_Segmentize) from the shared decomposition.
	_, err = tx.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
		SELECT $1, $2, $3, $5, $4::date,
		       (ST_DumpPoints(ST_Segmentize(geom::geography, $6)::geometry)).geom
		FROM _heatmap_groups
		WHERE geom IS NOT NULL`,
		userID, activityID, sportType, startedAt, subType, intervalM,
	)
	if err != nil {
		return fmt.Errorf("insert heatmap data: insert points: %w", err)
	}

	return tx.Commit(ctx)
}

// DeleteHeatmapData removes both heatmap_lines and heatmap_points for an activity.
func (db *DB) DeleteHeatmapData(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete heatmap lines: %w", err)
	}
	_, err = db.Pool.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, activityID)
	if err != nil {
		return fmt.Errorf("delete heatmap points: %w", err)
	}
	return nil
}

// BackfillHeatmapAll populates both heatmap_lines and heatmap_points for all
// existing activities of a user that are missing from EITHER table, sharing
// the expensive track decomposition. Returns the number of activities processed.
func (db *DB) BackfillHeatmapAll(ctx context.Context, userID string, intervalM int) (int, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Step 1: Find activities missing from either table and decompose tracks.
	_, err = tx.Exec(ctx, `
		CREATE TEMP TABLE _backfill_groups ON COMMIT DROP AS
		WITH activities_to_fill AS (
		  SELECT a.id AS activity_id, a.user_id, a.sport_type, a.sub_type, a.started_at
		  FROM activities a
		  JOIN activity_tracks t ON t.activity_id = a.id
		  WHERE a.user_id = $1
		    AND t.track_full IS NOT NULL
		    AND a.has_gps AND NOT a.is_virtual
		    AND NOT a.exclude_from_heatmap
		    AND NOT a.is_group_secondary
		    AND (
		        NOT EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id)
		        OR NOT EXISTS (SELECT 1 FROM heatmap_points h WHERE h.activity_id = a.id)
		    )
		)
		SELECT af.activity_id, af.user_id, af.sport_type, af.sub_type, af.started_at, l.geom
		FROM activities_to_fill af
		JOIN activity_tracks t ON t.activity_id = af.activity_id
		CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)`,
		userID,
	)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: create temp table: %w", err)
	}

	// Step 2: Insert into heatmap_lines (skip activities already present).
	_, err = tx.Exec(ctx, `
		INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT user_id, activity_id, sport_type, sub_type, geom, ST_Transform(geom, 3857), started_at::date
		FROM _backfill_groups bg
		WHERE geom IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = bg.activity_id)`,
	)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: insert lines: %w", err)
	}

	// Step 3: Insert into heatmap_points (skip activities already present).
	result, err := tx.Exec(ctx, `
		INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
		SELECT user_id, activity_id, sport_type, sub_type, started_at::date,
		       (ST_DumpPoints(ST_Segmentize(geom::geography, $1)::geometry)).geom
		FROM _backfill_groups bg
		WHERE geom IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM heatmap_points h WHERE h.activity_id = bg.activity_id)`,
		intervalM,
	)
	if err != nil {
		return 0, fmt.Errorf("backfill heatmap: insert points: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("backfill heatmap: commit: %w", err)
	}

	// Return distinct activity count from the backfill (approximate via points rows).
	return int(result.RowsAffected()), nil
}

// GetHeatmapSettings returns all heatmap-related settings for a user.
func (db *DB) GetHeatmapSettings(ctx context.Context, userID string) (*model.HeatmapSettings, error) {
	var s model.HeatmapSettings
	err := db.Pool.QueryRow(ctx, `
		SELECT COALESCE(heatmap_sample_interval_m, 20),
		       COALESCE(teleport_threshold_m, 2000),
		       COALESCE(teleport_filter_map, true),
		       COALESCE(teleport_filter_activity, true)
		FROM users WHERE id = $1`, userID,
	).Scan(&s.SamplingIntervalM, &s.TeleportThresholdM, &s.TeleportFilterMap, &s.TeleportFilterActivity)
	if err != nil {
		// Defaults falls User nicht gefunden
		return &model.HeatmapSettings{SamplingIntervalM: 20, TeleportThresholdM: 2000, TeleportFilterMap: true, TeleportFilterActivity: true}, nil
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

// GetUserHeatmapInterval returns the user's heatmap sampling interval in meters.
func (db *DB) GetUserHeatmapInterval(ctx context.Context, userID string) (int, error) {
	s, err := db.GetHeatmapSettings(ctx, userID)
	if err != nil {
		return 20, nil
	}
	return s.SamplingIntervalM, nil
}

// UpdateUserHeatmapInterval is a compatibility wrapper (updates only the sampling interval).
func (db *DB) UpdateUserHeatmapInterval(ctx context.Context, userID string, intervalM int) error {
	s, err := db.GetHeatmapSettings(ctx, userID)
	if err != nil {
		s = &model.HeatmapSettings{SamplingIntervalM: intervalM, TeleportThresholdM: 2000, TeleportFilterMap: true, TeleportFilterActivity: true}
	} else {
		s.SamplingIntervalM = intervalM
	}
	return db.UpdateHeatmapSettings(ctx, userID, s)
}

// RebuildActivityHeatmapAtomic serializes per-activity heatmap rebuilds inside
// one database transaction. It acquires a transaction-scoped advisory lock for
// activityID, reloads live eligibility and metadata from activities under
// FOR SHARE, deletes existing heatmap rows, and inserts fresh heatmap_lines
// and heatmap_points from the committed track only when the activity still
// exists and is eligible (has_gps && !is_virtual && !exclude_from_heatmap &&
// !is_group_secondary). The user's Terra Incognita cache is invalidated after
// the transaction commits.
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

	var (
		ownerID            string
		sportType          string
		subType            *string
		startedAt          time.Time
		hasGPS             bool
		isVirtual          bool
		excludeFromHeatmap bool
		isGroupSecondary   bool
	)
	err = tx.QueryRow(ctx, `
		SELECT user_id::text, sport_type, sub_type, started_at,
		       has_gps, is_virtual, exclude_from_heatmap, is_group_secondary
		FROM activities
		WHERE id = $1
		FOR SHARE`,
		activityID,
	).Scan(&ownerID, &sportType, &subType, &startedAt, &hasGPS, &isVirtual, &excludeFromHeatmap, &isGroupSecondary)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, delErr := tx.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, activityID); delErr != nil {
			return fmt.Errorf("rebuild activity heatmap: clear missing activity lines: %w", delErr)
		}
		if _, delErr := tx.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, activityID); delErr != nil {
			return fmt.Errorf("rebuild activity heatmap: clear missing activity points: %w", delErr)
		}
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return fmt.Errorf("rebuild activity heatmap: commit missing activity cleanup: %w", commitErr)
		}
		if userID != "" {
			if cacheErr := db.InvalidateTerraIncognitaCacheErr(ctx, userID); cacheErr != nil {
				return fmt.Errorf("rebuild activity heatmap: invalidate cache: %w", cacheErr)
			}
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("rebuild activity heatmap: load activity: %w", err)
	}
	if userID != "" && ownerID != userID {
		return nil
	}

	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_lines WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("rebuild activity heatmap: clear lines: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM heatmap_points WHERE activity_id = $1`, activityID); err != nil {
		return fmt.Errorf("rebuild activity heatmap: clear points: %w", err)
	}

	if hasGPS && !isVirtual && !excludeFromHeatmap && !isGroupSecondary {
		intervalM := 20
		if err := tx.QueryRow(ctx,
			`SELECT COALESCE(heatmap_sample_interval_m, 20) FROM users WHERE id = $1`,
			ownerID,
		).Scan(&intervalM); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("rebuild activity heatmap: load user interval: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			CREATE TEMP TABLE _heatmap_activity_rebuild ON COMMIT DROP AS
			SELECT l.geom
			FROM activity_tracks t
			CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)
			WHERE t.activity_id = $1
			  AND t.track_full IS NOT NULL`,
			activityID,
		); err != nil {
			return fmt.Errorf("rebuild activity heatmap: decompose track: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
			SELECT $1, $2, $3, $5, geom, ST_Transform(geom, 3857), $4::date
			FROM _heatmap_activity_rebuild
			WHERE geom IS NOT NULL`,
			ownerID, activityID, sportType, startedAt, subType,
		); err != nil {
			return fmt.Errorf("rebuild activity heatmap: insert lines: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
			SELECT $1, $2, $3, $5, $4::date,
			       (ST_DumpPoints(ST_Segmentize(geom::geography, $6)::geometry)).geom
			FROM _heatmap_activity_rebuild
			WHERE geom IS NOT NULL`,
			ownerID, activityID, sportType, startedAt, subType, intervalM,
		); err != nil {
			return fmt.Errorf("rebuild activity heatmap: insert points: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("rebuild activity heatmap: commit: %w", err)
	}
	if err := db.InvalidateTerraIncognitaCacheErr(ctx, ownerID); err != nil {
		return fmt.Errorf("rebuild activity heatmap: invalidate cache: %w", err)
	}
	return nil
}

// RebuildRuleActivityHeatmap delegates to RebuildActivityHeatmapAtomic so rule
// and import paths always serialize per activity and validate live eligibility.
func (db *DB) RebuildRuleActivityHeatmap(ctx context.Context, a *model.Activity) error {
	if a == nil {
		return nil
	}
	return db.RebuildActivityHeatmapAtomic(ctx, a.UserID, a.ID)
}

// HeatmapExclusionSQL returns the value of exclude_from_heatmap for an UPDATE
// of activities that sets is_virtual to the user's choice, given as a boolean
// SQL expression (NULL keeps the flag). Only a change from virtual to real
// lifts the exclusion, any other one was set on its own. qualifier is the
// table alias with its dot, or empty. Writes that are not a choice of the
// user leave the column out: they never lift the exclusion, and the trigger
// sync_system_flags_and_tags excludes every activity that becomes virtual.
func HeatmapExclusionSQL(qualifier, isVirtual string) string {
	return "CASE WHEN " + isVirtual + " IS TRUE THEN TRUE WHEN " + isVirtual + " IS FALSE AND " +
		qualifier + "is_virtual THEN FALSE ELSE " + qualifier + "exclude_from_heatmap END"
}
