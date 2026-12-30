package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// RecordingPreview describes one recording in either a case or a group.
type RecordingPreview struct {
	model.ActivityPreview
	SourceDevice        *string `json:"source_device,omitempty"`
	Source              *string `json:"source,omitempty"`
	RecordingDeviceName *string `json:"recording_device_name,omitempty"`
	OriginalFileFormat  *string `json:"original_file_format,omitempty"`
	IsPrimary           bool    `json:"is_primary"`
	IsFused             bool    `json:"is_fused"`
	FusionSourceCount   int     `json:"fusion_source_count"`
}

// Only the intersection of the owner's groups and activities is visible,
// including when computing the order, number of pairs and primary ID.
const ownedRecordingMembersSQL = `
	SELECT g.id AS group_id, a.id AS activity_id, a.started_at,
	       a.id IS NOT DISTINCT FROM g.primary_activity_id AS is_primary
	FROM recording_groups g
	JOIN recording_group_members m ON m.group_id = g.id
	JOIN activities a ON a.id = m.activity_id AND a.user_id = g.user_id
	WHERE g.user_id = $1`

// A group and an activity can have the same UUID.
type recordingSide struct {
	id    string
	group bool
}

const recordingPreviewPixels = 800

// The stored simplified line has a tolerance of 0.0001 degrees. On short
// tracks that can span many pixels, so simplify from the full geometry.
var recordingLineSQL = `COALESCE(
	CASE WHEN ` + trackPixelSQL("t.bbox", recordingPreviewPixels) + ` >= 0.0001 THEN t.track_simplified END,
	t.track_full, t.track_simplified)`

// Use the comparison's source view. Collect the lines in time order without
// drawing a link between legs. A single line keeps the usual preview shape.
var recordingPreviewsSQL = `
	WITH selected AS (
		SELECT group_id, activity_id, is_primary
		FROM (` + ownedRecordingMembersSQL + `) members WHERE group_id = ANY($2::uuid[])
		UNION ALL
		SELECT NULL, id, false FROM activities WHERE user_id = $1 AND id = ANY($3::uuid[])
	)
	SELECT ` + activityPreviewSQL("tracks.line", recordingPreviewPixels, 7) + `,
	       a.source_device, a.source, ` + deviceNameSelect + `, a.original_file_format,
	       s.is_primary, EXISTS (
	           SELECT FROM activity_fusion_memberships f
	           WHERE f.user_id = a.user_id AND f.merged_id = a.id
	       ), ` + fusionSourceCountSQL + `, s.group_id
	FROM selected s
	JOIN activities a ON a.id = s.activity_id AND a.user_id = $1
	` + deviceNameJoin + ` AND rd.user_id = a.user_id
	CROSS JOIN LATERAL (
		SELECT CASE WHEN ST_NumGeometries(lines) = 1 THEN ST_GeometryN(lines, 1) ELSE lines END AS line
		FROM (
			SELECT ST_Collect(` + recordingLineSQL + ` ORDER BY r.source_started_at, r.source_id) AS lines
			FROM public.skadia_activity_recording_sources r
			JOIN activities source ON source.id = r.source_id AND source.user_id = r.user_id AND source.has_gps
			JOIN activity_tracks t ON t.activity_id = source.id
			WHERE r.root_id = a.id AND r.user_id = a.user_id
		) parts
	) tracks
	ORDER BY s.is_primary DESC, a.started_at, a.id`

func recordingPreviews(ctx context.Context, tx pgx.Tx, userID string, groups, singles []string) (map[recordingSide][]RecordingPreview, error) {
	rows, err := tx.Query(ctx, recordingPreviewsSQL, userID, groups, singles)
	if err != nil {
		return nil, fmt.Errorf("load recording previews: %w", err)
	}
	defer rows.Close()
	result := make(map[recordingSide][]RecordingPreview)
	for rows.Next() {
		var p RecordingPreview
		var groupID *string
		dest := append(activityPreviewDest(&p.ActivityPreview), &p.SourceDevice, &p.Source,
			&p.RecordingDeviceName, &p.OriginalFileFormat, &p.IsPrimary, &p.IsFused, &p.FusionSourceCount, &groupID)
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan recording preview: %w", err)
		}
		side := recordingSide{id: p.ID}
		if groupID != nil {
			side = recordingSide{id: *groupID, group: true}
		}
		result[side] = append(result[side], p)
	}
	return result, rows.Err()
}
