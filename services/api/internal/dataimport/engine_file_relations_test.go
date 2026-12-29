package dataimport

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ---------------------------------------------------------------------------
// Test 23: TestFileParentIDRemap
// ---------------------------------------------------------------------------

// TestFileParentIDRemap verifies that when a file has ParentType="activity" and
// a ParentID pointing at an old activity UUID, the ShadowFS.Put() call receives
// either a nil ParentID (activity not yet imported at file-import time) or the
// correctly remapped new activity UUID. The old UUID must never reach ShadowFS.
func TestFileParentIDRemap(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	fileOldID := uuid.New().String()
	now := time.Now().UTC()

	parentType := "activity"

	// user_files.json: file with ParentType=activity, ParentID=actOldID.
	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           fileOldID,
			"file_type":    "original",
			"content_type": "application/octet-stream",
			"file_name":    "remap_test.fit",
			"size_bytes":   4,
			"status":       "active",
			"parent_type":  parentType,
			"parent_id":    actOldID, // old activity UUID
		},
	})
	fileContent := []byte("data")

	// Use a trackable dbMockShadowFS that records the ParentID passed to Put
	// and also inserts user_files rows to satisfy FK constraints.
	trackingFS := &trackingMockShadowFS{dbMockShadowFS: newDBMockShadowFS(pool)}

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at", "file_id"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "ParentRemap Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
				"file_id":    fileOldID,
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json":          userFilesJSON,
			"files/original/remap_test.fit": fileContent,
		},
	})
	src := openZipSource(t, zipPath)

	eng := &Engine{
		DB:       pool,
		ShadowFS: trackingFS,
		Config:   EngineConfig{},
	}
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// The old activity UUID must NEVER have been passed as ParentID to ShadowFS.
	trackingFS.trackMu.Lock()
	defer trackingFS.trackMu.Unlock()
	for _, pid := range trackingFS.parentIDs {
		if pid != nil && *pid == actOldID {
			t.Errorf("ShadowFS.Put received old export activity UUID %q as ParentID — remap failed", actOldID)
		}
	}
}

// trackingMockShadowFS wraps dbMockShadowFS and records the ParentID passed to Put.
type trackingMockShadowFS struct {
	*dbMockShadowFS
	trackMu   sync.Mutex
	parentIDs []*string
}

func (m *trackingMockShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	// Copy the pointer: nil means "not set", non-nil means the actual value was passed.
	var pid *string
	if entry.ParentID != nil {
		v := *entry.ParentID
		pid = &v
	}
	m.trackMu.Lock()
	m.parentIDs = append(m.parentIDs, pid)
	m.trackMu.Unlock()
	return m.dbMockShadowFS.Put(ctx, entry, data)
}

func (m *trackingMockShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

// ---------------------------------------------------------------------------
// Test 25: TestEditSidecarPhase6
// ---------------------------------------------------------------------------

// TestEditSidecarPhase6 verifies that:
//  1. A file with file_type="edit" is skipped by Phase 0 (importAllFiles) and
//     imported in Phase 6 (importEditSidecars) after the parent activity exists.
//  2. The ParentID passed to ShadowFS.Put is the *new* remapped activity UUID,
//     not the old export UUID and not nil.
func TestEditSidecarPhase6(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	editFileOldID := uuid.New().String()
	now := time.Now().UTC()

	schemaMig := currentSchemaMigration(t, pool)

	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           editFileOldID,
			"file_type":    "edit",
			"content_type": "application/json",
			"file_name":    "edit.json",
			"size_bytes":   12,
			"parent_type":  "activity",
			"parent_id":    actOldID,
			"has_sidecar":  false,
			"status":       "active",
		},
	})

	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    srcUser,
		schemaMigration: schemaMig,
		columns: map[string][]string{
			"activities": {"id", "user_id", "title", "sport_type", "started_at"},
		},
		activities: []map[string]any{
			{
				"id":         actOldID,
				"user_id":    srcUser,
				"title":      "Edit Sidecar Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json": userFilesJSON,
			"files/edit/edit.json": []byte(`{"edits":[]}`),
		},
	})
	src := openZipSource(t, zipPath)

	// trackingMockShadowFS records ParentID values passed to Put.
	trackingFS := &trackingMockShadowFS{dbMockShadowFS: newDBMockShadowFS(pool)}

	eng := &Engine{
		DB:       pool,
		ShadowFS: trackingFS,
		Config:   EngineConfig{},
	}
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// Edit-sidecar must be counted as imported (Phase 6).
	if result.FilesImported < 1 {
		t.Errorf("expected at least 1 file imported (edit sidecar), got %d", result.FilesImported)
	}

	// Verify that ShadowFS.Put was called for the edit sidecar with a non-nil,
	// remapped ParentID — not the old export activity UUID, not nil.
	trackingFS.trackMu.Lock()
	defer trackingFS.trackMu.Unlock()

	var foundEditPut bool
	for i, pid := range trackingFS.parentIDs {
		_ = i
		if pid == nil {
			// An edit sidecar with nil ParentID would mean the activity wasn't in IDMap yet.
			// That would indicate a Phase 6 ordering bug.
			continue
		}
		if *pid == actOldID {
			t.Errorf("ShadowFS.Put received old export activity UUID %q as ParentID — remap failed", actOldID)
		} else {
			foundEditPut = true
		}
	}
	if !foundEditPut {
		t.Error("edit sidecar ParentID was nil — activity was not in IDMap when importEditSidecars ran (Phase 6 ordering bug)")
	}
}

// A save holds the activity while it replaces the file. A restore waiting
// for that activity must leave the file available to the save.
func TestLinkEditSidecarsLocksActivityFirst(t *testing.T) {
	pool := testDB(t)
	user := createTestUser(t, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var id, file string
	if err := pool.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type)
		VALUES($1,now(),'running') RETURNING id`, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO user_files(user_id,file_type,storage_backend,storage_path,
		content_type,file_name,size_bytes,parent_type,parent_id)
		VALUES($1,'edit','local',$2,'application/json','draft.json',2,'activity',$3) RETURNING id`,
		user, user+"/draft.json", id).Scan(&file); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(ctx, "SELECT id FROM activities WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- linkEditSidecars(ctx, pool, user) }()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("restore did not wait for the activity: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	_, lockErr := tx.Exec(ctx, "SELECT id FROM user_files WHERE id=$1 FOR UPDATE NOWAIT", file)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if lockErr != nil {
		t.Fatalf("restore already holds the file: %v", lockErr)
	}
	var linked string
	if err := pool.QueryRow(ctx, "SELECT sidecar_file_id FROM activities WHERE id=$1", id).Scan(&linked); err != nil || linked != file {
		t.Fatalf("linked file = %q, want %q, error %v", linked, file, err)
	}
}
