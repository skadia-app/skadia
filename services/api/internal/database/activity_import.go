package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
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

// SetImportedTitleTx stores the title that the source gives an activity created in
// the same transaction.
func SetImportedTitleTx(ctx context.Context, tx pgx.Tx, userID, id, title string) error {
	if title == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET title = $3 WHERE user_id = $1 AND id = $2`, userID, id, title); err != nil {
		return fmt.Errorf("set imported title: %w", err)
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

// ActivityOriginalLink describes how to attach a stored original file to an
// activity and record the owning activity of original files.
type ActivityOriginalLink struct {
	UserID                string
	ActivityID            string
	FileID                string
	Format                string
	Filename              string
	OverwriteFileIdentity bool
	FileHash              *string
	HasEdits              *bool
	OnlyIfUnlinked        bool
	RequireFileHash       *string
	// RequireActiveContent rejects a missing, archived or changed staging
	// record rather than reviving it. The check runs under both file locks.
	RequireActiveContent  *string
	RequireNoParent       bool
	RequireMultisport     bool
	RequireStreamsRev     *int64
	RequireStartedAt      *time.Time
	RequireEndedAt        *time.Time
	CheckTimerTime        bool
	RequireTimerTimeS     *int
	RequireUneditedWindow bool
}

// LinkActivityOriginalFile points an activity at its stored original file and
// records that file's format, filename and owning activity in one transaction.
// An empty format or filename keeps the stored value. Split activities that
// reference the recording follow its file.
func (db *DB) LinkActivityOriginalFile(ctx context.Context, id, fileID, format, filename string) error {
	_, err := db.LinkActivityOriginalFileWithOptions(ctx, ActivityOriginalLink{
		ActivityID: id,
		FileID:     fileID,
		Format:     format,
		Filename:   filename,
	})
	return err
}

// LinkActivityOriginalFileWithOptions runs LinkActivityOriginalFileTx in its
// own transaction and reports whether the activity matched all guards.
func (db *DB) LinkActivityOriginalFileWithOptions(ctx context.Context, link ActivityOriginalLink) (bool, error) {
	var linked bool
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var err error
		linked, err = LinkActivityOriginalFileTx(ctx, tx, link)
		return err
	})
	return linked, err
}

// LinkActivityOriginalFileTx links an activity's original file within tx.
// Lock order: activity row first, then user_files rows in UUID order.
// It records parent_type='activity' and parent_id=activity_id on both the new
// and any replaced original (file_type='activity') of the same account without
// overwriting another still-existing owner, and sets the newly linked original
// active with replaced_by cleared.
func LinkActivityOriginalFileTx(ctx context.Context, tx pgx.Tx, link ActivityOriginalLink) (bool, error) {
	actUserID, oldFileID, ok, err := lockActivityForOriginalLinkTx(ctx, tx, link)
	if err != nil || !ok {
		return ok, err
	}

	fileIDs, err := lockOriginalFilesTx(ctx, tx, actUserID, link.FileID, oldFileID)
	if err != nil {
		return false, err
	}
	if link.RequireActiveContent != nil {
		var active bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files
			WHERE user_id = $1 AND id = $2 AND file_type = 'activity' AND status = 'active'
			AND file_hash = $3 AND ((parent_type = 'activity' AND parent_id = $4) OR id = NULLIF($5::text, '')::uuid))`,
			actUserID, link.FileID, *link.RequireActiveContent, link.ActivityID, oldFileID).Scan(&active)
		if err != nil || !active {
			return false, err
		}
	}

	if err := updateActivityOriginalColumnsTx(ctx, tx, actUserID, link); err != nil {
		return false, err
	}

	if link.FileID != "" {
		if err := updateSplitSourceFileTx(ctx, tx, actUserID, link); err != nil {
			return false, err
		}
	}

	if err := updateActivityOriginalFileOwnersTx(ctx, tx, actUserID, link, fileIDs); err != nil {
		return false, err
	}
	return true, nil
}

// A split keeps its source hash and window. Only the reference to the
// physical copy follows the recording when it gets a new original.
func updateSplitSourceFileTx(ctx context.Context, tx pgx.Tx, actUserID string, link ActivityOriginalLink) error {
	if _, err := tx.Exec(ctx, `
			UPDATE activity_edits e SET edit_data = jsonb_set(e.edit_data, '{source_file_id}', to_jsonb($2::uuid::text))
			FROM activities source
			WHERE source.user_id = $1 AND (source.id = $3::uuid OR source.parent_id = $3::uuid)
			  AND e.user_id = source.user_id AND e.edit_type = '`+editor.AuditEditSplit+`'
			  AND e.edit_data->>'source_activity_id' = source.id::text AND e.edit_data->>'source_hash' = source.file_hash`,
		actUserID, link.FileID, link.ActivityID,
	); err != nil {
		return fmt.Errorf("link original file: update split edits: %w", err)
	}
	return nil
}

