package database

import (
	"context"
	"fmt"
)

// Photos an import no longer asks about, by the SHA-256 of the file. This only
// keeps them out of the import queue: uploading a photo or an import that finds
// its activity still adds it.

// ignoreQueuedPhoto remembers the photo of a pending question. It must run
// before the question is changed. It does nothing for other items and for old
// questions whose photo is unknown. The lock on the question keeps a photo that
// was just assigned from being remembered.
func ignoreQueuedPhoto(ctx context.Context, q Querier, id, userID string) error {
	if _, err := q.Exec(ctx, `
		INSERT INTO import_ignored_photos (user_id, file_hash)
		SELECT photo.user_id, photo.hash
		FROM (
			SELECT q.user_id, `+photoQuestionHashSQL+` AS hash
			FROM import_queue q
			WHERE q.id = $1 AND q.user_id = $2 AND q.status = 'pending' AND q.queue_type = ANY($3)
			FOR UPDATE OF q
		) photo
		WHERE photo.hash IS NOT NULL
		ON CONFLICT DO NOTHING`, id, userID, PhotoQueueTypes); err != nil {
		return fmt.Errorf("ignore queued photo: %w", err)
	}
	return nil
}

// IgnoreImportPhoto keeps imports from queueing the photo again.
func (db *DB) IgnoreImportPhoto(ctx context.Context, userID, hash string) error {
	_, err := db.Pool.Exec(ctx, `
		INSERT INTO import_ignored_photos (user_id, file_hash) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, userID, hash)
	return err
}

// CountIgnoredImportPhotos returns how many photos imports do not queue only
// because they are ignored. Photos on an activity are not counted.
func (db *DB) CountIgnoredImportPhotos(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Pool.QueryRow(ctx, `
		SELECT count(*) FROM import_ignored_photos i WHERE i.user_id = $1
		  AND NOT EXISTS (SELECT 1 FROM activity_photos p
		    WHERE p.user_id = i.user_id AND p.file_hash = i.file_hash AND p.activity_id IS NOT NULL)`, userID).Scan(&count)
	return count, err
}

// ClearIgnoredImportPhotos lets imports queue all photos of the user again.
func (db *DB) ClearIgnoredImportPhotos(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM import_ignored_photos WHERE user_id = $1`, userID)
	return err
}
