package dataimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type putStreamOnlyDBMockShadowFS struct {
	*dbMockShadowFS
	putCalled       bool
	putStreamCalled bool
}

func (m *putStreamOnlyDBMockShadowFS) Put(context.Context, shadowfs.FileEntry, io.Reader) (shadowfs.FileRecord, error) {
	m.putCalled = true
	return shadowfs.FileRecord{}, fmt.Errorf("legacy Put must not be used for dataimport restore")
}

func (m *putStreamOnlyDBMockShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	m.putStreamCalled = true
	return m.dbMockShadowFS.Put(ctx, entry, data)
}

func TestDataImportRestoreCallsPutStream(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	srcUser := uuid.NewString()
	fileOldID := uuid.NewString()
	content := []byte("restored via streaming")
	hash := sha256.Sum256(content)
	hashHex := hex.EncodeToString(hash[:])

	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "activity",
			"content_type": "application/octet-stream",
			"file_name":    "restore.fit",
			"size_bytes":   len(content),
			"file_hash":    hashHex,
			"status":       "active",
		},
	})
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID: srcUser,
		extraFiles: map[string][]byte{
			"data/user_files.json":       userFilesJSON,
			"files/activity/restore.fit": content,
		},
	})
	src := openZipSource(t, zipPath)
	fs := &putStreamOnlyDBMockShadowFS{dbMockShadowFS: newDBMockShadowFS(pool)}
	eng := &Engine{DB: pool, ShadowFS: fs, Config: EngineConfig{}}

	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if fs.putCalled {
		t.Fatal("dataimport restore called legacy Put")
	}
	if !fs.putStreamCalled {
		t.Fatal("dataimport restore did not call PutStream")
	}
	if result.FilesImported != 1 {
		t.Fatalf("FilesImported = %d, want 1; warnings=%v", result.FilesImported, result.Warnings)
	}
}

// TestShadowFSIDRemap verifies that after importing an activity with a file,
// activities.file_id points to an existing user_files row (created by ShadowFS.Put)
// and NOT to the old export UUID.
func TestShadowFSIDRemap(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	fileOldID := uuid.New().String()
	now := time.Now().UTC()

	// user_files.json entry for the file.
	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "original",
			"content_type": "application/octet-stream",
			"file_name":    "activity.fit",
			"size_bytes":   5,
			"status":       "active",
		},
	})
	// Actual file content inside files/original/activity.fit.
	fileContent := []byte("hello")

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "file_id"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Shadow Activity",
				"sport_type": "cycling",
				"started_at": now.Format(time.RFC3339),
				"file_id":    fileOldID,
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json":        userFilesJSON,
			"files/original/activity.fit": fileContent,
		},
	})
	src := openZipSource(t, zipPath)

	// Use a DB-aware mock so user_files rows satisfy FK constraints.
	eng := &Engine{
		DB:       pool,
		ShadowFS: newDBMockShadowFS(pool),
		Config:   EngineConfig{},
	}
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// activities.file_id must NOT be nil and must not be the old export UUID.
	var gotFileID *string
	if err := pool.QueryRow(context.Background(),
		"SELECT file_id FROM activities WHERE user_id = $1 AND title = 'Shadow Activity'",
		userID,
	).Scan(&gotFileID); err != nil {
		t.Fatalf("select file_id: %v", err)
	}
	if gotFileID == nil {
		t.Fatal("activities.file_id is NULL — ShadowFS Put was not called or IDMap not updated")
	}
	if *gotFileID == fileOldID {
		t.Errorf("file_id is still the old export UUID %q — IDMap remap did not happen", fileOldID)
	}

	// The file_id must point to an existing user_files row.
	var exists bool
	if err := pool.QueryRow(context.Background(),
		"SELECT EXISTS(SELECT 1 FROM user_files WHERE id = $1 AND user_id = $2)",
		*gotFileID, userID,
	).Scan(&exists); err != nil {
		t.Fatalf("check user_files: %v", err)
	}
	if !exists {
		t.Errorf("activities.file_id %q does not reference an existing user_files row", *gotFileID)
	}
}

