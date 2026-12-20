package importer

import (
	"context"
	"testing"
)

func TestPhotoEmbeddingFailureSurvivesQueuedMutationSnapshot(t *testing.T) {
	ctx := context.Background()
	svc, pool, user, activity := newPhotoServiceStorageFixture(t)
	created, err := svc.ProcessPhoto(ctx, user, activity, encodeJPEGImage(t, photoPatternImage(60, 60), 90), PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos ap SET clip_embedding_error='embedding_failed',clip_embedding_error_file_id=uf.id,clip_embedding_error_file_updated_at=uf.updated_at FROM user_files uf WHERE ap.id=$1 AND ap.user_id=$2 AND uf.id=ap.file_id`, created.PhotoID, user); err != nil {
		t.Fatal(err)
	}
	snap, err := svc.snapshotQueuedPhotoMutationState(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	before := snap.photos[created.PhotoID]
	if !before.ClipEmbeddingError.Valid || !before.ClipEmbeddingErrorFileUpdatedAt.Valid {
		t.Fatal("snapshot omitted terminal state")
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_photos SET clip_embedding_error=NULL,clip_embedding_error_file_id=NULL,clip_embedding_error_file_updated_at=NULL WHERE id=$1`, created.PhotoID); err != nil {
		t.Fatal(err)
	}
	if err := svc.restoreActivityPhotoSnapshot(ctx, user, created.PhotoID, before); err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := pool.QueryRow(ctx, `SELECT clip_embedding_error='embedding_failed' AND clip_embedding_error_file_id=$2::uuid AND clip_embedding_error_file_updated_at=$3 FROM activity_photos WHERE id=$1`, created.PhotoID, before.ClipEmbeddingErrorFileID.String, before.ClipEmbeddingErrorFileUpdatedAt.Time).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if !same {
		t.Fatal("snapshot did not restore exact source revision")
	}
}
