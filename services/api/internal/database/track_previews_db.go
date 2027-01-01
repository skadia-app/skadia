package database

import (
	"context"
	"fmt"
	"math"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// trackPreviewItemsSQL lists the items for the user's tracks named by the
// parameters $1 (user) and $2 (activity ids): activity_id represents the
// activities in track_ids. A recording of a group, or a leg of one, is
// represented by the primary recording, so recordings of the same trip are one
// item.
const trackPreviewItemsSQL = `
	SELECT selected.activity_id, array_agg(selected.track_id::text ORDER BY selected.track_id) AS track_ids
	FROM (
		SELECT track.id AS track_id,
		       COALESCE((
		           SELECT rg.primary_activity_id
		           FROM recording_group_members m
		           JOIN recording_groups rg ON rg.id = m.group_id AND rg.user_id = track.user_id
		           WHERE m.activity_id IN (track.id, track.parent_id)
		           ORDER BY m.activity_id = track.id DESC
		           LIMIT 1
		       ), track.id) AS activity_id
		FROM activities track
		WHERE track.user_id = $1 AND track.id = ANY($2::uuid[])
	) selected
	GROUP BY selected.activity_id`

// GetTrackPreviews returns paginated, user-scoped activity metadata, tags, lead photo,
// and bounding boxes of the owner's full map lines for the tracks of a batch of activity IDs in up to 4
// indexed queries, plus one for each addition the request asks for. A recording
// group is one item, whichever of its members are named.
func (db *DB) GetTrackPreviews(ctx context.Context, userID string, req model.TrackPreviewsRequest) (*model.TrackPreviewsResponse, error) {
	activityIDs, limit, offset := req.ActivityIDs, req.Limit, req.Offset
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

	rows, err := db.Pool.Query(ctx, `
		SELECT `+activitySummarySQL("a")+`,
			item.track_ids,
			COUNT(*) OVER() AS total_count
		FROM (`+trackPreviewItemsSQL+`) item
		JOIN activities a ON a.id = item.activity_id AND a.user_id = $1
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
		if err := rows.Scan(append(activitySummaryDest(&item.ActivitySummary), &item.TrackIDs, &rowTotal)...); err != nil {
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
			`SELECT COUNT(*) FROM (`+trackPreviewItemsSQL+`) item`,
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

	if err := loadTrackPreviewTags(ctx, db.Pool, userID, pageIDs, items, indexByID); err != nil {
		return nil, err
	}
	if err := loadTrackPreviewPhotos(ctx, db.Pool, userID, pageIDs, items, indexByID); err != nil {
		return nil, err
	}
	if err := db.loadTrackPreviewBBoxes(ctx, userID, items); err != nil {
		return nil, err
	}
	if err := loadTrackPreviewAdditions(ctx, db.Pool, userID, req, pageIDs, items, indexByID); err != nil {
		return nil, err
	}

	return &model.TrackPreviewsResponse{
		Items: items,
		Total: total,
	}, nil
}

func loadTrackPreviewTags(ctx context.Context, q Querier, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := q.Query(ctx, `
		SELECT at.activity_id::text, t.id::text, t.name, t.color
		FROM activity_tags at
		JOIN tags t ON t.id = at.tag_id
		WHERE at.activity_id = ANY($1::uuid[]) AND t.user_id = $2
		ORDER BY t.name ASC, t.id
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

func loadTrackPreviewPhotos(ctx context.Context, q Querier, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := q.Query(ctx, `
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

// trackPreviewPixels is the size of the pictures that track_geojson is for, on
// screens with two or three pixels per point.
const trackPreviewPixels = 300

// loadTrackPreviewAdditions loads what the request asks for beyond the usual.
func loadTrackPreviewAdditions(ctx context.Context, q Querier, userID string, req model.TrackPreviewsRequest, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	if req.IncludeLine {
		if err := loadTrackPreviewLines(ctx, q, userID, pageIDs, items, indexByID); err != nil {
			return err
		}
	}
	if req.IncludeNet {
		return loadTrackPreviewNet(ctx, q, userID, pageIDs, items, indexByID)
	}
	return nil
}

func loadTrackPreviewLines(ctx context.Context, q Querier, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, `+trackPreviewSQL("tracks.line", trackPreviewPixels, 5)+`
		FROM activities a
		`+trackWithLegsSQL(trackPreviewPixels, outdoorTrackSQL)+`
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[]) AND tracks.line IS NOT NULL
	`, userID, pageIDs)
	if err != nil {
		return fmt.Errorf("query track preview lines: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var line *string
		if err := rows.Scan(&id, &line); err != nil {
			return fmt.Errorf("scan track preview line: %w", err)
		}
		if index, ok := indexByID[id]; ok {
			items[index].TrackGeoJSON = line
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate track preview lines: %w", err)
	}
	return nil
}

// withoutLiftsSQL lists the columns of a model.WithoutLifts for activity a after
// ActivityNetJoinSQL, in the order of withoutLiftsDest.
const withoutLiftsSQL = `net.net_distance_m, net.net_elevation_gain_m, net.net_elevation_loss_m,
		(net.net_distance_m < a.distance_m) IS TRUE, (net.net_elevation_gain_m < a.elevation_gain_m) IS TRUE,
		(net.net_elevation_loss_m < a.elevation_loss_m) IS TRUE,
		(net.net_distance_m < a.distance_m OR net.net_elevation_gain_m < a.elevation_gain_m OR net.net_elevation_loss_m < a.elevation_loss_m) IS TRUE`

func withoutLiftsDest(n *model.WithoutLifts) []any {
	return []any{&n.DistanceM, &n.ElevationGainM, &n.ElevationLossM, &n.LiftsDeducted.Distance, &n.LiftsDeducted.Ascent, &n.LiftsDeducted.Descent, &n.Deducted}
}

func loadTrackPreviewNet(ctx context.Context, q Querier, userID string, pageIDs []string, items []model.TrackPreviewItem, indexByID map[string]int) error {
	rows, err := q.Query(ctx, `
		SELECT a.id::text, `+withoutLiftsSQL+`
		FROM activities a `+ActivityNetJoinSQL()+`
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
	`, userID, pageIDs)
	if err != nil {
		return fmt.Errorf("query track preview values without lifts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		net := &model.WithoutLifts{}
		if err := rows.Scan(append([]any{&id}, withoutLiftsDest(net)...)...); err != nil {
			return fmt.Errorf("scan track preview values without lifts: %w", err)
		}
		if index, ok := indexByID[id]; ok {
			items[index].WithoutLifts = net
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate track preview values without lifts: %w", err)
	}
	return nil
}

// loadTrackPreviewBBoxes sets the extent of the tracks each item represents.
func (db *DB) loadTrackPreviewBBoxes(ctx context.Context, userID string, items []model.TrackPreviewItem) error {
	var trackIDs []string
	var itemIndexes []int
	for i, item := range items {
		for _, id := range item.TrackIDs {
			trackIDs = append(trackIDs, id)
			itemIndexes = append(itemIndexes, i)
		}
	}
	rows, err := db.Pool.Query(ctx, `
		SELECT item_index,
		       ST_XMin(ext), ST_YMin(ext), ST_XMax(ext), ST_YMax(ext)
		FROM (
			SELECT track.item_index, ST_Extent(lines.geom) AS ext
			FROM unnest($1::uuid[], $2::int[]) AS track(id, item_index)
			JOIN heatmap_lines lines ON lines.activity_id = track.id AND lines.user_id = $3
			GROUP BY track.item_index
		) s
		WHERE ext IS NOT NULL
	`, trackIDs, itemIndexes, userID)
	if err != nil {
		return fmt.Errorf("query track preview bboxes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var index int
		var minLng, minLat, maxLng, maxLat float64
		if err := rows.Scan(&index, &minLng, &minLat, &maxLng, &maxLat); err != nil {
			return fmt.Errorf("scan track preview bbox: %w", err)
		}
		if !isValidWGS84BBox(minLng, minLat, maxLng, maxLat) {
			continue
		}
		items[index].BBox = &[4]float64{minLng, minLat, maxLng, maxLat}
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
