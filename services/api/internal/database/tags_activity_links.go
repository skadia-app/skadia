package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetTagActivityIDs returns the IDs of all activities associated with the given tag.
func (db *DB) GetTagActivityIDs(ctx context.Context, tagID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT activity_id FROM activity_tags WHERE tag_id = $1`, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("get tag activity ids: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tag activity ids: %w", err)
	}
	return ids, nil
}

// ListTagAffectedActivityIDs returns all activity IDs owned by userID that
// reference tagID either through activity_tags or through activities.tags.
func (db *DB) ListTagAffectedActivityIDs(ctx context.Context, userID, tagID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text
		FROM activities a
		JOIN tags t ON t.id = $2 AND t.user_id = $1
		WHERE a.user_id = $1
		  AND (t.name = ANY(COALESCE(a.tags, '{}'))
		       OR a.id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $2))
		ORDER BY a.id`,
		userID, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("list tag affected activity ids: %w", err)
	}
	defer rows.Close()
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// GetTagsByActivity returns all tags assigned to an activity via the activity_tags junction table.
func (db *DB) GetTagsByActivity(ctx context.Context, activityID string) ([]model.Tag, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+tagSelectColsAliased("t")+`
		FROM tags t
		JOIN activity_tags at ON at.tag_id = t.id
		WHERE at.activity_id = $1
		ORDER BY t.name ASC`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get tags by activity: %w", err)
	}
	defer rows.Close()

	var tags []model.Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		tags = append(tags, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tags by activity: %w", err)
	}
	if tags == nil {
		tags = []model.Tag{}
	}
	return tags, nil
}

// GetTagActivities returns a lightweight list of activities that have the given tag.
func (db *DB) GetTagActivities(ctx context.Context, tagID, userID string) ([]model.TagActivity, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id, a.title, NULLIF(`+activityTitleSQL+`, ''), a.title_auto, COALESCE(a.title_is_manual, false), a.started_at, a.sport_type, a.distance_m, a.timezone
		FROM activities a
		JOIN activity_tags at_join ON at_join.activity_id = a.id
		WHERE at_join.tag_id = $1 AND a.user_id = $2
		ORDER BY a.started_at DESC
		LIMIT 50
	`, tagID, userID)
	if err != nil {
		return nil, fmt.Errorf("get tag activities: %w", err)
	}
	defer rows.Close()
	var activities []model.TagActivity
	for rows.Next() {
		var a model.TagActivity
		if err := rows.Scan(&a.ID, &a.Title, &a.DisplayTitle, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.SportType, &a.DistanceM, &a.Timezone); err != nil {
			return nil, fmt.Errorf("scan tag activity: %w", err)
		}
		activities = append(activities, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tag activities: %w", err)
	}
	if activities == nil {
		activities = []model.TagActivity{}
	}
	return activities, nil
}

// loadAndLockTagSnapshotsTx captures pre-write activity state under the same
// row locks as the mutation. A merge selects by source tag, bulk edits by ID.
func loadAndLockTagSnapshotsTx(ctx context.Context, tx pgx.Tx, userID, sourceName, sourceTagID string, ids []string) ([]string, map[string]*model.Activity, error) {
	rows, err := tx.Query(ctx, `
		SELECT
			a.id::text,
			a.user_id::text,
			COALESCE(a.sport_type, ''),
			a.sub_type,
			COALESCE(a.is_indoor, false),
			COALESCE(a.is_virtual, false),
			COALESCE(a.is_electric, false),
			COALESCE(a.is_commute, false),
			COALESCE(a.has_gps, false),
			COALESCE(a.is_group_secondary, false),
			COALESCE(a.exclude_from_heatmap, false),
			COALESCE(a.exclude_from_stats, false),
			COALESCE(a.exclude_lift_subtraction, false),
			a.title,
			COALESCE(a.title_is_manual, false),
			NULLIF(a.description, ''),
			COALESCE(a.tags, '{}'),
			(SELECT aga.gear_id::text
			 FROM activity_gear_assignments aga
			 WHERE aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary'
			 LIMIT 1),
			COALESCE(a.visibility, ''),
			a.workout_feel,
			a.workout_rpe,
			COALESCE(a.is_manual_entry, false),
			a.source,
			a.location_lat,
			a.location_lng,
			a.distance_m,
			a.elevation_gain_m,
			a.parent_id::text,
			a.file_id::text
		FROM activities a
		WHERE a.user_id = $1
		  AND (a.id = ANY($4::uuid[]) OR ($4::uuid[] IS NULL AND (
		      $2 = ANY(COALESCE(a.tags, '{}'))
		      OR a.id IN (SELECT activity_id FROM activity_tags WHERE tag_id = NULLIF($3, '')::uuid)
		  )))
		ORDER BY a.id
		FOR NO KEY UPDATE`,
		userID, sourceName, sourceTagID, ids,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("merge tags: affected activities: %w", err)
	}
	defer rows.Close()

	var affected []string
	snapshots := make(map[string]*model.Activity)
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID,
			&a.UserID,
			&a.SportType,
			&a.SubType,
			&a.IsIndoor,
			&a.IsVirtual,
			&a.IsElectric,
			&a.IsCommute,
			&a.HasGPS,
			&a.IsGroupSecondary,
			&a.ExcludeFromHeatmap,
			&a.ExcludeFromStats,
			&a.ExcludeLiftSubtraction,
			&a.Title,
			&a.TitleIsManual,
			&a.Description,
			&a.Tags,
			&a.GearID,
			&a.Visibility,
			&a.WorkoutFeel,
			&a.WorkoutRpe,
			&a.IsManualEntry,
			&a.Source,
			&a.LocationLat,
			&a.LocationLng,
			&a.DistanceM,
			&a.ElevationGainM,
			&a.ParentID,
			&a.FileID,
		); err != nil {
			return nil, nil, fmt.Errorf("merge tags: scan affected activity: %w", err)
		}
		affected = append(affected, a.ID)
		snap := a
		snapshots[a.ID] = &snap
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("merge tags: iterate affected activities: %w", err)
	}
	return affected, snapshots, nil
}

// recomputeTagActivityCountTx locks the target tag row FOR NO KEY UPDATE in a
// separate statement before recounting activity_count from activity_tags so
// READ COMMITTED always evaluates the subquery under a fresh post-lock snapshot
// without deadlocking against FK FOR KEY SHARE locks on activity_tags.
func recomputeTagActivityCountTx(ctx context.Context, tx pgx.Tx, tagID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 FOR NO KEY UPDATE`, tagID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`UPDATE tags
		 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
		 WHERE id = $1`,
		tagID)
	return err
}

