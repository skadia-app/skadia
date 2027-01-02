package shadowfs

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// copyParentType marks a file as a smaller copy of the stored file its parent
// ID names.
const copyParentType = "file"

// ImageCopy describes a JPEG copy of a stored image that fits within edge
// pixels. It belongs to the file it was made from, not to the photo or document
// that uses this file, and is deleted together with it. So a file that replaces
// another one never shows copies of the old picture.
func ImageCopy(userID, sourceID string, edge int, data []byte) FileEntry {
	return FileEntry{
		UserID: userID, FileType: "thumb", ContentType: "image/jpeg",
		FileName: imageCopyName(edge), SizeBytes: int64(len(data)),
		ParentType: new(copyParentType), ParentID: new(sourceID),
		DistinctUpload: true,
	}
}

func imageCopyName(edge int) string { return "copy_" + strconv.Itoa(edge) + ".jpg" }

// FindImageCopy returns the ID of the copy that ImageCopy describes, or "" if
// there is none.
func FindImageCopy(ctx context.Context, q database.Querier, userID, sourceID string, edge int) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT id::text FROM user_files
		WHERE user_id = $1 AND parent_type = $2 AND parent_id = $3 AND file_name = $4 AND status = 'active'
		ORDER BY created_at DESC, id LIMIT 1`,
		userID, copyParentType, sourceID, imageCopyName(edge)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// deleteCopies removes the smaller copies of a file whose record is gone, and
// reports whether some may be left. Whoever stores a copy checks afterwards
// that the record of its file still exists, so none is missed in between.
func (u *UnifiedShadowFS) deleteCopies(ctx context.Context, userID, fileID string) (pending bool) {
	// The record is gone. A request that ends now must not leave the copies.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	ids, err := copyIDs(ctx, u.pool, userID, fileID)
	if err != nil {
		slog.Warn("shadowfs: list copies of deleted file failed", "file_id", fileID, "reason", importdiag.LogReason(err))
		return true
	}
	for _, id := range ids {
		incomplete, err := u.deleteWithCleanup(ctx, userID, id, false)
		if err != nil {
			slog.Warn("shadowfs: delete copy of deleted file failed", "file_id", id, "reason", importdiag.LogReason(err))
		}
		pending = pending || incomplete || err != nil
	}
	return pending
}

func copyIDs(ctx context.Context, q database.Querier, userID, fileID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM user_files
		WHERE user_id = $1 AND parent_type = $2 AND parent_id = $3`, userID, copyParentType, fileID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// deleteCopies removes the smaller copies of a file whose record the job removed.
func (j *ReconcileJob) deleteCopies(ctx context.Context, userID, fileID string) error {
	ids, err := copyIDs(ctx, j.pool, userID, fileID)
	for _, id := range ids {
		file, deleteErr := deleteFileRow(ctx, j.pool, userID, id)
		if deleteErr == nil {
			switch {
			case file.backend == "local" && j.local != nil:
				deleteErr = j.local.Delete(ctx, file.storagePath, nil)
			case file.backend == "s3" && j.s3 != nil:
				deleteErr = j.s3.Delete(ctx, file.storagePath, &BackendOpts{Bucket: j.bucketFn(file.fileType)})
			}
		}
		err = errors.Join(err, deleteErr)
	}
	return err
}
