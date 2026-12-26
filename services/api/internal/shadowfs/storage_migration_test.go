package shadowfs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMigrateStorageLimits(t *testing.T) {
	for _, opts := range []MigrationOptions{
		{BatchSize: 0, Workers: 1}, {BatchSize: -1, Workers: 1}, {BatchSize: 1, Workers: 0}, {BatchSize: 1, Workers: -1}, {BatchSize: 1, Workers: 17},
	} {
		var store UnifiedShadowFS
		if err := store.RunMigrateStorage(t.Context(), opts, StorageCheck{}); err == nil {
			t.Errorf("accepted %+v", opts)
		}
	}
}

func TestMigrateStorageRejectsMismatchBeforeWrites(t *testing.T) {
	for _, name := range []string{"s3", "local"} {
		t.Run(name, func(t *testing.T) {
			p := storageTestPool(t)
			storageFiles(t, p, name, "activity", 1)
			storageSQL(t, p, "UPDATE user_files SET parent_type='activity_photo'")
			storageSQL(t, p, `INSERT INTO user_files(user_id,file_type,file_name,content_type,storage_backend,storage_path,size_bytes)
   SELECT user_id,file_type,file_name,content_type,$1,'source',1 FROM user_files`, otherBackend(name))
			// Even a transient maintenance flag would advance the sequence.
			storageSQL(t, p, `CREATE TEMP SEQUENCE writes; ALTER TABLE system_flags ADD COLUMN attempt bigint DEFAULT nextval('writes')`)
			before := storageSnapshot(t, p)
			var bucketCalls, objectCalls atomic.Int32
			be := storageObjects(t, func(_ *http.Request, _, key string) int {
				if key == "" {
					bucketCalls.Add(1)
					return 200
				}
				objectCalls.Add(1)
				if key == "source" {
					t.Error("source read before target check")
				}
				return 404
			})
			base := t.TempDir()
			store := NewUnifiedShadowFS(p, NewLocalBackend(base), be, name, base, nil, nil, 1, 0, "files", "", "")
			for _, dry := range []bool{false, true} {
				opts := MigrationOptions{DryRun: dry, Workers: 1, BatchSize: 1}
				err := store.RunMigrateStorage(t.Context(), opts, StorageCheck{})
				if err == nil || !strings.Contains(err.Error(), "missing 1 of 1") || strings.Contains(err.Error(), "private-key") {
					t.Fatalf("dry run %v: %v", dry, err)
				}
				if storageSnapshot(t, p) != before {
					t.Fatal("registry changed")
				}
				var written bool
				if err := p.QueryRow(t.Context(), "SELECT is_called FROM writes").Scan(&written); err != nil || written {
					t.Fatalf("maintenance flag touched: %v, %v", written, err)
				}
			}
			if bucketCalls.Load() != 2 {
				t.Fatalf("bucket checks: %d, want one per invocation", bucketCalls.Load())
			}
			if name == "local" && objectCalls.Load() != 0 {
				t.Fatal("accessed source during target check")
			}
		})
	}
}

func TestMigrateStorageOverride(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "s3", "activity", 1)
	var reachable atomic.Bool
	be := storageObjects(t, func(_ *http.Request, _, key string) int {
		if key == "" && reachable.Load() {
			return 200
		}
		if key != "" && !reachable.Load() {
			t.Error("queried object before bucket was reachable")
		}
		return 404
	})
	base := t.TempDir()
	store := NewUnifiedShadowFS(p, NewLocalBackend(base), be, "s3", base, nil, nil, 1, 0, "files", "", "")
	opts := MigrationOptions{DryRun: true, Workers: 1, BatchSize: 1}
	check := StorageCheck{AllowMismatch: true}
	if err := store.RunMigrateStorage(t.Context(), opts, check); !errors.Is(err, ErrBucketUnreachable) {
		t.Fatalf("unreachable bucket: %v", err)
	}
	reachable.Store(true)
	if err := store.RunMigrateStorage(t.Context(), opts, check); err != nil {
		t.Fatal(err)
	}
}

func TestStorageBackendSwitchAfterMigration(t *testing.T) {
	p := storageTestPool(t)
	user := createShadowFSTestUser(t, p)
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "empty"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	id := insertMigrateUserFile(t, p, user, migrateRecord{FileType: "activity", FileName: "empty.fit", StorageBackend: "local", StoragePath: "empty", FileHash: sha256Hex(nil), ContentType: "application/octet-stream"})
	// A zero-byte file uses a single PUT, so the server only needs to track
	// which key exists. The return move reads it with GET.
	var key atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			key.Store(r.URL.Path)
		case http.MethodGet, http.MethodHead:
			if r.URL.Path != "/files" && key.Load() != r.URL.Path {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			t.Errorf("unexpected request %s", r.Method)
		}
	}))
	defer srv.Close()
	be := NewS3Backend(srv.URL, "test", "test", "files", "auto", true)
	for _, target := range []string{"s3", "local"} {
		store := NewUnifiedShadowFS(p, NewLocalBackend(base), be, target, base, nil, nil, 1, 0, "files", "", "")
		if err := store.CheckStorage(t.Context(), StorageCheck{}); err == nil {
			t.Fatalf("accepted unmigrated %s", target)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err := store.RunMigrateStorage(ctx, MigrationOptions{Workers: 1, BatchSize: 1}, StorageCheck{})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		var backend string
		if err := p.QueryRow(t.Context(), "SELECT storage_backend FROM user_files WHERE id=$1", id).Scan(&backend); err != nil || backend != target {
			t.Fatalf("backend=%s err=%v", backend, err)
		}
		if err := store.CheckStorage(t.Context(), StorageCheck{}); err != nil {
			t.Fatalf("after migration to %s: %v", target, err)
		}
	}
}

func TestMigrateStorageUnreachableSource(t *testing.T) {
	p := storageTestPool(t)
	storageFiles(t, p, "s3", "activity", 1)
	storageSQL(t, p, "UPDATE user_files SET parent_type='activity_photo'")
	before := storageSnapshot(t, p)
	be := storageObjects(t, func(_ *http.Request, bucket, key string) int {
		if key != "" {
			t.Error("read object before checking source buckets")
		}
		if bucket == "tracks" {
			return 403
		}
		return 200
	})
	base := t.TempDir()
	store := NewUnifiedShadowFS(p, NewLocalBackend(base), be, "local", base, nil, nil, 1, 0, "files", "tracks", "")
	for _, dry := range []bool{true, false} {
		err := store.RunMigrateStorage(t.Context(), MigrationOptions{DryRun: dry, Workers: 1, BatchSize: 1}, StorageCheck{AllowMismatch: true})
		if !errors.Is(err, ErrBucketUnreachable) || !strings.Contains(err.Error(), "tracks") || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("dry run %v: %v", dry, err)
		}
		if storageSnapshot(t, p) != before {
			t.Fatal("registry changed")
		}
		var maintenance bool
		if err := p.QueryRow(t.Context(), "SELECT EXISTS(SELECT FROM system_flags WHERE key='maintenance_mode')").Scan(&maintenance); err != nil || maintenance {
			t.Fatalf("maintenance=%t err=%v", maintenance, err)
		}
	}
}