func lockActivityForOriginalLinkTx(ctx context.Context, tx pgx.Tx, link ActivityOriginalLink) (actUserID, oldFileID string, ok bool, err error) {
	var where strings.Builder
	where.WriteString(`SELECT user_id::text, COALESCE(file_id::text, '') FROM activities WHERE id = $1`)
	args := []any{link.ActivityID}
	addArg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	if link.UserID != "" {
		where.WriteString(" AND user_id = " + addArg(link.UserID))
	}
	if link.OnlyIfUnlinked {
		where.WriteString(" AND file_id IS NULL")
	}
	if link.RequireFileHash != nil {
		where.WriteString(" AND file_hash = " + addArg(*link.RequireFileHash))
	}
	if link.RequireNoParent {
		where.WriteString(" AND parent_id IS NULL")
	}
	if link.RequireMultisport {
		where.WriteString(" AND sport_type = 'multisport'")
	}
	if link.RequireStreamsRev != nil {
		where.WriteString(" AND streams_rev = " + addArg(*link.RequireStreamsRev))
	}
	if link.RequireStartedAt != nil {
		where.WriteString(" AND started_at = " + addArg(*link.RequireStartedAt))
	}
	if link.RequireEndedAt != nil {
		where.WriteString(" AND ended_at = " + addArg(*link.RequireEndedAt))
	}
	if link.CheckTimerTime {
		where.WriteString(" AND timer_time_s IS NOT DISTINCT FROM " + addArg(link.RequireTimerTimeS))
	}
	if link.RequireUneditedWindow {
		where.WriteString(" AND NOT " + WindowEditedSQL("activities.id"))
	}
	where.WriteString(" FOR NO KEY UPDATE")

	err = tx.QueryRow(ctx, where.String(), args...).Scan(&actUserID, &oldFileID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("link original file: lock activity: %w", err)
	}
	return actUserID, oldFileID, true, nil
}

func updateActivityOriginalColumnsTx(ctx context.Context, tx pgx.Tx, actUserID string, link ActivityOriginalLink) error {
	var update strings.Builder
	if link.OverwriteFileIdentity {
		update.WriteString(`UPDATE activities SET
		file_id = NULLIF($1, '')::uuid,
		original_file_format = $2,
		original_filename = $3`)
	} else {
		update.WriteString(`UPDATE activities SET
		file_id = NULLIF($1, '')::uuid,
		original_file_format = COALESCE(NULLIF($2, ''), original_file_format),
		original_filename = COALESCE(NULLIF($3, ''), original_filename)`)
	}
	updArgs := []any{link.FileID, link.Format, link.Filename}
	addUpdArg := func(v any) string {
		updArgs = append(updArgs, v)
		return "$" + strconv.Itoa(len(updArgs))
	}
	if link.FileHash != nil {
		update.WriteString(", file_hash = " + addUpdArg(*link.FileHash))
	}
	if link.HasEdits != nil {
		update.WriteString(", has_edits = " + addUpdArg(*link.HasEdits))
	}
	update.WriteString(" WHERE id = " + addUpdArg(link.ActivityID) + " AND user_id = " + addUpdArg(actUserID))

	if _, err := tx.Exec(ctx, update.String(), updArgs...); err != nil {
		return fmt.Errorf("link original file: %w", err)
	}
	return nil
}

