package dataimport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func newImportSettingsStore(t *testing.T, pool *pgxpool.Pool) *settings.SettingsStore {
	t.Helper()
	return settings.NewSettingsStore(&database.DB{Pool: pool}, nil, "local")
}

func setImportSetting(t *testing.T, store *settings.SettingsStore, key, value string) {
	t.Helper()
	if _, err := store.Put(context.Background(), map[string]*string{key: &value}, ""); err != nil {
		t.Fatalf("set %s=%s: %v", key, value, err)
	}
	t.Cleanup(func() {
		_, _ = store.Put(context.Background(), map[string]*string{key: nil}, "")
	})
}

type quotaExceededShadowFS struct {
	*mockShadowFS
}

func newQuotaExceededShadowFS() *quotaExceededShadowFS {
	return &quotaExceededShadowFS{mockShadowFS: newMockShadowFS()}
}

func (m *quotaExceededShadowFS) Put(_ context.Context, _ shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	return shadowfs.FileRecord{}, fmt.Errorf("test wrapped quota: %w", shadowfs.ErrQuotaExceeded)
}

func (m *quotaExceededShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

type preflightQuotaShadowFS struct {
	*mockShadowFS
	puts int
}

func (m *preflightQuotaShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	m.puts++
	return m.mockShadowFS.Put(ctx, entry, data)
}

func (m *preflightQuotaShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

type cleanupQuotaShadowFS struct {
	*mockShadowFS
	puts    int
	deleted []string
}

func (m *cleanupQuotaShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	m.puts++
	if m.puts > 1 {
		return shadowfs.FileRecord{}, fmt.Errorf("test second put quota: %w", shadowfs.ErrQuotaExceeded)
	}
	return m.mockShadowFS.Put(ctx, entry, data)
}

func (m *cleanupQuotaShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

func (m *cleanupQuotaShadowFS) Delete(_ context.Context, _, fileID string) error {
	m.deleted = append(m.deleted, fileID)
	return nil
}

func TestPhase0StorageQuotaPreflightHardFailsBeforePut(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	fs := &preflightQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "preflight.fit",
					"size_bytes":   1000,
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/preflight.fit": []byte("activity bytes"),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: fs,
		Config:   EngineConfig{MaxStorageBytes: 1},
	}
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should hard-fail in storage quota preflight")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if fs.puts != 0 {
		t.Fatalf("preflight failure called ShadowFS.Put %d times, want 0", fs.puts)
	}
}

func TestPhase0StorageQuotaPreflightUsesRuntimeUnlimitedOverride(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	store := newImportSettingsStore(t, pool)
	setImportSetting(t, store, "limits.max_user_storage_bytes", "0")
	fs := &preflightQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "runtime-unlimited.fit",
					"size_bytes":   int64(50_000),
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/runtime-unlimited.fit": bytes.Repeat([]byte("a"), 32),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:            pool,
		ShadowFS:      fs,
		SettingsStore: store,
		Config:        EngineConfig{MaxStorageBytes: 1},
	}
	if _, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID}); err != nil {
		t.Fatalf("RunImport should use live 0 quota as unlimited, got: %v", err)
	}
	if fs.puts != 1 {
		t.Fatalf("expected import to reach ShadowFS.Put once, got %d", fs.puts)
	}
}

func TestPhase0StorageQuotaPreflightUsesRuntimeLimitOverride(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	store := newImportSettingsStore(t, pool)
	setImportSetting(t, store, "limits.max_user_storage_bytes", "1")
	fs := &preflightQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "runtime-limited.fit",
					"size_bytes":   int64(1_000),
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/runtime-limited.fit": []byte("activity bytes"),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:            pool,
		ShadowFS:      fs,
		SettingsStore: store,
		Config:        EngineConfig{MaxStorageBytes: 1_000_000},
	}
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should use live tight quota override")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if fs.puts != 0 {
		t.Fatalf("runtime preflight failure called ShadowFS.Put %d times, want 0", fs.puts)
	}
}

func TestPhase0StorageQuotaPreflightUsesLogicalUserFileBytes(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	fs := &preflightQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "logical-large.fit",
					"size_bytes":   int64(50_000),
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/logical-large.fit": bytes.Repeat([]byte("a"), 32),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: fs,
		Config:   EngineConfig{MaxStorageBytes: 20_000},
	}
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should reject logical user_file bytes even when ZIP is small")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if fs.puts != 0 {
		t.Fatalf("logical-byte preflight failure called ShadowFS.Put %d times, want 0", fs.puts)
	}
}

