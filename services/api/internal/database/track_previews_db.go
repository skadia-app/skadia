package database

import (
	"context"
	"fmt"
	"math"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetTrackPreviews returns paginated, user-scoped activity metadata, tags, lead photo,
// and privacy-safe bounding boxes for a batch of activity IDs in up to 4 indexed queries.
func (db *DB) GetTrackPreviews(ctx context.Context, userID string, activityIDs []string, limit, offset int) (*model.TrackPreviewsResponse, error) {
	items := make([]model.TrackPreviewItem, 0)
	if len(activityIDs) == 0 {
		return &model.TrackPreviewsResponse{
			Items: items,
			Total: 0,
		}, nil
	}

	if limit <= 0 {
		limit = 50
	} else if limit > 100 {
		limit = 100
	}
	offset = max(offset, 0)

	displayTitleSQL := ActivityDisplayTitleSQL("a")
	rows, err := db.Pool.Query(ctx, `
		SELECT
			a.id::text, a.title, NULLIF(`+displayTitleSQL+`, ''), a.title_auto,
			COALESCE(a.title_is_manual, false), a.started_at, a.timezone,
			a.sport_type, a.sub_type, COALESCE(a.is_electric, false),
			a.start_city, a.end_city, a.start_state, a.start_country,
			a.distance_m, a.elevation_gain_m, a.moving_time_s, a.timer_time_s, a.elapsed_time_s,
			a.avg_speed_ms, a.avg_heart_rate, a.avg_power_w,
			COUNT(*) OVER() AS total_count
		FROM activities a
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		ORDER BY a.started_at DESC, a.id DESC
		LIMIT $3 OFFSET $4
	`, userID, activityIDs, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("query track previews: %w", err)
	}
	defer rows.Close()

	var total int
	pageIDs := make([]string, 0)
	indexByID := make(map[string]int)

	for rows.Next() {
		var item model.TrackPreviewItem
		var rowTotal int
		if err := rows.Scan(
			&item.ID, &item.Title, &item.DisplayTitle, &item.TitleAuto,
			&item.TitleIsManual, &item.StartedAt, &item.Timezone,
			&item.SportType, &item.SubType, &item.IsElectric,
			&item.StartCity, &item.EndCity, &item.StartState, &item.StartCountry,
			&item.DistanceM, &item.ElevationGainM, &item.MovingTimeS, &item.TimerTimeS, &item.ElapsedTimeS,
			&item.AvgSpeedMS, &item.AvgHeartRate, &item.AvgPowerW,
			&rowTotal,
		); err != nil {
			return nil, fmt.Errorf("scan track preview: %w", err)
		}
		item.Tags = make([]model.TrackPreviewTag, 0)
		total = rowTotal
		indexByID[item.ID] = len(items)
		pageIDs = append(pageIDs, item.ID)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate track previews: %w", err)
	}

	if len(items) == 0 && offset > 0 {
		if err := db.Pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM activities WHERE user_id = $1 AND id = ANY($2::uuid[])`,
			userID, activityIDs,
		).Scan(&total); err != nil {
			return nil, fmt.Errorf("count track previews: %w", err)
		}
	}

	if len(pageIDs) == 0 {
		return &model.TrackPreviewsResponse{
			Items: items,
			Total: total,
		}, nil
	}

	if err := db.loadTrackPreviewTags(ctx, userID, pageIDs, items, indexByID); err != nil {
		return nil, err
	}
	if err := db.loadTrackPreviewPhotos(ctx, userID, pageIDs, items, indexByID); err != nil {
		return nil, err
	}
	if err := db.loadTrackPreviewBBoxes(ctx, userID, pageIDs, items, indexByID); err != nil {
		return nil, err
	}

	return &model.TrackPreviewsResponse{
		Items: items,
		Total: total,
	}, nil
}

func (db *DB) loadTrackPreviewTags(ctx context.Context, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := db.Pool.Query(ctx, `
		SELECT at.activity_id::text, t.id::text, t.name, t.color
		FROM activity_tags at
		JOIN tags t ON t.id = at.tag_id
		WHERE at.activity_id = ANY($1::uuid[]) AND t.user_id = $2
		ORDER BY t.name ASC
	`, pageIDs, userID)
	if err != nil {
		return fmt.Errorf("query track preview tags: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var activityID string
		var tag model.TrackPreviewTag
		if err := rows.Scan(&activityID, &tag.ID, &tag.Name, &tag.Color); err != nil {
			return fmt.Errorf("scan track preview tag: %w", err)
		}
		if idx, ok := indexByID[activityID]; ok {
			items[idx].Tags = append(items[idx].Tags, tag)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate track preview tags: %w", err)
	}
	return nil
}

func (db *DB) loadTrackPreviewPhotos(ctx context.Context, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := db.Pool.Query(ctx, `
		WITH counts AS (
			SELECT activity_id, COUNT(*)::int AS photo_count
			FROM activity_photos
			WHERE activity_id = ANY($1::uuid[]) AND user_id = $2
			GROUP BY activity_id
		),
		first_media AS (
			SELECT DISTINCT ON (activity_id)
				activity_id, id::text AS photo_id, is_video
			FROM activity_photos
			WHERE activity_id = ANY($1::uuid[]) AND user_id = $2
			ORDER BY activity_id, is_video ASC, COALESCE(taken_at, created_at) ASC, id ASC
		)
		SELECT c.activity_id::text, c.photo_count, f.photo_id, f.is_video
		FROM counts c
		JOIN first_media f ON f.activity_id = c.activity_id
	`, pageIDs, userID)
	if err != nil {
		return fmt.Errorf("query track preview photos: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var activityID, photoID string
		var photoCount int
		var isVideo bool
		if err := rows.Scan(&activityID, &photoCount, &photoID, &isVideo); err != nil {
			return fmt.Errorf("scan track preview photo: %w", err)
		}
		if idx, ok := indexByID[activityID]; ok {
			items[idx].PhotoCount = photoCount
			items[idx].FirstPhoto = &model.TrackPreviewPhoto{
				ID:         photoID,
				IsVideo:    isVideo,
				ThumbURL:   "/photos/" + photoID + "/thumb",
				PreviewURL: "/photos/" + photoID + "/preview",
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate track preview photos: %w", err)
	}
	return nil
}

func (db *DB) loadTrackPreviewBBoxes(ctx context.Context, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := db.Pool.Query(ctx, `
		SELECT activity_id::text,
		       ST_XMin(ext), ST_YMin(ext), ST_XMax(ext), ST_YMax(ext)
		FROM (
			SELECT activity_id, ST_Extent(geom) AS ext
			FROM heatmap_lines
			WHERE activity_id = ANY($1::uuid[]) AND user_id = $2
			GROUP BY activity_id
		) s
		WHERE ext IS NOT NULL
	`, pageIDs, userID)
	if err != nil {
		return fmt.Errorf("query track preview bboxes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var activityID string
		var minLng, minLat, maxLng, maxLat float64
		if err := rows.Scan(&activityID, &minLng, &minLat, &maxLng, &maxLat); err != nil {
			return fmt.Errorf("scan track preview bbox: %w", err)
		}
		if !isValidWGS84BBox(minLng, minLat, maxLng, maxLat) {
			continue
		}
		if idx, ok := indexByID[activityID]; ok {
			items[idx].BBox = &[4]float64{minLng, minLat, maxLng, maxLat}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate track preview bboxes: %w", err)
	}
	return nil
}

func isValidWGS84BBox(minLng, minLat, maxLng, maxLat float64) bool {
	for _, v := range [4]float64{minLng, minLat, maxLng, maxLat} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return minLng >= -180 && maxLng <= 180 && minLng <= maxLng &&
		minLat >= -90 && maxLat <= 90 && minLat <= maxLat
}