func TestFileRestoreTagsActivityFileFromExportedActivity(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	fileOldID := uuid.New().String()
	now := time.Date(2024, 3, 15, 14, 30, 0, 0, time.UTC)

	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "activity",
			"content_type": "application/octet-stream",
			"file_name":    "legacy.fit",
			"size_bytes":   4,
			"status":       "active",
		},
	})

	fs := newDBMockShadowFS(pool)
	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {
				"id", "user_id", "title", "sport_type", "sub_type", "started_at", "file_id",
				"original_file_format", "source", "start_city", "start_country", "distance_m", "elapsed_time_s", "elevation_gain_m",
			},
		},
		activities: []map[string]any{
			{
				"id":                   actOldID,
				"user_id":              srcUser,
				"title":                "Forest Ride",
				"sport_type":           "mountain_biking",
				"started_at":           now.Format(time.RFC3339),
				"file_id":              fileOldID,
				"original_file_format": "fit",
				"source":               "strava",
				"start_city":           "Beispielstadt West",
				"start_country":        "DE",
				"distance_m":           12345.0,
				"elapsed_time_s":       5432,
				"elevation_gain_m":     321.0,
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json":      userFilesJSON,
			"files/activity/legacy.fit": []byte("data"),
		},
	})
	src := openZipSource(t, zipPath)

	eng := &Engine{DB: pool, ShadowFS: fs, Config: EngineConfig{}}
	_, err := eng.RunImport(context.Background(), ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	entry, ok := fs.entryByFileName("legacy.fit")
	if !ok {
		t.Fatal("restored activity file was not passed to ShadowFS")
	}
	if entry.Tags["sport"] != "cycling" || entry.Tags["subCategory"] != "mountain" {
		t.Fatalf("activity tags = %#v, want canonical cycling/mountain", entry.Tags)
	}
	if entry.Tags["title"] != "Forest Ride" || entry.Tags["city"] != "Beispielstadt West" || entry.Tags["country"] != "DE" {
		t.Fatalf("activity metadata tags = %#v", entry.Tags)
	}
	if entry.Tags["source"] != "strava" {
		t.Fatalf("activity source tag = %#v, want strava", entry.Tags)
	}
	for key, want := range map[string]string{
		"year":        "2024",
		"month":       "03",
		"day":         "15",
		"time":        "1430",
		"distance_km": "12.3",
		"duration_h":  "0001-30",
		"elevation_m": "321",
	} {
		if entry.Tags[key] != want {
			t.Fatalf("activity tag %s = %q, want %q in %#v", key, entry.Tags[key], want, entry.Tags)
		}
	}
}

func TestFileRestoreWithoutActivityRowDoesNotWriteRawTaxonomyTags(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	fileOldID := uuid.New().String()
	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "activity",
			"content_type": "application/octet-stream",
			"file_name":    "orphan.fit",
			"size_bytes":   4,
			"status":       "active",
		},
	})

	fs := newDBMockShadowFS(pool)
	zipPath := buildExportZip(t, zipBuildOpts{
		extraFiles: map[string][]byte{
			"data/user_files.json":      userFilesJSON,
			"files/activity/orphan.fit": []byte("data"),
		},
	})
	src := openZipSource(t, zipPath)

	eng := &Engine{DB: pool, ShadowFS: fs, Config: EngineConfig{}}
	_, err := eng.RunImport(context.Background(), ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	entry, ok := fs.entryByFileName("orphan.fit")
	if !ok {
		t.Fatal("orphan activity file was not passed to ShadowFS")
	}
	if _, ok := entry.Tags["sport"]; ok {
		t.Fatalf("orphan activity file should not receive synthetic sport tag: %#v", entry.Tags)
	}
	if entry.Tags["format"] != "fit" {
		t.Fatalf("orphan activity file format tag = %#v, want fit only", entry.Tags)
	}
}

func TestFileAttachmentMissingEntityDoesNotCreatePhantomMapping(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	srcUser := uuid.New().String()
	fileOldID := uuid.New().String()
	missingEntityID := uuid.New().String()
	content := []byte("attachment payload")
	sum := sha256.Sum256(content)

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"user_files":       {"id", "user_id", "file_type", "storage_backend", "storage_key", "file_hash", "size_bytes", "status"},
			"file_attachments": {"id", "file_id", "user_id", "entity_type", "entity_id"},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           fileOldID,
					"user_id":      srcUser,
					"file_type":    "original",
					"content_type": "application/octet-stream",
					"file_name":    "original.bin",
					"file_hash":    hex.EncodeToString(sum[:]),
					"size_bytes":   len(content),
					"status":       "active",
				},
			}),
			"files/original/original.bin": content,
			"data/file_attachments.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":          uuid.New().String(),
					"file_id":     fileOldID,
					"user_id":     srcUser,
					"entity_type": "activities",
					"entity_id":   missingEntityID,
				},
			}),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: newDBMockShadowFS(pool),
		Config:   EngineConfig{},
	}
	if _, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM file_attachments WHERE user_id = $1",
		userID,
	).Scan(&count); err != nil {
		t.Fatalf("count file_attachments: %v", err)
	}
	if count != 0 {
		t.Fatalf("file attachment with missing polymorphic entity should be skipped, got %d row(s)", count)
	}
}

