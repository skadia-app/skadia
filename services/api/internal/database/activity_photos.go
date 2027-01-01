package database

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (db *DB) InsertActivityPhoto(ctx context.Context, p model.ActivityPhoto) (model.ActivityPhoto, error) {
	var out model.ActivityPhoto
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO activity_photos
			(user_id, activity_id, file_id,
			 original_filename, content_type, file_size_bytes, file_hash,
			 taken_at, lat, lng, location_source,
			 is_video, duration_s, video_width, video_height,
			 phash, width, height)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		RETURNING id, user_id, activity_id, file_id,
		          original_filename, content_type, file_size_bytes, file_hash,
		          taken_at, lat, lng, location_source, created_at,
		          is_video, duration_s, video_width, video_height,
		          phash, width, height
	`, p.UserID, p.ActivityID, p.FileID,
		p.OriginalFilename, p.ContentType, p.FileSizeBytes, p.FileHash,
		p.TakenAt, p.Lat, p.Lng, p.LocationSource,
		p.IsVideo, p.DurationS, p.VideoWidth, p.VideoHeight,
		p.PHash, p.Width, p.Height,
	).Scan(&out.ID, &out.UserID, &out.ActivityID, &out.FileID,
		&out.OriginalFilename, &out.ContentType, &out.FileSizeBytes, &out.FileHash,
		&out.TakenAt, &out.Lat, &out.Lng, &out.LocationSource, &out.CreatedAt,
		&out.IsVideo, &out.DurationS, &out.VideoWidth, &out.VideoHeight,
		&out.PHash, &out.Width, &out.Height)
	return out, err
}

func (db *DB) ListActivityPhotos(ctx context.Context, activityID, userID string) ([]model.ActivityPhoto, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, user_id, activity_id,
		       original_filename, content_type, file_size_bytes, file_hash,
		       taken_at, lat, lng, location_source, created_at,
		       is_video, duration_s, video_width, video_height
		FROM activity_photos
		WHERE activity_id = $1 AND user_id = $2
		ORDER BY COALESCE(taken_at, created_at)
	`, activityID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	photos := make([]model.ActivityPhoto, 0)
	for rows.Next() {
		var p model.ActivityPhoto
		if err := rows.Scan(&p.ID, &p.UserID, &p.ActivityID,
			&p.OriginalFilename, &p.ContentType, &p.FileSizeBytes, &p.FileHash,
			&p.TakenAt, &p.Lat, &p.Lng, &p.LocationSource, &p.CreatedAt,
			&p.IsVideo, &p.DurationS, &p.VideoWidth, &p.VideoHeight); err != nil {
			return nil, err
		}
		photos = append(photos, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return photos, nil
}

func (db *DB) GetActivityPhoto(ctx context.Context, id, userID string) (model.ActivityPhoto, error) {
	var p model.ActivityPhoto
	var fileID string
	err := db.Pool.QueryRow(ctx, `
		SELECT id, user_id, activity_id, COALESCE(file_id::text, ''),
		       original_filename, content_type, file_size_bytes, file_hash,
		       taken_at, lat, lng, location_source, created_at,
		       is_video, duration_s, video_width, video_height
		FROM activity_photos WHERE id = $1 AND user_id = $2
	`, id, userID).Scan(&p.ID, &p.UserID, &p.ActivityID, &fileID,
		&p.OriginalFilename, &p.ContentType, &p.FileSizeBytes, &p.FileHash,
		&p.TakenAt, &p.Lat, &p.Lng, &p.LocationSource, &p.CreatedAt,
		&p.IsVideo, &p.DurationS, &p.VideoWidth, &p.VideoHeight)
	if fileID != "" {
		p.FileID = &fileID
	}
	return p, err
}

func (db *DB) UpdateActivityPhotoLocation(ctx context.Context, id, userID string, lat, lng *float64, takenAt *time.Time, locationSource string) (model.ActivityPhoto, error) {
	var p model.ActivityPhoto
	err := db.Pool.QueryRow(ctx, `
		UPDATE activity_photos
		SET lat = $3, lng = $4, taken_at = COALESCE($5, taken_at), location_source = $6
		WHERE id = $1 AND user_id = $2
		RETURNING id, user_id, activity_id,
		          original_filename, content_type, file_size_bytes, file_hash,
		          taken_at, lat, lng, location_source, created_at,
		          is_video, duration_s, video_width, video_height
	`, id, userID, lat, lng, takenAt, locationSource,
	).Scan(&p.ID, &p.UserID, &p.ActivityID,
		&p.OriginalFilename, &p.ContentType, &p.FileSizeBytes, &p.FileHash,
		&p.TakenAt, &p.Lat, &p.Lng, &p.LocationSource, &p.CreatedAt,
		&p.IsVideo, &p.DurationS, &p.VideoWidth, &p.VideoHeight)
	return p, err
}

// MoveImportedPhotoToLeg moves a photo that an earlier import attached to a
// multisport recording or, by its time, to one of its legs, to the leg the
// service lists it for. A photo that got there in another way stays: one
// uploaded under another name, and one the user assigned in the import queue.
func (db *DB) MoveImportedPhotoToLeg(ctx context.Context, userID, photoID, legID, filename string) (moved bool, err error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activity_photos p SET activity_id = leg.id
		FROM activities leg JOIN activities recording ON recording.id = leg.parent_id AND recording.user_id = leg.user_id
			JOIN activities holder ON holder.user_id = leg.user_id AND recording.id IN (holder.id, holder.parent_id) AND holder.id <> leg.id
		WHERE p.user_id = $1 AND p.id = $2 AND leg.user_id = $1 AND leg.id = $3
			AND recording.sport_type = 'multisport' AND recording.file_hash IS NOT NULL
			AND p.activity_id = holder.id AND p.source_activity_id IS NULL AND p.original_filename = $4
			AND NOT EXISTS (
				SELECT 1 FROM import_queue q
				WHERE q.user_id = $1 AND q.queue_type = ANY($5) AND q.status = 'resolved' AND q.original_filename = $4)`,
		userID, photoID, legID, filename, PhotoQueueTypes)
	if err != nil {
		return false, fmt.Errorf("move photo to leg: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// activityPhotoReturnTie lists the equally close holders of a photo, each with
// the hidden recording it would remember as the photo's origin, if any.
type activityPhotoReturnTie struct {
	PhotoID   string
	HolderIDs []string
	OriginIDs []*string
}

// returnActivityPhotosTx hands the photos of activities that are about to be
// deleted to the recordings that remain of them: the legs of a multisport
// activity or the sources of a merged one. A photo goes back to the recording
// it came from. One added to the whole goes to the recording closest to the
// time it was taken. Among equally close ones the primary of their group comes
// first, then the earliest. If the recording a photo came from is deleted too,
// the photo goes to what remains of that recording in the same way, or else to
// what remains of the activity it is on. Photos are deleted with their activity
// only when nothing remains of it.
//
// A recording that is still merged into another result is not shown itself, so
// that result gets the photo. A photo with a known origin remembers the
// recording it was given to. If the result hides several that fit, the photo
// keeps no origin, so that its time decides once that result is removed.
//
// restoredSourceIDs are the sources of deletedIDs[0] whose links have already
// been removed. Equal-time candidates for photos whose origin does not remain
// are retained so the final group primary can decide after the deletion.
func returnActivityPhotosTx(ctx context.Context, tx pgx.Tx, userID string, deletedIDs, restoredSourceIDs []string) ([]activityPhotoReturnTie, error) {
	if len(deletedIDs) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE link AS (
			SELECT whole.id AS whole_id, part.id FROM unnest($2::uuid[]) whole(id), `+activityPartsSQL("whole.id")+` part
			UNION SELECT ($2::uuid[])[1], unnest($3::uuid[])
		), part AS (
			SELECT whole_id, id FROM link
			UNION SELECT part.whole_id, link.id FROM part JOIN link ON link.whole_id = part.id
		), shown AS (
			SELECT recording.id AS part_id, recording.id FROM (
				SELECT id FROM part
				UNION SELECT source_activity_id FROM activity_photos WHERE user_id = $1 AND activity_id = ANY($2::uuid[])
			) recording WHERE recording.id <> ALL($2::uuid[])
			UNION SELECT shown.part_id, m.merged_id FROM shown JOIN activity_fusion_memberships m ON m.source_id = shown.id
			WHERE m.user_id = $1 AND m.merged_id <> ALL($2::uuid[])
		), holder AS (
			SELECT shown.part_id, a.id, a.started_at, a.is_group_secondary,
				COALESCE(a.ended_at, a.started_at + make_interval(secs => COALESCE(a.elapsed_time_s, 0))) AS ended_at
			FROM shown JOIN activities a ON a.id = shown.id
			WHERE a.user_id = $1 AND NOT EXISTS (SELECT FROM activity_fusion_memberships m
				WHERE m.user_id = $1 AND m.source_id = a.id AND m.merged_id <> ALL($2::uuid[]))
			FOR KEY SHARE OF a
		), lead AS (
			SELECT part.whole_id, fn_recording_group_pick_primary(array_agg(DISTINCT holder.id)) AS id
			FROM part JOIN holder ON holder.part_id = part.id
			JOIN recording_group_members member ON member.activity_id = holder.id
			GROUP BY part.whole_id
		), photo AS (
			SELECT id, activity_id, source_activity_id, taken_at,
				(source_activity_id <> ALL($2::uuid[])) IS TRUE AS origin_remains
			FROM activity_photos WHERE user_id = $1 AND activity_id = ANY($2::uuid[])
		), choice AS (
			SELECT id AS photo_id, NULL::uuid AS whole_id, source_activity_id AS part_id FROM photo WHERE origin_remains
			UNION ALL
			SELECT photo.id, part.whole_id, part.id FROM photo
			JOIN part ON part.whole_id IN (photo.source_activity_id, photo.activity_id)
			WHERE NOT photo.origin_remains
		), candidate AS (
			SELECT DISTINCT ON (p.id, c.whole_id, h.id) p.id AS photo_id, c.whole_id, h.id AS activity_id,
				CASE WHEN p.source_activity_id IS NOT NULL AND COUNT(*) OVER (PARTITION BY p.id, c.whole_id, h.id) = 1
					THEN NULLIF(c.part_id, h.id) END AS origin_id,
				(c.whole_id <> COALESCE(p.source_activity_id, p.activity_id)) IS TRUE AS is_fallback,
				GREATEST(h.started_at - p.taken_at, p.taken_at - h.ended_at, interval '0') AS distance,
				h.is_group_secondary, (h.id = lead.id) IS TRUE AS is_lead, h.started_at
			FROM photo p JOIN choice c ON c.photo_id = p.id
			JOIN holder h ON h.part_id = c.part_id
			LEFT JOIN lead ON lead.whole_id = c.whole_id
			ORDER BY p.id, c.whole_id, h.id
		), target AS (
			SELECT DISTINCT ON (photo_id) photo_id, whole_id, activity_id, origin_id, distance FROM candidate
			ORDER BY photo_id, is_fallback, distance, is_group_secondary, is_lead DESC, started_at, activity_id
		), moved AS (
			UPDATE activity_photos p
			SET activity_id = target.activity_id, source_activity_id = target.origin_id
			FROM target WHERE p.id = target.photo_id
			RETURNING p.id
		)
		SELECT c.photo_id::text, array_agg(c.activity_id::text ORDER BY c.activity_id), array_agg(c.origin_id::text ORDER BY c.activity_id)
		FROM candidate c JOIN target t ON t.photo_id = c.photo_id AND t.whole_id = c.whole_id AND t.distance = c.distance
		JOIN moved ON moved.id = c.photo_id
		GROUP BY c.photo_id HAVING COUNT(*) > 1`,
		userID, deletedIDs, restoredSourceIDs)
	if err != nil {
		return nil, fmt.Errorf("return photos to the remaining recordings: %w", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowToStructByPos[activityPhotoReturnTie])
	if err != nil {
		return nil, fmt.Errorf("collect equal-time photo holders: %w", err)
	}
	return ties, nil
}

// retargetActivityPhotoTiesTx resolves only the equal-time choices captured
// before deletion. The group triggers have now selected the primary using the
// surviving fusion topology; an origin that remains and the distance rule
// were already resolved and never enter this second choice.
func retargetActivityPhotoTiesTx(ctx context.Context, tx pgx.Tx, userID string, ties []activityPhotoReturnTie) error {
	if len(ties) == 0 {
		return nil
	}
	var photoIDs, holderIDs []string
	var originIDs []*string
	for _, tie := range ties {
		for i, holderID := range tie.HolderIDs {
			photoIDs = append(photoIDs, tie.PhotoID)
			holderIDs = append(holderIDs, holderID)
			originIDs = append(originIDs, tie.OriginIDs[i])
		}
	}
	if _, err := tx.Exec(ctx, `WITH target AS (
			SELECT DISTINCT ON (p.id) p.id AS photo_id, a.id AS activity_id, c.origin_id
			FROM unnest($2::uuid[], $3::uuid[], $4::uuid[]) c(photo_id, holder_id, origin_id)
			JOIN activity_photos p ON p.id = c.photo_id
			JOIN activities a ON a.id = c.holder_id
			LEFT JOIN recording_group_members m ON m.activity_id = a.id
			LEFT JOIN recording_groups g ON g.id = m.group_id
			WHERE p.user_id = $1 AND a.user_id = $1
			ORDER BY p.id, a.is_group_secondary, (g.primary_activity_id = a.id) IS TRUE DESC, a.started_at, a.id
		)
		UPDATE activity_photos p SET activity_id = target.activity_id, source_activity_id = target.origin_id
		FROM target WHERE p.id = target.photo_id AND p.activity_id IS DISTINCT FROM target.activity_id`,
		userID, photoIDs, holderIDs, originIDs); err != nil {
		return fmt.Errorf("retarget equal-time photos: %w", err)
	}
	return nil
}

func (db *DB) DeleteActivityPhoto(ctx context.Context, id, userID string) (fileID string, err error) {
	err = db.Pool.QueryRow(ctx,
		`DELETE FROM activity_photos WHERE id = $1 AND user_id = $2
		 RETURNING COALESCE(file_id::text, '')`,
		id, userID,
	).Scan(&fileID)
	return
}

// ListAllUserPhotos returns all photos for a user (used by recompute-previews job).
func (db *DB) ListAllUserPhotos(ctx context.Context, userID string) ([]model.ActivityPhoto, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, user_id, activity_id, file_id,
		       original_filename, content_type, file_size_bytes, file_hash,
		       taken_at, lat, lng, location_source, created_at,
		       is_video, duration_s, video_width, video_height
		FROM activity_photos WHERE user_id = $1
		ORDER BY created_at
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	photos := make([]model.ActivityPhoto, 0)
	for rows.Next() {
		var p model.ActivityPhoto
		if err := rows.Scan(&p.ID, &p.UserID, &p.ActivityID, &p.FileID,
			&p.OriginalFilename, &p.ContentType, &p.FileSizeBytes, &p.FileHash,
			&p.TakenAt, &p.Lat, &p.Lng, &p.LocationSource, &p.CreatedAt,
			&p.IsVideo, &p.DurationS, &p.VideoWidth, &p.VideoHeight); err != nil {
			return nil, err
		}
		photos = append(photos, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return photos, nil
}

// RetryPhotosWithoutEmbedding clears terminal failures for the account's active,
// enabled, unembedded sources and returns the photo/file bindings to requeue.
func (db *DB) RetryPhotosWithoutEmbedding(ctx context.Context, userID string) ([]model.ActivityPhoto, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH runnable AS MATERIALIZED (
			SELECT ap.id, ap.file_id, ap.created_at
			FROM activity_photos ap JOIN user_files uf
				ON uf.id = ap.file_id AND uf.user_id = ap.user_id AND `+ActiveFileSQL+`
			WHERE ap.user_id = $1 AND ap.clip_embedding IS NULL
				AND COALESCE((SELECT enable_photo_clip_embedding FROM user_enrichment_settings WHERE user_id = $1), true)
		), cleared AS (
			UPDATE activity_photos ap SET clip_embedding_error = NULL,
				clip_embedding_error_file_id = NULL, clip_embedding_error_file_updated_at = NULL
			FROM runnable r
			WHERE ap.id = r.id AND ap.user_id = $1 AND ap.file_id = r.file_id
				AND ap.clip_embedding IS NULL AND ap.clip_embedding_error IS NOT NULL
		)
		SELECT id, file_id::text FROM runnable ORDER BY created_at, id
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	photos := make([]model.ActivityPhoto, 0)
	for rows.Next() {
		var p model.ActivityPhoto
		var fileID string
		if err := rows.Scan(&p.ID, &fileID); err != nil {
			return nil, err
		}
		if fileID != "" {
			p.FileID = &fileID
		}
		photos = append(photos, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return photos, nil
}

// ActivityPhotoSizesAmong returns only stored sizes present in this scan's
// eligible candidates. No account-wide hash list is loaded into memory.
func (db *DB) ActivityPhotoSizesAmong(ctx context.Context, userID string, sizes []int64) (map[int64]struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	found := make(map[int64]struct{})
	if len(sizes) == 0 {
		return found, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT DISTINCT file_size_bytes FROM activity_photos
   WHERE user_id = $1 AND file_size_bytes = ANY($2::bigint[]) AND file_hash IS NOT NULL`, userID, sizes)
	if err != nil {
		return nil, fmt.Errorf("list candidate photo sizes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var size int64
		if err := rows.Scan(&size); err != nil {
			return nil, fmt.Errorf("scan photo size: %w", err)
		}
		found[size] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list candidate photo sizes: %w", err)
	}
	return found, nil
}

// ActivityPhotoExistsBySizeAndHash checks an exact user-owned file match.
func (db *DB) ActivityPhotoExistsBySizeAndHash(ctx context.Context, userID string, size int64, hash string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_photos
  WHERE user_id=$1 AND file_size_bytes=$2 AND file_hash=$3)`, userID, size, hash).Scan(&exists)
	return exists, err
}

// PhotoNeedsNoQuestion reports whether the user has the photo on an activity,
// is still to choose one for it in the import queue or is not to be asked
// about it again.
func (db *DB) PhotoNeedsNoQuestion(ctx context.Context, userID string, size int64, hash string) (bool, error) {
	var known bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM activity_photos
  WHERE user_id=$1 AND file_size_bytes=$2 AND file_hash=$3 AND activity_id IS NOT NULL)
 OR EXISTS(SELECT 1 FROM import_queue q
  JOIN user_files f ON f.user_id=q.user_id AND f.id::text=q.metadata->>'file_store_id'
  WHERE q.user_id=$1 AND q.queue_type='image_no_match' AND q.status='pending'
    AND f.size_bytes=$2 AND f.file_hash=$3)
 OR EXISTS(SELECT 1 FROM import_ignored_photos WHERE user_id=$1 AND file_hash=$3)`, userID, size, hash).Scan(&known)
	return known, err
}

// PhotoFeedRow ist ein internes Scan-Ziel für ListPhotoFeed.
type PhotoFeedRow struct {
	Photo             model.ActivityPhoto
	ActID             *string
	ActTitle          *string
	ActSportType      *string
	ActSubType        *string
	ActStartedAt      *time.Time
	ActDistanceM      *float64
	ActMovingTimeS    *int
	ActElevationGainM *float64
	ActTrackGeoJSON   *string
	ActLat            *float64
	ActLng            *float64
	ActTimezone       *string
}

// ActivitySummary is the activity the photo belongs to, nil for a loose photo.
func (r PhotoFeedRow) ActivitySummary() *model.PhotoFeedActivitySummary {
	return buildPhotoActivitySummary(r.ActID, r.ActTitle, r.ActSportType, r.ActSubType, r.ActStartedAt, r.ActDistanceM,
		r.ActMovingTimeS, r.ActElevationGainM, r.ActTrackGeoJSON, r.ActLat, r.ActLng, r.ActTimezone)
}

// ListPhotoFeed gibt paginierte Fotos zurück mit zugehörigen Aktivitätsdaten.
// sort: "date" = nach Aktivitätsdatum DESC, "added" = nach created_at DESC.
func (db *DB) ListPhotoFeed(ctx context.Context, userID, sort string, limit, offset int) ([]PhotoFeedRow, int, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	var orderExpr string
	if sort == "added" {
		orderExpr = "ap.created_at DESC"
	} else {
		// Aktivitäts-Fotos (activity_id NOT NULL) zuerst, danach nach Datum DESC.
		// Innerhalb einer Aktivität: nach taken_at sortiert (chronologisch).
		// Verlinkte Fotos ohne Aktivitäts-Match fallen ans Ende (NULLS LAST).
		orderExpr = `
			CASE WHEN ap.activity_id IS NOT NULL AND a.id IS NOT NULL THEN 0 ELSE 1 END,
			COALESCE(a.started_at, ap.taken_at, ap.created_at) DESC,
			ap.activity_id NULLS LAST,
			COALESCE(ap.taken_at, ap.created_at)`
	}

	q := `
		SELECT
			ap.id, ap.activity_id, ap.taken_at, ap.created_at,
			ap.lat, ap.lng, ap.location_source,
			ap.content_type, ap.is_video, ap.duration_s,
			a.id              AS act_id,
			` + activityTitleSQL + ` AS act_title,
			a.sport_type      AS act_sport_type,
			a.sub_type        AS act_sub_type,
			a.started_at      AS act_started_at,
			a.distance_m      AS act_distance_m,
			a.moving_time_s   AS act_moving_time_s,
			a.elevation_gain_m AS act_elevation_gain_m,
			` + trackPreviewSQL("at.track_simplified", 500, 5) + ` AS act_track_geojson,
			a.location_lat    AS act_lat,
			a.location_lng    AS act_lng,
			a.timezone        AS act_timezone
		FROM activity_photos ap
		LEFT JOIN activities a ON ap.activity_id = a.id AND a.user_id = ap.user_id
		LEFT JOIN activity_tracks at ON at.activity_id = a.id
		WHERE ap.user_id = $1
		ORDER BY ` + orderExpr + `
		LIMIT $2 OFFSET $3
	`

	rows, err := db.Pool.Query(ctx, q, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var result []PhotoFeedRow
	for rows.Next() {
		var r PhotoFeedRow
		if err := rows.Scan(
			&r.Photo.ID, &r.Photo.ActivityID, &r.Photo.TakenAt, &r.Photo.CreatedAt,
			&r.Photo.Lat, &r.Photo.Lng, &r.Photo.LocationSource,
			&r.Photo.ContentType, &r.Photo.IsVideo, &r.Photo.DurationS,
			&r.ActID, &r.ActTitle, &r.ActSportType, &r.ActSubType,
			&r.ActStartedAt, &r.ActDistanceM, &r.ActMovingTimeS, &r.ActElevationGainM,
			&r.ActTrackGeoJSON, &r.ActLat, &r.ActLng, &r.ActTimezone,
		); err != nil {
			return nil, 0, err
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var total int
	if err := db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activity_photos WHERE user_id = $1`, userID,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	return result, total, nil
}

// NearestPhotosSQL selects id and similarity of the photos of user $1 whose
// content is closest to the vector $2, at most $3.
const NearestPhotosSQL = `
	SELECT id, 1 - (clip_embedding <=> $2::vector) AS similarity
	FROM activity_photos
	WHERE user_id = $1 AND clip_embedding IS NOT NULL
	ORDER BY clip_embedding <=> $2::vector
	LIMIT $3`

// VectorLiteral writes a vector the way PostgreSQL reads it from a parameter.
func VectorLiteral(vector []float32) string {
	out := []byte{'['}
	for i, v := range vector {
		if i > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendFloat(out, float64(v), 'g', -1, 32)
	}
	return string(append(out, ']'))
}

// SearchPhotos finds a user's photos by content and by activity title. Matches
// by content come first. A nil embedding or an empty titleQuery skips that part.
func (db *DB) SearchPhotos(ctx context.Context, userID string, embedding []float32, titleQuery string, limit int) ([]model.PhotoSearchResult, error) {
	results := []model.PhotoSearchResult{}
	found := []string{}
	activityTitleSQL := ActivityDisplayTitleSQL("a")

	if embedding != nil {
		rows, err := db.Pool.Query(ctx, `
			SELECT
				ap.id, ap.activity_id, ap.taken_at, ap.created_at,
				ap.lat, ap.lng, ap.location_source,
				ap.content_type, ap.is_video, ap.duration_s,
				nearest.similarity,
				a.id,
				`+activityTitleSQL+` AS title,
				a.sport_type, a.sub_type, a.started_at,
				a.distance_m, a.moving_time_s, a.elevation_gain_m,
				NULL::text AS act_track_geojson,
				a.location_lat, a.location_lng, a.timezone
			FROM (`+NearestPhotosSQL+`) nearest
			JOIN activity_photos ap ON ap.id = nearest.id
			LEFT JOIN activities a ON ap.activity_id = a.id AND a.user_id = ap.user_id
			ORDER BY nearest.similarity DESC, ap.id
		`, userID, VectorLiteral(embedding), limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r model.PhotoSearchResult
			if err := scanPhotoSearchResult(rows, &r, &r.Similarity); err != nil {
				return nil, err
			}
			r.MatchType = "clip"
			results = append(results, r)
			found = append(found, r.Photo.ID)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	if titleQuery != "" {
		rows, err := db.Pool.Query(ctx, `
			SELECT
				ap.id, ap.activity_id, ap.taken_at, ap.created_at,
				ap.lat, ap.lng, ap.location_source,
				ap.content_type, ap.is_video, ap.duration_s,
				a.id,
				`+activityTitleSQL+` AS title,
				a.sport_type, a.sub_type, a.started_at,
				a.distance_m, a.moving_time_s, a.elevation_gain_m,
				NULL::text AS act_track_geojson,
				a.location_lat, a.location_lng, a.timezone
			FROM activity_photos ap
			JOIN activities a ON ap.activity_id = a.id AND a.user_id = ap.user_id
			WHERE ap.user_id = $1 AND `+activityTitleSQL+` ILIKE '%' || $2 || '%'
				AND ap.id <> ALL($4::uuid[])
			ORDER BY a.started_at DESC, a.id, COALESCE(ap.taken_at, ap.created_at), ap.id
			LIMIT $3
		`, userID, EscapeLike(titleQuery), limit, found)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var r model.PhotoSearchResult
			if err := scanPhotoSearchResult(rows, &r); err != nil {
				return nil, err
			}
			r.MatchType = "title"
			r.Similarity = 1.0
			results = append(results, r)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	return results, nil
}

// scanPhotoSearchResult reads one row of a photo search. between receives the
// columns that stand between those of the photo and those of its activity.
func scanPhotoSearchResult(rows pgx.Rows, r *model.PhotoSearchResult, between ...any) error {
	var actID, actTitle, actSportType, actSubType, actTrackGeoJSON, actTimezone *string
	var actStartedAt *time.Time
	var actDistM, actElevM, actLat, actLng *float64
	var actMovS *int
	dest := append([]any{
		&r.Photo.ID, &r.Photo.ActivityID, &r.Photo.TakenAt, &r.Photo.CreatedAt,
		&r.Photo.Lat, &r.Photo.Lng, &r.Photo.LocationSource,
		&r.Photo.ContentType, &r.Photo.IsVideo, &r.Photo.DurationS,
	}, between...)
	dest = append(dest,
		&actID, &actTitle, &actSportType, &actSubType, &actStartedAt,
		&actDistM, &actMovS, &actElevM, &actTrackGeoJSON, &actLat, &actLng, &actTimezone,
	)
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	r.Activity = buildPhotoActivitySummary(actID, actTitle, actSportType, actSubType, actStartedAt, actDistM, actMovS, actElevM, actTrackGeoJSON, actLat, actLng, actTimezone)
	return nil
}

func buildPhotoActivitySummary(id, title, sportType, subType *string, startedAt *time.Time, distM *float64, movS *int, elevM *float64, trackGeoJSON *string, lat, lng *float64, timezone *string) *model.PhotoFeedActivitySummary {
	if id == nil {
		return nil
	}
	s := &model.PhotoFeedActivitySummary{
		ID:             *id,
		TrackGeoJSON:   trackGeoJSON,
		Lat:            lat,
		Lng:            lng,
		DistanceM:      distM,
		MovingTimeS:    movS,
		ElevationGainM: elevM,
		Timezone:       timezone,
	}
	if title != nil {
		s.Title = *title
	}
	if sportType != nil {
		s.SportType = *sportType
	}
	if subType != nil {
		s.SubType = *subType
	}
	if startedAt != nil {
		t := startedAt.Format(time.RFC3339)
		s.StartedAt = &t
	}
	return s
}

// PhotoHashRow holds pHash comparison data for a single photo.
type PhotoHashRow struct {
	ID             string
	ActivityID     string
	FileID         string
	PHash          *int64
	Width          *int
	Height         *int
	TakenAt        *time.Time
	Lat            *float64
	Lng            *float64
	LocationSource *string
}

// GetActivityPhotoHashes returns photo IDs and pHashes for an activity (for pHash comparison).
func (db *DB) GetActivityPhotoHashes(ctx context.Context, activityID string) ([]PhotoHashRow, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, COALESCE(activity_id::text, ''), COALESCE(file_id::text, ''), phash, width, height, taken_at, lat, lng, location_source
			 FROM activity_photos
			 WHERE activity_id = $1 AND phash IS NOT NULL`,
		activityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PhotoHashRow
	for rows.Next() {
		var r PhotoHashRow
		if err := rows.Scan(&r.ID, &r.ActivityID, &r.FileID, &r.PHash, &r.Width, &r.Height, &r.TakenAt, &r.Lat, &r.Lng, &r.LocationSource); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// GetUserActivityPhotoHashes returns all pHash-backed activity photos for a user.
func (db *DB) GetUserActivityPhotoHashes(ctx context.Context, userID string) ([]PhotoHashRow, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, COALESCE(activity_id::text, ''), COALESCE(file_id::text, ''), phash, width, height, taken_at, lat, lng, location_source
				 FROM activity_photos
				 WHERE user_id = $1 AND activity_id IS NOT NULL AND phash IS NOT NULL`,
		userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PhotoHashRow
	for rows.Next() {
		var r PhotoHashRow
		if err := rows.Scan(&r.ID, &r.ActivityID, &r.FileID, &r.PHash, &r.Width, &r.Height, &r.TakenAt, &r.Lat, &r.Lng, &r.LocationSource); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// GetActivityPhotoByHash returns the existing user-wide exact duplicate photo, if any.
func (db *DB) GetActivityPhotoByHash(ctx context.Context, userID, hash string) (*PhotoHashRow, error) {
	var r PhotoHashRow
	err := db.Pool.QueryRow(ctx,
		`SELECT id, COALESCE(activity_id::text, ''), COALESCE(file_id::text, ''), phash, width, height, taken_at, lat, lng, location_source
			 FROM activity_photos
			 WHERE user_id = $1 AND file_hash = $2
			 ORDER BY created_at DESC
			 LIMIT 1`,
		userID, hash,
	).Scan(&r.ID, &r.ActivityID, &r.FileID, &r.PHash, &r.Width, &r.Height, &r.TakenAt, &r.Lat, &r.Lng, &r.LocationSource)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return &r, nil
}

// UpdateActivityPhotoPHash updates the pHash for a photo.
func (db *DB) UpdateActivityPhotoPHash(ctx context.Context, photoID string, phash int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE activity_photos SET phash = $1 WHERE id = $2`,
		phash, photoID)
	return err
}

// UpdateActivityPhotoDimensions updates width and height.
func (db *DB) UpdateActivityPhotoDimensions(ctx context.Context, photoID string, width, height int) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE activity_photos SET width = $1, height = $2 WHERE id = $3`,
		width, height, photoID)
	return err
}

// FileBackfillRow identifies a source file and its activity or photo.
type FileBackfillRow struct {
	FileID, ParentID, UserID string
}

const missingThumbnailSQL = `FROM activity_photos ap
		JOIN user_files uf ON uf.id = ap.file_id AND uf.user_id = ap.user_id
		WHERE uf.file_type = 'media'
		  AND ` + ActiveFileSQL + `
		  AND NOT EXISTS (
			SELECT 1 FROM user_files t
			WHERE t.parent_type = 'photo'
			  AND t.parent_id = ap.id
			  AND t.file_type = 'thumb'
			  AND t.status = 'active'
		  )`

// PhotosWithoutThumb selects photos without a thumbnail across all accounts.
// The parent of each row is the photo.
func (db *DB) PhotosWithoutThumb(ctx context.Context) ([]FileBackfillRow, error) {
	return CollectWork[FileBackfillRow](ctx, db.Pool, "SELECT uf.id, ap.id, uf.user_id "+missingThumbnailSQL+" ORDER BY uf.created_at")
}

// ThumbnailPending checks the current registration before reading the image.
func (db *DB) ThumbnailPending(ctx context.Context, row FileBackfillRow) (bool, error) {
	var pending bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 `+missingThumbnailSQL+`
		  AND uf.id=$1 AND ap.id=$2 AND uf.user_id=$3)`, row.FileID, row.ParentID, row.UserID).Scan(&pending)
	return pending, err
}

// BackfillPhotoRow holds data for pHash backfill processing.
type BackfillPhotoRow struct {
	ID               string
	OriginalFilename string
	ContentType      string
	IsVideo          bool
	DurationS        *float64
	Width            *int
	Height           *int
	FileID           string // user_files registry ID (ShadowFS)
}

// PhotosWithoutPHash returns all photo IDs that need pHash or dimension backfill.
func (db *DB) PhotosWithoutPHash(ctx context.Context, userID string) ([]BackfillPhotoRow, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id, original_filename, content_type, is_video, duration_s, width, height, COALESCE(file_id::text, '')
		 FROM activity_photos
		 WHERE user_id = $1 AND (phash IS NULL OR width IS NULL)
		 ORDER BY created_at`,
		userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []BackfillPhotoRow
	for rows.Next() {
		var r BackfillPhotoRow
		if err := rows.Scan(&r.ID, &r.OriginalFilename, &r.ContentType, &r.IsVideo, &r.DurationS, &r.Width, &r.Height, &r.FileID); err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

func (db *DB) ListMapPhotos(ctx context.Context, userID string) ([]model.MapPhotoEntry, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	rows, err := db.Pool.Query(ctx, `
		SELECT ap.id, ap.activity_id,
		       `+activityTitleSQL+` AS activity_title,
		       ap.lat, ap.lng, ap.taken_at
		FROM activity_photos ap
		LEFT JOIN activities a ON a.id = ap.activity_id AND a.user_id = ap.user_id
		WHERE ap.user_id = $1 AND ap.lat IS NOT NULL AND ap.lng IS NOT NULL
		ORDER BY COALESCE(ap.taken_at, ap.created_at) DESC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]model.MapPhotoEntry, 0)
	for rows.Next() {
		var e model.MapPhotoEntry
		if err := rows.Scan(&e.ID, &e.ActivityID, &e.ActivityTitle, &e.Lat, &e.Lng, &e.TakenAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}
