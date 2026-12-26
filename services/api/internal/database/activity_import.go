package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) CheckDuplicate(ctx context.Context, userID, fileHash string) (*model.Activity, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, sport_type, started_at FROM activities WHERE user_id = $1 AND file_hash = $2 LIMIT 1`,
		userID, fileHash,
	)
	var a model.Activity
	err := row.Scan(&a.ID, &a.SportType, &a.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check duplicate: %w", err)
	}
	return &a, nil
}

func (db *DB) CheckTimeOverlap(ctx context.Context, userID string, startedAt, endedAt time.Time) (*model.Activity, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, sport_type, started_at FROM activities
		 WHERE user_id = $1
		   AND started_at < $3
		   AND ended_at > $2
		 LIMIT 1`,
		userID, startedAt, endedAt,
	)
	var a model.Activity
	err := row.Scan(&a.ID, &a.SportType, &a.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check time overlap: %w", err)
	}
	return &a, nil
}

// FindActivitiesByTimeRange looks for duplicate candidates near the midpoint
// of the time window. Only restrict the sport when it is known.
// Include grouped and multisport legs so standalone exports can match
// their own source, but never a derived fusion result. Exclude results before
// limiting candidates, then prefer the closest start among simultaneous rides.
//
// A trimmed activity can begin later than its recording did, so it is also a
// candidate if its first stored point is as close to the midpoint or to
// firstPoint, that of the file. They differ if the file or the recording leaves
// out the time before the first position.
func (db *DB) FindActivitiesByTimeRange(ctx context.Context, userID string, from, to, firstPoint time.Time, sportType string) ([]model.Activity, error) {
	knownSport := sportType != "" && sportType != "unknown" && sportType != "generic"
	midpoint := from.Add(to.Sub(from) / 2)
	delay := firstPoint.Sub(midpoint)
	trimmed, recordedFrom, err := db.trimmedRecordingsBeginningIn(ctx, userID, from.Add(min(delay, 0)), to.Add(max(delay, 0)))
	if err != nil {
		return nil, err
	}
	for i, start := range recordedFrom {
		if start.Sub(firstPoint).Abs() < start.Sub(midpoint).Abs() {
			recordedFrom[i] = start.Add(-delay)
		}
	}

	query := `SELECT id, parent_id, sport_type, started_at, ended_at, elapsed_time_s, distance_m,
	                 avg_heart_rate, max_heart_rate, avg_power_w, max_power_w,
	                 avg_cadence, avg_temperature_c, elevation_gain_m
	          FROM activities a
	          WHERE a.user_id = $1 AND (a.started_at BETWEEN $2 AND $3 OR a.id = ANY($5::uuid[]))
	            AND NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m
	                            WHERE m.merged_id = a.id AND m.user_id = a.user_id)`
	args := []any{userID, from, to, midpoint, trimmed, recordedFrom}
	if knownSport {
		query += " AND sport_type = $7"
		args = append(args, sportType)
	}
	query += ` ORDER BY abs(extract(epoch FROM COALESCE(
	             (SELECT r.start FROM unnest($5::uuid[], $6::timestamptz[]) AS r(id, start) WHERE r.id = a.id),
	             started_at) - $4::timestamptz)), id LIMIT 6`

	rows, err := db.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []model.Activity
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID, &a.ParentID, &a.SportType, &a.StartedAt, &a.EndedAt, &a.ElapsedTimeS, &a.DistanceM,
			&a.AvgHeartRate, &a.MaxHeartRate, &a.AvgPowerW, &a.MaxPowerW,
			&a.AvgCadence, &a.AvgTemperatureC, &a.ElevationGainM,
		); err != nil {
			return nil, err
		}
		result = append(result, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// SetReplacedFileIdentity records the file a re-import replaced the
// activity with. The file hash is stored so later re-imports recognise the
// replacing file; it is kept when another activity of the user already holds
// it (unique per user), so the replace itself never fails on it. Format and
// filename are recorded only for activities without a stored original: an
// existing file_id keeps describing the stored file until post-processing
// links the newly stored original (LinkActivityOriginalFile). Empty values
// keep the stored ones.
func (db *DB) SetReplacedFileIdentity(ctx context.Context, id, fileHash, format, filename string) error {
	return setReplacedFileIdentity(ctx, db.Pool, id, fileHash, format, filename, fileHash)
}

func setReplacedFileIdentity(ctx context.Context, q Querier, id, fileHash, format, filename, pendingHash string) error {
	_, err := q.Exec(ctx, `
		UPDATE activities a SET
			import_pending_hash = $5,
			file_hash = CASE
				WHEN $2::text IS NULL THEN a.file_hash
				WHEN EXISTS (SELECT 1 FROM activities o
				             WHERE o.user_id = a.user_id AND o.file_hash = $2 AND o.id <> a.id) THEN a.file_hash
				ELSE $2 END,
			original_file_format = CASE WHEN a.file_id IS NULL
				THEN COALESCE($3, a.original_file_format) ELSE a.original_file_format END,
			original_filename = CASE WHEN a.file_id IS NULL
				THEN COALESCE($4, a.original_filename) ELSE a.original_filename END
		WHERE a.id = $1`,
		id, nilIfEmpty(fileHash), nilIfEmpty(format), nilIfEmpty(filename), nilIfEmpty(pendingHash),
	)
	if err != nil {
		return fmt.Errorf("set replaced file identity: %w", err)
	}
	return nil
}

// CompleteActivityImport consumes the exact pending attempt under the
// post-process lock (or the recording lock for an aggregate).
func (db *DB) CompleteActivityImport(ctx context.Context, userID, id, hash string) error {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activities SET import_pending_hash = NULL
		WHERE user_id = $1 AND id = $2 AND import_pending_hash = $3`, userID, id, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

// UpdateActivityFileInfoWithoutStoredFile records the original format and
// filename of an activity that has no stored original file. Activities with a
// file_id are left unchanged: their format and filename describe that stored
// file and must not be overwritten by data that was not stored.
func (db *DB) UpdateActivityFileInfoWithoutStoredFile(ctx context.Context, id, format, filename string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities SET
			original_file_format = $2,
			original_filename = $3
		WHERE id = $1 AND file_id IS NULL`,
		id, format, filename,
	)
	if err != nil {
		return fmt.Errorf("update file info: %w", err)
	}
	return nil
}