func lockOriginalFilesTx(ctx context.Context, tx pgx.Tx, actUserID, newFileID, oldFileID string) ([]string, error) {
	fileIDs := make([]string, 0, 2)
	if newFileID != "" {
		fileIDs = append(fileIDs, newFileID)
	}
	if oldFileID != "" && oldFileID != newFileID {
		fileIDs = append(fileIDs, oldFileID)
	}
	if len(fileIDs) == 0 {
		return nil, nil
	}

	// Lock file records in UUID order using FOR NO KEY UPDATE so concurrent
	// activity FK checks (FOR KEY SHARE) on the same file do not deadlock.
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM user_files
		WHERE user_id = $1 AND file_type = 'activity' AND id = ANY($2::uuid[])
		ORDER BY id
		FOR NO KEY UPDATE`,
		actUserID, fileIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("link original file: lock files: %w", err)
	}
	if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, fmt.Errorf("link original file: lock files: %w", err)
	}

	return fileIDs, nil
}

func updateActivityOriginalFileOwnersTx(ctx context.Context, tx pgx.Tx, actUserID string, link ActivityOriginalLink, fileIDs []string) error {
	if len(fileIDs) == 0 {
		return nil
	}
	unowned := ActivityOriginalUnownedSQL("f")
	displacedOwner := `COALESCE(
		(SELECT a.id FROM activities a
		 WHERE a.user_id = f.user_id AND a.file_id = f.id
		 ORDER BY (a.parent_id IS NOT NULL) ASC, a.created_at ASC NULLS LAST, a.id ASC
		 LIMIT 1),
		$2::uuid
	)`
	isDisplaced := `($3::uuid IS NULL OR f.id <> $3::uuid)`

	if _, err := tx.Exec(ctx, `
		UPDATE user_files f
		SET parent_type = CASE
				WHEN `+unowned+` THEN 'activity'
				WHEN `+isDisplaced+` AND f.parent_type = 'activity' AND f.parent_id = $2::uuid THEN 'activity'
				ELSE f.parent_type
			END,
			parent_id = CASE
				WHEN `+isDisplaced+` AND (`+unowned+` OR (f.parent_type = 'activity' AND f.parent_id = $2::uuid))
				THEN `+displacedOwner+`
				WHEN `+unowned+` THEN $2::uuid
				ELSE f.parent_id
			END,
			status = CASE
				WHEN $3::uuid IS NOT NULL AND f.id = $3::uuid AND f.status <> 'purging' THEN 'active'
				ELSE f.status
			END,
			replaced_by = CASE
				WHEN $3::uuid IS NOT NULL AND f.id = $3::uuid THEN NULL
				WHEN $5 AND f.parent_type='activity' AND f.parent_id=$2::uuid AND NOT EXISTS (
					SELECT 1 FROM activities a WHERE a.file_id=f.id
				) THEN $3::uuid
				ELSE f.replaced_by
			END,
			updated_at = NOW()
		WHERE f.user_id = $1
		  AND f.file_type = 'activity'
		  AND f.id = ANY($4::uuid[])`,
		actUserID, link.ActivityID, nilIfEmpty(link.FileID), fileIDs, link.RequireActiveContent != nil,
	); err != nil {
		return fmt.Errorf("link original file: update file owners: %w", err)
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

// unsettledImportGearSQL holds for an activity whose import stored everything, but
// ended before the totals of its gear were settled.
func unsettledImportGearSQL(alias string) string {
	return alias + `.import_pending_hash IS NULL AND 'processing' = ANY(` + alias + `.rule_unavailable_sources)`
}

// SettleImportGear does what FinishRuleGearImport does after an import, if the
// activity still needs it once it is locked.
func (db *DB) SettleImportGear(ctx context.Context, userID, activityID string) error {
	return db.changeAndRefreshUsage(ctx, userID, activityID, nil, false, func(tx pgx.Tx) (ids []string, err error) {
		err = tx.QueryRow(ctx, `SELECT (a.rule_pending_gear_ids || ARRAY(
			SELECT gear_id FROM activity_gear_assignments WHERE user_id = $1 AND activity_id = $2))::text[]
			FROM activities a WHERE a.user_id = $1 AND a.id = $2`, userID, activityID).Scan(&ids)
		return ids, err
	}, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE activities a SET rule_pending_gear_ids = '{}', rule_gear_handoff_until = NULL,
				rule_unavailable_sources = array_remove(rule_unavailable_sources, 'processing')
			WHERE a.user_id = $1 AND a.id = $2 AND `+unsettledImportGearSQL("a"), userID, activityID)
		return tag.RowsAffected() > 0, err
	})
}

// UnsettledImportGear returns those of an activity and its legs whose import
// stored everything, but ended before the totals of their gear were settled.
func (db *DB) UnsettledImportGear(ctx context.Context, userID, activityID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND (a.id = $2 OR a.parent_id = $2) AND `+unsettledImportGearSQL("a")+` ORDER BY a.id`, userID, activityID)
	if err != nil {
		return nil, fmt.Errorf("read unsettled gear of import: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read unsettled gear of import: %w", err)
	}
	return ids, nil
}
