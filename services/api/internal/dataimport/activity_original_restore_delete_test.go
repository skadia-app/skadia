package dataimport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestAccountRestoreRecordsOriginalOwners(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}

	sourceID := createTagRestoreTestUser(t, pool)
	targetID := createTagRestoreTestUser(t, pool)
	otherID := createTagRestoreTestUser(t, pool)
	mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, sourceID))
	mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, targetID))
	mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, otherID))

	sourceDir := t.TempDir()
	sourceFS := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(sourceDir), nil, "local", sourceDir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")

	actID := uuid.NewString()
	start := time.Date(2026, 6, 20, 8, 0, 0, 0, time.UTC)
	payload1 := []byte("synthetic-export-original-v1-" + uuid.NewString())
	payload2 := []byte("synthetic-export-original-v2-" + uuid.NewString())
	h1 := sha256.Sum256(payload1)
	h2 := sha256.Sum256(payload2)
	hash1, hash2 := hex.EncodeToString(h1[:]), hex.EncodeToString(h2[:])

	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash, original_file_format, original_filename)
		VALUES ($1, $2, 'cycling', $3, $4, $5, 'fit', 'ride-v2.fit')`,
		actID, sourceID, start, start.Add(time.Hour), hash2); err != nil {
		t.Fatalf("insert source activity: %v", err)
	}

	// Another account holding a file with the same hash stays untouched.
	otherActID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, file_hash)
		VALUES ($1, $2, 'cycling', $3, $4, $5)`,
		otherActID, otherID, start, start.Add(time.Hour), hash2); err != nil {
		t.Fatalf("insert other account activity: %v", err)
	}
	otherFile, err := sourceFS.Put(ctx, shadowfs.FileEntry{
		UserID: otherID, FileType: "activity", ContentType: "application/octet-stream",
		FileName: "other.fit", SizeBytes: int64(len(payload2)), FileHash: hash2,
		Tags: map[string]string{"year": "2026", "month": "06", "day": "20", "time": "0802", "sport": "cycling", "format": "fit"},
	}, bytes.NewReader(payload2))
	mustRestoreNoError(t, err)
	mustRestoreNoError(t, db.LinkActivityOriginalFile(ctx, otherActID, otherFile.ID, "fit", "other.fit"))

	rec1, err := sourceFS.Put(ctx, shadowfs.FileEntry{
		UserID: sourceID, FileType: "activity", ContentType: "application/octet-stream",
		FileName: "ride-v1.fit", SizeBytes: int64(len(payload1)), FileHash: hash1,
		Tags: map[string]string{"year": "2026", "month": "06", "day": "20", "time": "0800", "sport": "cycling", "format": "fit"},
	}, bytes.NewReader(payload1))
	mustRestoreNoError(t, err)
	mustRestoreNoError(t, db.LinkActivityOriginalFile(ctx, actID, rec1.ID, "fit", "ride-v1.fit"))

	rec2, err := sourceFS.Put(ctx, shadowfs.FileEntry{
		UserID: sourceID, FileType: "activity", ContentType: "application/octet-stream",
		FileName: "ride-v2.fit", SizeBytes: int64(len(payload2)), FileHash: hash2,
		Tags: map[string]string{"year": "2026", "month": "06", "day": "20", "time": "0801", "sport": "cycling", "format": "fit"},
	}, bytes.NewReader(payload2))
	mustRestoreNoError(t, err)
	mustRestoreNoError(t, db.LinkActivityOriginalFile(ctx, actID, rec2.ID, "fit", "ride-v2.fit"))
	mustRestoreNoError(t, sourceFS.Archive(ctx, sourceID, rec1.ID, rec2.ID))

	export, _ := exportRestoreRecordings(t, ctx, db, sourceFS, sourceID, 1<<30, gdprartifacts.ArtifactFormatSingleZIP)
	defer export.Close()

	// Non-empty account is rejected and keeps its existing owner untouched.
	if _, err := (&dataimport.Engine{DB: pool, ShadowFS: sourceFS}).RunImport(ctx, dataimport.ImportInput{
		Source:       export,
		TargetUserID: otherID,
	}); err == nil {
		t.Fatal("RunImport into non-empty account succeeded, want rejection")
	}
	var otherOwner string
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT COALESCE(parent_id::text, '') FROM user_files WHERE id = $1`, otherFile.ID).Scan(&otherOwner))
	if otherOwner != otherActID {
		t.Fatalf("other account file owner = %s, want %s", otherOwner, otherActID)
	}

	targetDir := t.TempDir()
	targetFS := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(targetDir), nil, "local", targetDir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	res, err := (&dataimport.Engine{DB: pool, ShadowFS: targetFS}).RunImport(ctx, dataimport.ImportInput{
		Source:       export,
		TargetUserID: targetID,
	})
	mustRestoreNoError(t, err)
	if res.EntitiesFailed != 0 {
		t.Fatalf("restore failed entities = %d: %+v", res.EntitiesFailed, res.Errors)
	}

	var restoredActID string
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT id::text FROM activities WHERE user_id = $1`, targetID).Scan(&restoredActID))

	var ownedCount int
	mustRestoreNoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'activity' AND parent_type = 'activity' AND parent_id = $2`,
		targetID, restoredActID).Scan(&ownedCount))
	if ownedCount != 2 {
		t.Fatalf("restored owned original files = %d, want 2", ownedCount)
	}

	h := &handler.Handler{DB: db, ShadowFS: targetFS}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+restoredActID, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", restoredActID)
	req = req.WithContext(context.WithValue(context.WithValue(ctx, chi.RouteCtxKey, route), middleware.UserIDKey, targetID))
	rr := httptest.NewRecorder()
	h.DeleteActivity(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete restored activity status=%d body=%s", rr.Code, rr.Body.String())
	}

	var remainingRows int
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, targetID).Scan(&remainingRows))
	if remainingRows != 0 {
		t.Errorf("remaining target user_files rows = %d, want 0", remainingRows)
	}
	physicalFiles := 0
	mustRestoreNoError(t, filepath.WalkDir(targetDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			physicalFiles++
		}
		return nil
	}))
	if physicalFiles != 0 {
		t.Errorf("remaining target physical files = %d, want 0", physicalFiles)
	}
}

func TestAccountRestoreRecordsOwnersFromReplacedByAndSkipsPhotoReplacedBy(t *testing.T) {
	pool := openTagRestoreTestPool(t)
	ctx := t.Context()
	db := &database.DB{Pool: pool}

	targetID := createTagRestoreTestUser(t, pool)
	mustRestoreNoError(t, automation.EnsureSystemArtifacts(ctx, db, targetID))

	oldUserID := uuid.NewString()
	oldActID := uuid.NewString()
	oldPhotoID := uuid.NewString()
	oldFile1 := uuid.NewString()
	oldFile2 := uuid.NewString()
	oldPhotoArchived := uuid.NewString()
	oldPhotoCurrent := uuid.NewString()

	blob1 := []byte("synthetic-restore-orig-v1")
	blob2 := []byte("synthetic-restore-orig-v2")
	photoBlob1 := []byte("synthetic-restore-photo-v1")
	photoBlob2 := []byte("synthetic-restore-photo-v2")
	sha := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	hash1, hash2 := sha(blob1), sha(blob2)
	photoHash1, photoHash2 := sha(photoBlob1), sha(photoBlob2)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	writeJSON := func(name string, v any) {
		w, err := zw.Create(name)
		mustRestoreNoError(t, err)
		mustRestoreNoError(t, json.NewEncoder(w).Encode(v))
	}
	writeRaw := func(name string, data []byte) {
		w, err := zw.Create(name)
		mustRestoreNoError(t, err)
		_, err = w.Write(data)
		mustRestoreNoError(t, err)
	}

	writeJSON("manifest.json", map[string]any{
		"format_version":   1,
		"skadia_version":   "test",
		"schema_migration": 561,
		"user_id":          oldUserID,
		"exported_at":      time.Now().UTC().Format(time.RFC3339),
	})
	writeJSON("data/profile.json", map[string]any{"id": oldUserID})
	writeJSON("data/columns.json", map[string][]string{
		"activities":      {"id", "user_id", "sport_type", "started_at", "ended_at", "file_id", "file_hash"},
		"activity_photos": {"id", "user_id", "activity_id", "file_id", "original_filename", "content_type", "file_size_bytes"},
	})
	writeJSON("data/user_files.json", []map[string]any{
		{
			"id": oldFile1, "user_id": oldUserID, "storage_backend": "s3",
			"storage_path": oldUserID + "/activities/v1.fit", "file_type": "activity",
			"content_type": "application/octet-stream", "file_name": "v1.fit",
			"size_bytes": len(blob1), "file_hash": hash1,
			"parent_type": nil, "parent_id": nil, "has_sidecar": false,
			"status": "archived", "replaced_by": oldFile2,
		},
		{
			"id": oldFile2, "user_id": oldUserID, "storage_backend": "s3",
			"storage_path": oldUserID + "/activities/v2.fit", "file_type": "activity",
			"content_type": "application/octet-stream", "file_name": "v2.fit",
			"size_bytes": len(blob2), "file_hash": hash2,
			"parent_type": nil, "parent_id": nil, "has_sidecar": false,
			"status": "archived", "replaced_by": oldFile1,
		},
		{
			"id": oldPhotoArchived, "user_id": oldUserID, "storage_backend": "s3",
			"storage_path": oldUserID + "/media/p1.jpg", "file_type": "media",
			"content_type": "image/jpeg", "file_name": "p1.jpg",
			"size_bytes": len(photoBlob1), "file_hash": photoHash1,
			"parent_type": "activity", "parent_id": oldActID, "has_sidecar": false,
			"status": "archived", "replaced_by": oldPhotoCurrent,
		},
		{
			"id": oldPhotoCurrent, "user_id": oldUserID, "storage_backend": "s3",
			"storage_path": oldUserID + "/media/p2.jpg", "file_type": "media",
			"content_type": "image/jpeg", "file_name": "p2.jpg",
			"size_bytes": len(photoBlob2), "file_hash": photoHash2,
			"parent_type": "activity", "parent_id": oldActID, "has_sidecar": false,
			"status": "active", "replaced_by": nil,
		},
	})
	writeJSON("data/activities.json", []map[string]any{
		{
			"id": oldActID, "user_id": oldUserID, "sport_type": "cycling",
			"started_at": "2026-06-20T08:00:00Z", "ended_at": "2026-06-20T09:00:00Z",
			"file_id": oldFile2, "file_hash": hash2,
		},
	})
	writeJSON("data/activity_photos.json", []map[string]any{
		{
			"id": oldPhotoID, "user_id": oldUserID, "activity_id": oldActID,
			"file_id": oldPhotoCurrent, "original_filename": "p2.jpg",
			"content_type": "image/jpeg", "file_size_bytes": len(photoBlob2),
		},
	})
	for _, item := range []struct {
		id, fileType, name, status string
		blob                       []byte
	}{
		{oldFile1, "activity", "v1.fit", "archived", blob1},
		{oldFile2, "activity", "v2.fit", "archived", blob2},
		{oldPhotoArchived, "media", "p1.jpg", "archived", photoBlob1},
		{oldPhotoCurrent, "media", "p2.jpg", "active", photoBlob2},
	} {
		p, err := shadowfs.ExportAttachmentPath(item.id, item.fileType, item.name, item.status)
		mustRestoreNoError(t, err)
		writeRaw(p, item.blob)
	}
	mustRestoreNoError(t, zw.Close())

	zipPath := filepath.Join(t.TempDir(), "export.zip")
	mustRestoreNoError(t, os.WriteFile(zipPath, zipBuf.Bytes(), 0o600))
	src, err := dataimport.NewZipSource(zipPath)
	mustRestoreNoError(t, err)
	defer src.Close()

	targetDir := t.TempDir()
	targetFS := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(targetDir), nil, "local", targetDir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	res, err := (&dataimport.Engine{DB: pool, ShadowFS: targetFS}).RunImport(ctx, dataimport.ImportInput{
		Source:       src,
		TargetUserID: targetID,
	})
	mustRestoreNoError(t, err)
	if res.EntitiesFailed != 0 {
		t.Fatalf("restore failed entities = %d: %+v", res.EntitiesFailed, res.Errors)
	}

	var restoredActID, linkedFileID, currentPhotoFileID string
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT id::text, file_id::text FROM activities WHERE user_id = $1`, targetID).Scan(&restoredActID, &linkedFileID))
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT file_id::text FROM activity_photos WHERE user_id = $1`, targetID).Scan(&currentPhotoFileID))

	// Linked activity original is active with replaced_by cleared; both originals belong to restoredActID.
	var status string
	var replacedBy *string
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT status, replaced_by::text FROM user_files WHERE id = $1`, linkedFileID).Scan(&status, &replacedBy))
	if status != "active" || replacedBy != nil {
		t.Fatalf("linked restored file: status=%q replaced_by=%v, want active / nil", status, replacedBy)
	}
	var ownedOriginals int
	mustRestoreNoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'activity' AND parent_type = 'activity' AND parent_id = $2`,
		targetID, restoredActID).Scan(&ownedOriginals))
	if ownedOriginals != 2 {
		t.Fatalf("owned original files after restore = %d, want 2", ownedOriginals)
	}

	// Non-original files (photos) do not restore replaced_by.
	var photoReplacedByCount int
	mustRestoreNoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM user_files
		WHERE user_id = $1 AND file_type = 'media' AND replaced_by IS NOT NULL`, targetID).Scan(&photoReplacedByCount))
	if photoReplacedByCount != 0 {
		t.Fatalf("media files with replaced_by = %d, want 0", photoReplacedByCount)
	}

	// Deleting the restored activity deletes both originals and the current photo.
	h := &handler.Handler{DB: db, ShadowFS: targetFS}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/activities/"+restoredActID, nil)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", restoredActID)
	req = req.WithContext(context.WithValue(context.WithValue(ctx, chi.RouteCtxKey, route), middleware.UserIDKey, targetID))
	rr := httptest.NewRecorder()
	h.DeleteActivity(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete restored activity status=%d body=%s", rr.Code, rr.Body.String())
	}

	var remainingOriginals int
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_files WHERE user_id = $1 AND file_type = 'activity'`, targetID).Scan(&remainingOriginals))
	if remainingOriginals != 0 {
		t.Errorf("remaining activity originals = %d, want 0", remainingOriginals)
	}
	var currentPhotoExists bool
	mustRestoreNoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1)`, currentPhotoFileID).Scan(&currentPhotoExists))
	if currentPhotoExists {
		t.Errorf("current photo file still exists after activity deletion; archived photo must not retain it")
	}
}