// LinkActivityOriginalFile points an activity at its stored original file and
// records that file's format and filename in the same statement, so the three
// columns are written together. An empty format or filename keeps the stored
// value. The activities that were split off the recording follow, as they name
// its file.
func (db *DB) LinkActivityOriginalFile(ctx context.Context, id, fileID, format, filename string) error {
	_, err := db.Pool.Exec(ctx, `
		WITH linked AS (
			UPDATE activities SET
				file_id = $2::uuid,
				original_file_format = COALESCE(NULLIF($3, ''), original_file_format),
				original_filename = COALESCE(NULLIF($4, ''), original_filename)
			WHERE id = $1
			RETURNING id, user_id
		)
		UPDATE activity_edits e SET edit_data = jsonb_set(e.edit_data, '{source_file_id}', to_jsonb($2::uuid::text))
		FROM linked l JOIN activities source ON source.user_id = l.user_id AND (source.id = l.id OR source.parent_id = l.id)
		WHERE e.user_id = l.user_id AND e.edit_type = '`+editor.AuditEditSplit+`'
		  AND e.edit_data->>'source_activity_id' = source.id::text AND e.edit_data->>'source_hash' = source.file_hash`,
		id, fileID, format, filename,
	)
	if err != nil {
		return fmt.Errorf("link original file: %w", err)
	}
	return nil
}

// GetImportSettings falls back to defaults if the settings cannot be read.
func (db *DB) GetImportSettings(ctx context.Context, userID string) (*model.ImportSettings, error) {
	s, err := importSettingsOn(ctx, db.Pool, userID, false)
	if err != nil {
		s = &model.ImportSettings{}
		s.Normalize()
	}
	return s, nil
}

func importSettingsOn(ctx context.Context, q Querier, userID string, lock bool) (*model.ImportSettings, error) {
	query := `SELECT COALESCE(import_conflict_strategy, 'enrich_missing'),
		        COALESCE(gps_duplicate_threshold, $2),
		        COALESCE(fusion_time_window_min, $3)
		 FROM users WHERE id = $1`
	if lock {
		// Grouping already holds activity locks. Retry the transaction instead
		// of waiting on a writer that might need one of those activities.
		query += " FOR SHARE NOWAIT"
	}
	var s model.ImportSettings
	err := q.QueryRow(ctx, query, userID, model.DefaultGPSDuplicateThreshold, model.DefaultFusionTimeWindowMin).Scan(&s.ConflictStrategy, &s.GPSDuplicateThreshold, &s.FusionTimeWindowMin)
	if err != nil {
		return nil, fmt.Errorf("load import settings: %w", err)
	}
	s.Normalize()
	return &s, nil
}

// UpdateImportSettings saves the user's import preferences. A changed overlap
// threshold or time window makes the fusion candidates stale; the next pass
// finds out which pairs it affects.
func (db *DB) UpdateImportSettings(ctx context.Context, userID string, s *model.ImportSettings) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var changed bool
		err := tx.QueryRow(ctx,
			`WITH old AS (
			     SELECT id, gps_duplicate_threshold, fusion_time_window_min FROM users WHERE id = $1 FOR NO KEY UPDATE
			 )
			 UPDATE users u
			 SET import_conflict_strategy = $2, gps_duplicate_threshold = $3, fusion_time_window_min = $4
			 FROM old WHERE u.id = old.id
			 RETURNING old.gps_duplicate_threshold <> $3 OR old.fusion_time_window_min <> $4`,
			userID, s.ConflictStrategy, s.GPSDuplicateThreshold, s.FusionTimeWindowMin,
		).Scan(&changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("update import settings: %w", err)
		}
		if !changed {
			return nil
		}
		return invalidateFusionCacheOn(ctx, tx, userID)
	})
}
