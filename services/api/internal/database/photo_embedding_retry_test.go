package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestRetryPhotoEmbeddingsScopesActiveSourcesAndAccounts(t *testing.T) {
	ctx := context.Background()
	db, user := photoImportTitleTestDB(t)
	_, peer := photoImportTitleTestDB(t)
	active, unmarked := "", ""
	for i, owner := range []string{user, user, peer, user} {
		file, photo := uuid.NewString(), uuid.NewString()
		status := "active"
		if i == 1 {
			status = "archived"
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO user_files(id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes,status) VALUES($1,$2,'media','local',$3,'image/jpeg','synthetic.jpg',4,$4)`, file, owner, "synthetic/"+file, status); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_photos(id,user_id,file_id,original_filename,content_type,file_size_bytes,clip_embedding_error,clip_embedding_error_file_id,clip_embedding_error_file_updated_at) SELECT $1,$2,id,'synthetic.jpg','image/jpeg',4,'embedding_failed',id,updated_at FROM user_files WHERE id=$3`, photo, owner, file); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			active = photo
		}
		if i == 3 {
			unmarked = photo
			if _, err := db.Pool.Exec(ctx, `UPDATE activity_photos SET clip_embedding_error=NULL,
				clip_embedding_error_file_id=NULL, clip_embedding_error_file_updated_at=NULL WHERE id=$1`, photo); err != nil {
				t.Fatal(err)
			}
		}
	}
	var unmarkedVersion string
	if err := db.Pool.QueryRow(ctx, `SELECT xmin::text FROM activity_photos WHERE id=$1`, unmarked).Scan(&unmarkedVersion); err != nil {
		t.Fatal(err)
	}
	photos, err := db.RetryPhotosWithoutEmbedding(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(photos) != 2 {
		t.Fatalf("retry bindings=%+v", photos)
	}
	retried := make(map[string]bool)
	for _, photo := range photos {
		retried[photo.ID] = photo.FileID != nil
	}
	if !retried[active] || !retried[unmarked] {
		t.Fatalf("expected marked and unmarked runnable photos, got %v", retried)
	}
	var version string
	if err := db.Pool.QueryRow(ctx, `SELECT xmin::text FROM activity_photos WHERE id=$1`, unmarked).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != unmarkedVersion {
		t.Fatal("retry rewrote an already runnable photo")
	}
	var remaining int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activity_photos WHERE user_id=ANY($1::uuid[]) AND clip_embedding_error IS NOT NULL`, []string{user, peer}).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 {
		t.Fatalf("cleared inactive/other-account state: remaining=%d", remaining)
	}
}

func TestClaimedPhotosSkipBackfills(t *testing.T) {
	db, user := photoImportTitleTestDB(t)
	file, photo := uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `INSERT INTO user_files(id,user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes,parent_type,parent_id)
  VALUES($1,$2,'media','local',$3,'image/jpeg','synthetic.jpg',4,'photo',$4)`, file, user, "synthetic/"+file, photo); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO activity_photos(id,user_id,file_id,original_filename,content_type,file_size_bytes)
  VALUES($1,$2,$3,'synthetic.jpg','image/jpeg',4)`, photo, user, file); err != nil {
		t.Fatal(err)
	}
	for _, claimed := range []bool{false, true} {
		if claimed {
			if _, err := db.Pool.Exec(ctx, `UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1`, user); err != nil {
				t.Fatal(err)
			}
		}
		photos, err := db.RetryPhotosWithoutEmbedding(ctx, user)
		if err != nil || (len(photos) == 0) != claimed {
			t.Fatalf("claimed=%t photos=%d error=%v", claimed, len(photos), err)
		}
		rows, err := db.PhotosWithoutThumb(ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, row := range rows {
			if row.FileID == file {
				found = true
			}
		}
		if found == claimed {
			t.Fatalf("claimed=%t thumbnail source=%t", claimed, found)
		}
	}
}