// LinkActivityTag links a tag to an activity with the given assignment type.
// If the link already exists, it's silently ignored (ON CONFLICT DO NOTHING).
// tags.activity_count is maintained by trg_activity_tags_after_insert.
func (db *DB) LinkActivityTag(ctx context.Context, activityID, tagID, assignedBy string) error {
	return linkActivityTagNoCountExec(ctx, db.Pool, activityID, tagID, assignedBy)
}

func linkActivityTagNoCountExec(ctx context.Context, q systemModifierTagSyncQuerier, activityID, tagID, assignedBy string) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, $3)
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID, assignedBy); err != nil {
		return fmt.Errorf("link activity tag: %w", err)
	}
	return nil
}

// linkActivityTagExec runs the LinkActivityTag SQL inside tx with an explicit
// pre-locked activity_count recount. Used by LinkActivityTagTx inside suspended
// modifier-sync transactions where trg_activity_tags_after_insert is skipped.
func linkActivityTagExec(ctx context.Context, tx pgx.Tx, activityID, tagID, assignedBy string) error {
	if err := linkActivityTagNoCountExec(ctx, tx, activityID, tagID, assignedBy); err != nil {
		return err
	}
	if err := recomputeTagActivityCountTx(ctx, tx, tagID); err != nil {
		return fmt.Errorf("link activity tag: update count: %w", err)
	}
	return nil
}

// RecordTagRemoval records that a user explicitly removed a system tag from an activity.
// This prevents enrichment from re-adding the tag later.
func (db *DB) RecordTagRemoval(ctx context.Context, activityID, tagID string) error {
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO activity_tag_removals (activity_id, tag_id)
		 VALUES ($1, $2)
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID)
	return err
}

// ClearTagRemoval deletes a removal record, allowing enrichment to re-add the tag.
// Called when a user manually re-assigns a system tag to an activity.
func (db *DB) ClearTagRemoval(ctx context.Context, activityID, tagID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
		activityID, tagID)
	return err
}

// IsTagRemovalRecorded checks whether a user has explicitly removed a system tag from an activity.
func (db *DB) IsTagRemovalRecorded(ctx context.Context, activityID, tagID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
		activityID, tagID).Scan(&exists)
	return exists, err
}
