package database

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// UnreferencedFileIDs filters owned file IDs against their live references.
// Originals are matched by their owner, other files by replaced_by.
func UnreferencedFileIDs(ctx context.Context, q Querier, userID string, fileIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT f.id::text FROM user_files f
		WHERE f.user_id = $1 AND f.id = ANY($2::uuid[])
		AND NOT EXISTS (SELECT 1 FROM activities a WHERE a.file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM activities a WHERE a.sidecar_file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM activity_photos p WHERE p.file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM route_photos p WHERE p.file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM gear_documents d WHERE d.file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.cover_file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM custom_map_markers m WHERE m.image_file_id = f.id)
		AND NOT EXISTS (SELECT 1 FROM file_attachments a WHERE a.file_id = f.id)
		AND (f.file_type = 'activity' OR NOT EXISTS (SELECT 1 FROM user_files r WHERE r.replaced_by = f.id))
		ORDER BY f.id`, userID, fileIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// FilesWithoutPhoto leaves out the files that belong to an existing photo: its
// original, earlier versions of it and its previews. The copies registered for
// photoIDs by now count as listed.
func FilesWithoutPhoto(ctx context.Context, q Querier, userID string, fileIDs, photoIDs []string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT f.id::text FROM user_files f
		WHERE f.user_id = $1
		AND (f.id = ANY($2::uuid[]) OR f.parent_type = 'photo' AND f.parent_id = ANY($3::uuid[]))
		AND NOT EXISTS (SELECT 1 FROM activity_photos p
			WHERE f.parent_type = 'photo' AND p.id = f.parent_id AND p.user_id = f.user_id)
		ORDER BY f.id`, userID, fileIDs, photoIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