// ---------------------------------------------------------------------------
// Test: TestPhase0MissingFileBlob (regression case)
// ---------------------------------------------------------------------------

// TestPhase0MissingFileBlob verifies that when a file is listed in
// user_files.json but the actual blob is missing from the ZIP, importFileByID
// logs a warning and returns nil (non-fatal). The activity referencing this
// file should end up with file_id = NULL.
func TestPhase0MissingFileBlob(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	missingFileID := uuid.New().String()
	actID := uuid.New().String()
	srcUser := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"activities": {"id", "user_id", "sport_type", "started_at", "title", "file_id"},
		},
		activities: []map[string]any{
			{
				"id":         actID,
				"user_id":    srcUser,
				"sport_type": "running",
				"started_at": "2026-01-01T10:00:00Z",
				"title":      "No File",
				"file_id":    missingFileID,
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           missingFileID,
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "missing.fit",
					"size_bytes":   1000,
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			// NOTE: No "files/original/missing.fit" blob!
		},
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport should succeed despite missing blob: %v", err)
	}

	// File blob is missing -> importFileByID returns nil (logs warning), no IDMap entry.
	// Activity's file_id should be NULL (GetIfExists returns false).
	var fileID *string
	err = pool.QueryRow(ctx,
		"SELECT file_id FROM activities WHERE user_id = $1 LIMIT 1", userID,
	).Scan(&fileID)
	if err != nil {
		t.Fatalf("query activity: %v", err)
	}
	if fileID != nil {
		t.Errorf("activity file_id should be NULL when file blob is missing, got %q", *fileID)
	}
	_ = result
}

func TestDataImportLegacyPhysicalAttachmentsVerifyOriginalHash(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		mismatched   bool
	}{
		{"active", "active", false}, {"archived", "archived", false}, {"mismatched_hash", "active", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := testDB(t)
			target := createTestUser(t, pool)
			sourceID, fileID := uuid.NewString(), uuid.NewString()
			body := []byte("legacy physical original")
			sum := sha256.Sum256(body)
			hash := hex.EncodeToString(sum[:])
			if tc.mismatched {
				sum = sha256.Sum256([]byte("different original"))
				hash = hex.EncodeToString(sum[:])
			}
			relative := "activities/2026/physical.fit"
			if tc.status == "archived" {
				relative = "activities/2026/_archive/physical_v1.fit"
			}
			rec := userFileRecord{ID: fileID, UserID: sourceID, StorageBackend: "local", StoragePath: sourceID + "/" + relative, FileType: "activity", FileName: "display.fit", FileHash: &hash, SizeBytes: int64(len(body)), Status: tc.status, HasSidecar: true}
			path := buildExportZip(t, zipBuildOpts{sourceUserID: sourceID, extraFiles: map[string][]byte{
				"data/user_files.json": mustMarshalJSON(t, []userFileRecord{rec}), "files/" + relative: body, "files/" + relative + ".meta": []byte(`{"legacy":true}`),
			}})
			src := openZipSource(t, path)
			base := t.TempDir()
			store := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(base), nil, "local", base, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
			eng := &Engine{DB: pool, ShadowFS: store}
			result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: target})
			if err != nil {
				t.Fatal(err)
			}
			if tc.mismatched {
				if result.FilesImported != 0 || len(result.Warnings) == 0 {
					t.Fatalf("mismatched original accepted: %+v", result)
				}
				assertRowCount(t, pool, "user_files", target, 0)
				return
			}
			if result.FilesImported != 1 {
				t.Fatalf("FilesImported = %d; warnings=%v", result.FilesImported, result.Warnings)
			}
			var restoredID, status string
			var hasSidecar bool
			if err := pool.QueryRow(ctx, `SELECT id,status,has_sidecar FROM user_files WHERE user_id=$1 AND file_hash=$2`, target, hash).Scan(&restoredID, &status, &hasSidecar); err != nil {
				t.Fatal(err)
			}
			if restoredID == fileID || status != tc.status || !hasSidecar {
				t.Fatal("restored identity, status or companion flag differs")
			}
			rc, err := store.Get(ctx, target, restoredID)
			if got := readAttachmentTest(t, rc, err); got != string(body) {
				t.Fatal("restored original differs")
			}
			meta, err := store.GetCompanion(ctx, target, restoredID, ".meta")
			if err != nil || string(meta) != `{"legacy":true}` {
				t.Fatalf("companion = %q, err=%v", meta, err)
			}
		})
	}
}
