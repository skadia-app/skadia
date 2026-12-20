package importer

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
)

type queuedPhotoMutationSnapshot struct {
	photos    map[string]activityPhotoSnapshot
	userFiles map[string]userFileSnapshot
}

type activityPhotoSnapshot struct {
	ActivityID                      sql.NullString
	FileID                          sql.NullString
	FileSizeBytes                   sql.NullInt64
	FileHash                        sql.NullString
	Width                           sql.NullInt64
	Height                          sql.NullInt64
	PHash                           sql.NullInt64
	OriginalFilename                sql.NullString
	ContentType                     sql.NullString
	IsVideo                         sql.NullBool
	DurationS                       sql.NullFloat64
	VideoWidth                      sql.NullInt64
	VideoHeight                     sql.NullInt64
	TakenAt                         sql.NullTime
	Lat                             sql.NullFloat64
	Lng                             sql.NullFloat64
	LocationSource                  sql.NullString
	ClipEmbedding                   sql.NullString
	ClipEmbeddingError              sql.NullString
	ClipEmbeddingErrorFileID        sql.NullString
	ClipEmbeddingErrorFileUpdatedAt sql.NullTime
}

type userFileSnapshot struct {
	Status     string
	ReplacedBy sql.NullString
}

func (s *Service) snapshotQueuedPhotoMutationState(ctx context.Context, userID string) (*queuedPhotoMutationSnapshot, error) {
	if s.DB == nil {
		return nil, nil
	}
	snap := &queuedPhotoMutationSnapshot{
		photos:    map[string]activityPhotoSnapshot{},
		userFiles: map[string]userFileSnapshot{},
	}
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT id::text, activity_id::text, file_id::text, file_size_bytes, file_hash,
		       width, height, phash, original_filename, content_type, is_video,
		       duration_s, video_width, video_height, taken_at, lat, lng,
		       location_source, clip_embedding::text, clip_embedding_error,
		       clip_embedding_error_file_id::text, clip_embedding_error_file_updated_at
		FROM activity_photos
		WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("snapshot queued photo rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var row activityPhotoSnapshot
		if err := rows.Scan(&id, &row.ActivityID, &row.FileID, &row.FileSizeBytes, &row.FileHash,
			&row.Width, &row.Height, &row.PHash, &row.OriginalFilename, &row.ContentType, &row.IsVideo,
			&row.DurationS, &row.VideoWidth, &row.VideoHeight, &row.TakenAt, &row.Lat, &row.Lng,
			&row.LocationSource, &row.ClipEmbedding, &row.ClipEmbeddingError,
			&row.ClipEmbeddingErrorFileID, &row.ClipEmbeddingErrorFileUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan queued photo snapshot: %w", err)
		}
		snap.photos[id] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queued photo snapshot: %w", err)
	}

	fileRows, err := s.DB.Pool.Query(ctx,
		`SELECT id::text, status, replaced_by::text FROM user_files WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("snapshot queued photo files: %w", err)
	}
	defer fileRows.Close()
	for fileRows.Next() {
		var id string
		var row userFileSnapshot
		if err := fileRows.Scan(&id, &row.Status, &row.ReplacedBy); err != nil {
			return nil, fmt.Errorf("scan queued photo file snapshot: %w", err)
		}
		snap.userFiles[id] = row
	}
	if err := fileRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queued photo file snapshot: %w", err)
	}
	return snap, nil
}

func (s *Service) compensateFailedQueuedPhotoResolve(ctx context.Context, userID string, result *PhotoResult, snap *queuedPhotoMutationSnapshot) error {
	if result == nil || result.PhotoID == "" || s.DB == nil || snap == nil {
		return nil
	}

	// Snapshot absence is not evidence that this attempt created a photo.
	// Require the insertion result before deleting an unsnapshotted row.
	if _, existed := snap.photos[result.PhotoID]; !existed && result.Status != "created" {
		return fmt.Errorf("cannot compensate photo without mutation ownership")
	}

	return runQueuedPhotoCleanup(ctx, func(cleanupCtx context.Context) error {
		return s.compensateQueuedPhotoMutation(cleanupCtx, userID, result, snap)
	})
}

func (s *Service) compensateQueuedPhotoMutation(cleanupCtx context.Context, userID string, result *PhotoResult, snap *queuedPhotoMutationSnapshot) error {
	fileIDs, err := s.currentPhotoFileIDs(cleanupCtx, userID, result.PhotoID)
	if err != nil {
		return err
	}

	if before, ok := snap.photos[result.PhotoID]; ok {
		if before.FileID.Valid && before.FileID.String != "" && !containsString(fileIDs, before.FileID.String) {
			fileIDs = append(fileIDs, before.FileID.String)
		}
		if err := s.restoreActivityPhotoSnapshot(cleanupCtx, userID, result.PhotoID, before); err != nil {
			return err
		}
	} else {
		if _, err := s.DB.Pool.Exec(cleanupCtx,
			`DELETE FROM activity_photos WHERE id = $1 AND user_id = $2`,
			result.PhotoID, userID,
		); err != nil {
			return fmt.Errorf("delete assigned activity photo row: %w", err)
		}
	}

	for _, fileID := range fileIDs {
		if before, ok := snap.userFiles[fileID]; ok {
			// An untouched file retains the source revision bound to its embedding state.
			if _, err := s.DB.Pool.Exec(cleanupCtx,
				`UPDATE user_files
				 SET status = $1, replaced_by = NULLIF($2, '')::uuid, updated_at = NOW()
				 WHERE id = $3 AND user_id = $4
				   AND (status IS DISTINCT FROM $1 OR replaced_by IS DISTINCT FROM NULLIF($2, '')::uuid)`,
				before.Status, nullableStringValue(before.ReplacedBy), fileID, userID,
			); err != nil {
				return fmt.Errorf("restore queued photo file %s: %w", fileID, err)
			}
			continue
		}
		if s.ShadowFS != nil {
			if err := s.ShadowFS.Delete(cleanupCtx, userID, fileID); err != nil {
				return fmt.Errorf("delete assigned photo file %s: %w", fileID, err)
			}
		}
	}
	return nil
}

func (s *Service) currentPhotoFileIDs(ctx context.Context, userID, photoID string) ([]string, error) {
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT id::text
		FROM user_files
		WHERE user_id = $1
		  AND (id = (SELECT file_id FROM activity_photos WHERE id = $2 AND user_id = $1)
		       OR (parent_type = 'photo' AND parent_id = $2))`,
		userID, photoID,
	)
	if err != nil {
		return nil, fmt.Errorf("list queued photo files: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var fileID string
		if err := rows.Scan(&fileID); err != nil {
			return nil, fmt.Errorf("scan queued photo file: %w", err)
		}
		out = append(out, fileID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate queued photo files: %w", err)
	}
	return out, nil
}

func (s *Service) restoreActivityPhotoSnapshot(ctx context.Context, userID, photoID string, before activityPhotoSnapshot) error {
	_, err := s.DB.Pool.Exec(ctx, `
		UPDATE activity_photos
		SET activity_id = NULLIF($1, '')::uuid,
		    file_id = NULLIF($2, '')::uuid,
		    file_size_bytes = $3::bigint,
		    file_hash = NULLIF($4, ''),
		    width = $5::integer,
		    height = $6::integer,
		    phash = $7::bigint,
		    original_filename = NULLIF($8, ''),
		    content_type = NULLIF($9, ''),
		    is_video = $10::boolean,
		    duration_s = $11::double precision,
		    video_width = $12::integer,
		    video_height = $13::integer,
		    taken_at = $14::timestamptz,
		    lat = $15::double precision,
		    lng = $16::double precision,
		    location_source = NULLIF($17, ''),
		    clip_embedding = CASE WHEN $18 = '' THEN NULL ELSE $18::vector END,
		    clip_embedding_error = NULLIF($19, ''),
		    clip_embedding_error_file_id = NULLIF($20, '')::uuid,
		    clip_embedding_error_file_updated_at = $21::timestamptz
		WHERE id = $22 AND user_id = $23`,
		nullableStringValue(before.ActivityID), nullableStringValue(before.FileID), nullableInt64Value(before.FileSizeBytes),
		nullableStringValue(before.FileHash), nullableInt64Value(before.Width), nullableInt64Value(before.Height),
		nullableInt64Value(before.PHash), nullableStringValue(before.OriginalFilename), nullableStringValue(before.ContentType),
		nullableBoolValue(before.IsVideo), nullableFloat64Value(before.DurationS), nullableInt64Value(before.VideoWidth),
		nullableInt64Value(before.VideoHeight), nullableTimeValue(before.TakenAt), nullableFloat64Value(before.Lat),
		nullableFloat64Value(before.Lng), nullableStringValue(before.LocationSource), nullableStringValue(before.ClipEmbedding),
		nullableStringValue(before.ClipEmbeddingError), nullableStringValue(before.ClipEmbeddingErrorFileID),
		nullableTimeValue(before.ClipEmbeddingErrorFileUpdatedAt),
		photoID, userID,
	)
	if err != nil {
		return fmt.Errorf("restore queued photo row: %w", err)
	}
	return nil
}

func nullableStringValue(v sql.NullString) string {
	if !v.Valid {
		return ""
	}
	return v.String
}

func nullableInt64Value(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func nullableFloat64Value(v sql.NullFloat64) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}

func nullableBoolValue(v sql.NullBool) any {
	if !v.Valid {
		return nil
	}
	return v.Bool
}

func nullableTimeValue(v sql.NullTime) any {
	if !v.Valid {
		return nil
	}
	return v.Time
}

func containsString(values []string, needle string) bool {
	return slices.Contains(values, needle)
}