func TestEditSidecarQuotaPreflightHappensBeforeActivityImport(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	fs := &preflightQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	editFileID := uuid.New().String()
	parentType := "activity"
	now := time.Now().UTC()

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
				"title":      "Edit Sidecar Quota Preflight Activity",
				"sport_type": "running",
				"started_at": now.Format(time.RFC3339),
			},
		},
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           editFileID,
					"file_type":    "edit",
					"content_type": "application/json",
					"file_name":    "edit-large.json",
					"size_bytes":   int64(50_000),
					"parent_type":  parentType,
					"parent_id":    actOldID,
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/edit/edit-large.json": []byte(`{"edits":[]}`),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: fs,
		Config:   EngineConfig{MaxStorageBytes: 20_000},
	}
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should hard-fail sidecar quota before activity import")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if fs.puts != 0 {
		t.Fatalf("sidecar preflight failure called ShadowFS.Put %d times, want 0", fs.puts)
	}
	assertRowCount(t, pool, "activities", userID, 0)
}

func TestPhase0ShadowFSQuotaExceededHardFails(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	fileID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           fileID,
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "quota.fit",
					"size_bytes":   1000,
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/quota.fit": []byte("activity bytes"),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: newQuotaExceededShadowFS(),
		Config:   EngineConfig{},
	}
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should hard-fail on ShadowFS quota errors")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if result == nil {
		t.Fatal("RunImport should return partial result with hard failure")
	}
	if result.FilesImported != 0 {
		t.Fatalf("quota failure should not count imported files, got %d", result.FilesImported)
	}
}

func TestPhase0ShadowFSQuotaExceededRollsBackImportedFiles(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)
	fs := &cleanupQuotaShadowFS{mockShadowFS: newMockShadowFS()}

	zipPath := buildExportZip(t, zipBuildOpts{
		schemaMigration: schemaMig,
		extraFiles: map[string][]byte{
			"data/user_files.json": mustMarshalJSON(t, []map[string]any{
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "first.fit",
					"size_bytes":   1000,
					"has_sidecar":  false,
					"status":       "active",
				},
				{
					"id":           uuid.NewString(),
					"file_type":    "original",
					"content_type": "application/fit",
					"file_name":    "second.fit",
					"size_bytes":   1000,
					"has_sidecar":  false,
					"status":       "active",
				},
			}),
			"files/original/first.fit":  []byte("first activity bytes"),
			"files/original/second.fit": []byte("second activity bytes"),
		},
	})

	src := openZipSource(t, zipPath)
	eng := &Engine{
		DB:       pool,
		ShadowFS: fs,
		Config:   EngineConfig{},
	}
	_, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err == nil {
		t.Fatal("RunImport should hard-fail on second ShadowFS quota error")
	}
	if !errors.Is(err, shadowfs.ErrQuotaExceeded) {
		t.Fatalf("RunImport error should wrap ErrQuotaExceeded, got: %v", err)
	}
	if len(fs.deleted) != 1 {
		t.Fatalf("rollback deleted %d imported files, want 1", len(fs.deleted))
	}
}

type editQuotaShadowFS struct {
	*dbMockShadowFS
}

func (m *editQuotaShadowFS) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	if entry.FileType == "edit" {
		return shadowfs.FileRecord{}, fmt.Errorf("test wrapped edit quota: %w", shadowfs.ErrQuotaExceeded)
	}
	return m.dbMockShadowFS.Put(ctx, entry, data)
}

func (m *editQuotaShadowFS) PutStream(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	return m.Put(ctx, entry, data)
}

func TestEditSidecarShadowFSQuotaExceededWarnsWithoutFailingImport(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	userID := createTestUser(t, pool)
	schemaMig := currentSchemaMigration(t, pool)

	srcUser := uuid.New().String()
	actOldID := uuid.New().String()
	editFileID := uuid.New().String()
	parentType := "activity"
	now := time.Now().UTC()

	userFilesJSON := mustMarshalJSON(t, []map[string]any{
		{
			"id":           editFileID,
			"file_type":    "edit",
			"content_type": "application/json",
			"file_name":    "edit.json",
			"size_bytes":   12,
			"parent_type":  parentType,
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
				"title":      "Quota Edit Sidecar Activity",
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
	eng := &Engine{
		DB:       pool,
		ShadowFS: &editQuotaShadowFS{dbMockShadowFS: newDBMockShadowFS(pool)},
		Config:   EngineConfig{},
	}
	result, err := eng.RunImport(ctx, ImportInput{Source: src, TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport should warn and continue when edit-sidecar restore hits ShadowFS quota: %v", err)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "Edit sidecar") {
		t.Fatalf("warnings = %#v, want one edit-sidecar warning", result.Warnings)
	}
	var activities int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM activities WHERE user_id = $1`, userID).Scan(&activities); err != nil {
		t.Fatalf("count imported activities: %v", err)
	}
	if activities != 1 {
		t.Fatalf("imported activities = %d, want 1", activities)
	}
}
