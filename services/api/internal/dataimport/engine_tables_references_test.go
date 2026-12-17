package dataimport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 5: TestDeferredFK
// ---------------------------------------------------------------------------

// TestDeferredFK verifies that deferred FK columns (segments.source_activity_id,
// gear.source_document_id) are correctly remapped after the activity is inserted.
func TestDeferredFK(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	segOldID := uuid.New().String()

	now := time.Now().UTC()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at"},
			"segments": {
				"id", "created_by", "name", "sport_group", "segment_type",
				"source_activity_id",
			},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Segment Source Run",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
			},
		},
		segments: []map[string]any{
			{
				"id":                 segOldID,
				"created_by":         srcUser,
				"name":               "Test Segment",
				"sport_group":        "running",
				"segment_type":       "standard",
				"source_activity_id": actOldID, // deferred FK
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := &Engine{
		DB:       pool,
		ShadowFS: newMockShadowFS(),
		Config:   EngineConfig{},
	}

	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// segments.source_activity_id must not be NULL.
	var srcActID *string
	if err := pool.QueryRow(context.Background(),
		"SELECT source_activity_id FROM segments WHERE created_by = $1",
		userID,
	).Scan(&srcActID); err != nil {
		t.Fatalf("select segment: %v", err)
	}
	if srcActID == nil {
		t.Error("segments.source_activity_id should not be NULL after deferred FK resolution")
	}
}

// ---------------------------------------------------------------------------
// Test 19: TestDeferredFKGearDocument
// ---------------------------------------------------------------------------

// TestDeferredFKGearDocument verifies that gear.source_document_id (deferred FK
// pointing at gear_documents) is correctly resolved after the document is imported
// in Phase 4.
func TestDeferredFKGearDocument(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	gearOldID := uuid.New().String()
	docOldID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"gear": {
				"id", "user_id", "name", "type",
				"source_document_id",
			},
			"gear_documents": {
				"id", "user_id", "gear_id",
				"doc_type", "title", "processing_status",
				"original_filename", "content_type", "file_size_bytes",
			},
		},
		gear: []map[string]any{
			{
				"id":                 gearOldID,
				"user_id":            srcUser,
				"name":               "DeferredGear",
				"type":               "bike",
				"source_document_id": docOldID, // deferred FK
			},
		},
		extraFiles: map[string][]byte{
			"data/gear_documents.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":                docOldID,
					"user_id":           srcUser,
					"gear_id":           gearOldID,
					"doc_type":          "invoice",
					"title":             "Purchase Receipt",
					"processing_status": "pending",
					// NOT NULL columns required by gear_documents:
					"original_filename": "receipt.pdf",
					"content_type":      "application/pdf",
					"file_size_bytes":   1024,
				},
			}),
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// gear.source_document_id must not be NULL after deferred FK resolution.
	var srcDocID *string
	if err := pool.QueryRow(context.Background(),
		"SELECT source_document_id FROM gear WHERE user_id = $1 AND name = 'DeferredGear'",
		userID,
	).Scan(&srcDocID); err != nil {
		t.Fatalf("select gear: %v", err)
	}
	if srcDocID == nil {
		t.Error("gear.source_document_id is NULL — deferred FK not resolved")
		return
	}

	// The gear_documents row with that ID must exist.
	var docExists bool
	if err := pool.QueryRow(context.Background(),
		"SELECT EXISTS(SELECT 1 FROM gear_documents WHERE id = $1)",
		*srcDocID,
	).Scan(&docExists); err != nil {
		t.Fatalf("check gear_documents: %v", err)
	}
	if !docExists {
		t.Errorf("gear.source_document_id %q does not reference an existing gear_documents row", *srcDocID)
	}
}

// ---------------------------------------------------------------------------
// Test 20: TestDeferredFKTagCoverFile
// ---------------------------------------------------------------------------

// TestDeferredFKTagCoverFile verifies that tags.cover_file_id (deferred FK
// to user_files) is correctly resolved after the file is imported in Phase 5.
func TestDeferredFKTagCoverFile(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	tagOldID := uuid.New().String()
	fileOldID := uuid.New().String()

	// Build a user_files index entry for the cover file.
	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "image",
			"content_type": "image/jpeg",
			"file_name":    "cover.jpg",
			"size_bytes":   3,
			"status":       "active",
		},
	})
	fileContent := []byte("jpg")

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"tags": {"id", "user_id", "name", "color", "text_color", "category", "cover_file_id"},
		},
		tags: []map[string]any{
			{
				"id":            tagOldID,
				"user_id":       srcUser,
				"name":          "CoverTag",
				"color":         "#ABCDEF",
				"text_color":    "#000000",
				"category":      "custom",
				"cover_file_id": fileOldID, // deferred FK
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json":  userFilesJSON,
			"files/image/cover.jpg": fileContent,
		},
	})
	src := openZipSource(t, zipPath)

	// Use DB-aware mock so user_files rows satisfy FK constraints on cover_file_id.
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

	// tags.cover_file_id must not be NULL.
	var coverFileID *string
	if err := pool.QueryRow(context.Background(),
		"SELECT cover_file_id FROM tags WHERE user_id = $1 AND name = 'CoverTag'",
		userID,
	).Scan(&coverFileID); err != nil {
		t.Fatalf("select tag.cover_file_id: %v", err)
	}
	if coverFileID == nil {
		t.Error("tags.cover_file_id is NULL — deferred FK not resolved")
		return
	}
	if *coverFileID == fileOldID {
		t.Errorf("tags.cover_file_id still has the old export UUID %q — IDMap remap failed", fileOldID)
	}

	// The referenced user_files row must exist.
	var exists bool
	if err := pool.QueryRow(context.Background(),
		"SELECT EXISTS(SELECT 1 FROM user_files WHERE id = $1 AND user_id = $2)",
		*coverFileID, userID,
	).Scan(&exists); err != nil {
		t.Fatalf("check user_files: %v", err)
	}
	if !exists {
		t.Errorf("tags.cover_file_id %q does not reference an existing user_files row", *coverFileID)
	}
}

// ---------------------------------------------------------------------------
// Test: TestFileRefMissingFile (regression case)
// ---------------------------------------------------------------------------

// TestFileRefMissingFile verifies that a fileRef column (tags.cover_file_id)
// becomes NULL when the referenced file is not in the export at all (no
// user_files.json entry, no blob). This exercises the GetIfExists path in
// prepareRow for file-reference columns.
func TestFileRefMissingFile(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	fakeFileID := uuid.New().String() // Referenced but not in user_files.json
	srcUser := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		tags: []map[string]any{
			{
				"id":            uuid.New().String(),
				"user_id":       srcUser,
				"name":          "TagNoFile",
				"color":         "#FF0000",
				"text_color":    "#000",
				"category":      "custom",
				"cover_file_id": fakeFileID,
			},
		},
		// No user_files.json, no file blobs.
	})

	src := openZipSource(t, zipPath)
	eng := newEngine(pool)
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// cover_file_id should be NULL (file not in IDMap -> GetIfExists -> nil).
	var coverFileID *string
	err = pool.QueryRow(ctx,
		"SELECT cover_file_id FROM tags WHERE user_id = $1 AND name = 'TagNoFile' LIMIT 1",
		userID,
	).Scan(&coverFileID)
	if err != nil {
		t.Fatalf("query tag: %v", err)
	}
	if coverFileID != nil {
		t.Errorf("cover_file_id should be NULL when file is missing, got %q", *coverFileID)
	}
	_ = result
}
