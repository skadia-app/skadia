package importer

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// newStrictPhotoService returns a service whose connections require an account,
// a context for the account of the photos, and the owner's pool for seeding and
// reading results.
func newStrictPhotoService(t *testing.T, target string) (context.Context, *Service, *pgxpool.Pool, string, string) {
	t.Helper()
	_, setup, userID, activityID := newPhotoServiceStorageFixture(t)
	pool, accounts := strict.Open(t)
	dir := t.TempDir()
	backend := shadowfs.NewLocalBackend(dir)
	local, s3 := shadowfs.StorageBackend(backend), shadowfs.StorageBackend(nil)
	if target == "s3" {
		local, s3 = nil, backend
	}
	svc := NewService(&database.DB{Pool: pool, Accounts: accounts},
		shadowfs.NewUnifiedShadowFS(pool, local, s3, target, dir, shadowfs.NewSchemaRenderer(), nil, 0, "originals", "", "originals"), nil)
	t.Cleanup(svc.Close)
	return dbaccount.As(t.Context(), userID), svc, setup, userID, activityID
}

func setPhotoPreviewSize(t *testing.T, pool *pgxpool.Pool, userID, size string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO user_enrichment_settings (user_id, photo_preview_size) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET photo_preview_size = EXCLUDED.photo_preview_size`, userID, size); err != nil {
		t.Fatalf("set preview size: %v", err)
	}
}

// activePhotoCopies returns the IDs of all active copies of one kind.
func activePhotoCopies(t *testing.T, pool *pgxpool.Pool, photoID string, kind PhotoRendition) []string {
	t.Helper()
	var ids []string
	if err := pool.QueryRow(context.Background(), `
		SELECT COALESCE(array_agg(id::text), '{}') FROM user_files
		WHERE parent_type = 'photo' AND parent_id = $1 AND file_type = $2 AND status = 'active'`,
		photoID, string(kind)).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestPhotoReplacementWithoutPreviewRetiresOldOne(t *testing.T) {
	ctx, svc, pool, userID, activityID := newStrictPhotoService(t, "local")
	setPhotoPhashThreshold(t, pool, userID, 64)
	meta := PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"}
	created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(2600, 2600), 90), meta)
	if err != nil || created.Status != "created" {
		t.Fatalf("create: %+v, %v", created, err)
	}
	oldPreview := activePhotoDerivedFileID(t, pool, userID, created.PhotoID, "preview")

	setPhotoPreviewSize(t, pool, userID, "original")
	replaced, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(2800, 2800), 90), meta)
	if err != nil || replaced.Status != "replaced" {
		t.Fatalf("replace: %+v, %v", replaced, err)
	}
	if left := activePhotoCopies(t, pool, created.PhotoID, PhotoPreview); len(left) != 0 {
		t.Fatalf("the preview of the replaced photo is still shown: %v", left)
	}
	assertUserFileStatus(t, pool, userID, oldPreview, "archived", photoFileID(t, pool, created.PhotoID))
}
