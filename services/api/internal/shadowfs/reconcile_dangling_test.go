package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// bucketStore answers Exists from a set of "bucket/path" keys. It fails for
// every other user, so records of other tests are never judged.
type bucketStore struct {
	StorageBackend
	userID   string
	stored   []string
	failing  []string
	onExists func(path string)
}

func (b *bucketStore) Exists(_ context.Context, path string, opts *BackendOpts) (bool, error) {
	key := opts.Bucket + "/" + path
	if !strings.HasPrefix(path, b.userID+"/") || slices.Contains(b.failing, key) {
		return false, errors.New("store unavailable")
	}
	if b.onExists != nil {
		b.onExists(path)
	}
	return slices.Contains(b.stored, key), nil
}

func (b *bucketStore) ListFunc(context.Context, string, *BackendOpts, func(string) error) error {
	return nil
}

func TestCheckS3Dangling(t *testing.T) {
	pool := testdb.Open(t)
	register := func(t *testing.T, userID, fileType string, n int) []string {
		t.Helper()
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("%s/%s/%d", userID, fileType, i)
			if _, err := pool.Exec(t.Context(), `
				INSERT INTO user_files (user_id, file_type, file_name, content_type, storage_backend, storage_path, size_bytes)
				VALUES ($1, $2, 'file', 'application/octet-stream', 's3', $3, 1)`, userID, fileType, paths[i]); err != nil {
				t.Fatal(err)
			}
		}
		return paths
	}
	in := func(bucket string, paths []string) []string {
		keys := make([]string, len(paths))
		for i, p := range paths {
			keys[i] = bucket + "/" + p
		}
		return keys
	}
	// run reconciles and returns the paths that are left for a file type and
	// whether the check reported that it kept records.
	run := func(t *testing.T, store *bucketStore, fileType string) (left []string, kept bool) {
		t.Helper()
		var before, after int
		count := `SELECT COUNT(*) FROM user_files WHERE storage_backend = 's3'`
		if err := pool.QueryRow(t.Context(), count).Scan(&before); err != nil {
			t.Fatal(err)
		}
		var result ReconcileResult
		bucketFn := func(string) string { return "files" }
		worker, _ := strict.Open(t)
		job := NewReconcileJob(worker, nil, store, "", bucketFn, NewSchemaRenderer(), nil)
		if err := job.checkS3Dangling(t.Context(), &result); err != nil {
			kept = strings.Contains(err.Error(), fileType+" files not found, records kept")
		}
		if err := pool.QueryRow(t.Context(), count).Scan(&after); err != nil {
			t.Fatal(err)
		}
		want := before - after
		if store.onExists != nil {
			want = 0 // The change moves a record, nothing is deleted.
		}
		if result.DanglingCleaned != want {
			t.Errorf("reported %d deleted records, want %d", result.DanglingCleaned, want)
		}
		rows, err := pool.Query(t.Context(),
			`SELECT storage_path FROM user_files WHERE user_id = $1 AND file_type = $2 ORDER BY storage_path`, store.userID, fileType)
		if err != nil {
			t.Fatal(err)
		}
		left, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return left, kept
	}

	for _, tc := range []struct {
		name            string
		stored, failing int // of 10 files, the others are missing
		cleaned         bool
	}{
		{"empty bucket", 0, 0, false},
		{"more than half missing", 4, 0, false},
		{"half missing", 5, 0, true},
		{"one missing", 9, 0, true},
		{"mostly missing next to failed requests", 2, 5, false},
		{"one missing next to failed requests", 3, 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userID := createPutStreamTestUser(t)
			paths := register(t, userID, "activity", 10)
			known := tc.stored + tc.failing
			want := paths
			if tc.cleaned {
				want = paths[:known]
			}
			store := &bucketStore{userID: userID, stored: in("files", paths[:tc.stored]), failing: in("files", paths[tc.stored:known])}
			if left, kept := run(t, store, "activity"); !slices.Equal(left, want) || kept == tc.cleaned {
				t.Errorf("records left: %v, want %v; reported as kept: %v", left, want, kept)
			}
		})
	}

	t.Run("a type looked for in the wrong bucket", func(t *testing.T) {
		userID := createPutStreamTestUser(t)
		activities, photos := register(t, userID, "activity", 10), register(t, userID, "media", 2)
		store := &bucketStore{userID: userID, stored: append(in("files", activities), in("photos", photos)...)}
		if left, kept := run(t, store, "media"); !slices.Equal(left, photos) || !kept {
			t.Errorf("photo records left: %v, want %v; reported as kept: %v", left, photos, kept)
		}
	})

	for name, change := range map[string]string{
		"moved to local storage during the check": `UPDATE user_files SET storage_backend = 'local', updated_at = NOW() WHERE storage_path = $1`,
		"moved to another key during the check":   `UPDATE user_files SET storage_path = storage_path || '-new', updated_at = NOW() WHERE storage_path = $1`,
		"stored again during the check":           `UPDATE user_files SET updated_at = NOW() WHERE storage_path = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			userID := createPutStreamTestUser(t)
			paths := register(t, userID, "activity", 10)
			store := &bucketStore{userID: userID, stored: in("files", paths[1:]), onExists: func(path string) {
				if path != paths[0] {
					return
				}
				if _, err := pool.Exec(t.Context(), change, path); err != nil {
					t.Error(err)
				}
			}}
			if left, _ := run(t, store, "activity"); len(left) != 10 {
				t.Errorf("records left: %v, want all 10", left)
			}
		})
	}
}

func TestDeleteMissingKeepsChangedRecords(t *testing.T) {
	pool := testdb.Open(t)
	userID := createPutStreamTestUser(t)
	base := t.TempDir()
	rec, err := onceTestStore(t, "local", base, NewLocalBackend(base), 0).
		Put(t.Context(), putStreamActivityEntry(userID, []byte("x")), strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(base, rec.StoragePath)); err != nil {
		t.Fatal(err)
	}
	worker, _ := strict.Open(t)
	job := NewReconcileJob(worker, NewLocalBackend(base), nil, base, nil, NewSchemaRenderer(), nil)
	seen := missingFile{id: rec.ID, path: rec.StoragePath, userID: userID}
	if err := pool.QueryRow(t.Context(), `SELECT updated_at FROM user_files WHERE id = $1`, rec.ID).Scan(&seen.updatedAt); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		`UPDATE user_files SET status = 'archived' WHERE id = $1`,
		`UPDATE user_files SET status = 'active', storage_backend = 's3' WHERE id = $1`,
		`UPDATE user_files SET storage_backend = 'local', updated_at = updated_at + interval '1 second' WHERE id = $1`,
	} {
		if _, err := pool.Exec(t.Context(), change, rec.ID); err != nil {
			t.Fatal(err)
		}
		if deleted, err := job.deleteMissing(t.Context(), "local", seen); err != nil || deleted {
			t.Errorf("after %s: deleted %v, %v", change, deleted, err)
		}
	}
	if _, err := pool.Exec(t.Context(), `UPDATE user_files SET updated_at = $2 WHERE id = $1`, rec.ID, seen.updatedAt); err != nil {
		t.Fatal(err)
	}
	if deleted, err := job.deleteMissing(t.Context(), "local", seen); err != nil || !deleted {
		t.Errorf("unchanged record: deleted %v, %v", deleted, err)
	}
}

func TestReconcileFailsWhenMostLocalFilesAreMissing(t *testing.T) {
	pool := testdb.Open(t)
	userID := createPutStreamTestUser(t)
	for i := range 3 {
		if _, err := pool.Exec(t.Context(), `
			INSERT INTO user_files (user_id, file_type, file_name, content_type, storage_backend, storage_path, size_bytes, updated_at)
			VALUES ($1, 'activity', 'file', 'application/octet-stream', 'local', $2, 1, NOW() - interval '1 day')`,
			userID, fmt.Sprintf("%s/%d", userID, i)); err != nil {
			t.Fatal(err)
		}
	}
	base := t.TempDir()
	worker, _ := strict.Open(t)
	job := NewReconcileJob(worker, NewLocalBackend(base), nil, base, nil, NewSchemaRenderer(), nil)
	result, err := job.Run(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), "local files not found, records kept") {
		t.Errorf("error %v, want one for the missing files", err)
	}
	if result.DanglingRecords != 0 {
		t.Errorf("%d records deleted", result.DanglingRecords)
	}
}

func TestReconcileKeepsMissingArchives(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			pool := storageTestPool(t)
			user := storageFiles(t, pool, backend, "media", 2)
			storageSQL(t, pool, `UPDATE user_files SET status='archived', parent_id=user_id`)
			base := t.TempDir()
			key := user + "/private-key-1"
			remote := &bucketStore{userID: user, stored: []string{"files/" + key}}
			if backend == "local" {
				if err := os.Mkdir(filepath.Join(base, user), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(base, key), []byte("x"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			job := NewReconcileJob(pool, NewLocalBackend(base), remote, base, func(string) string { return "files" }, nil, nil)
			log := storageLog(t)
			before := storageSnapshot(t, pool)
			report, err := job.Run(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if report.MissingKept != 1 || report.DanglingRecords+report.DanglingCleaned+report.ArchivedCleaned != 0 || storageSnapshot(t, pool) != before {
				t.Fatalf("missing archive must be reported and remain registered: %+v", report)
			}
			wantLog(t, log.String(), map[string]bool{"missing archives": true, "missing_kept=1": true, user: false, "private-key": false})
		})
	}
}

func TestReconcileKeepsMissingWithOverride(t *testing.T) {
	for _, backend := range []string{"s3", "local"} {
		for _, present := range []int{0, 6} {
			t.Run(fmt.Sprintf("%s/%d-present", backend, present), func(t *testing.T) {
				p := storageTestPool(t)
				user := storageFiles(t, p, backend, "activity", 11)
				base := t.TempDir()
				remote := &bucketStore{userID: user}
				if err := os.Mkdir(filepath.Join(base, user), 0700); err != nil {
					t.Fatal(err)
				}
				for i := 12 - present; i <= 11; i++ {
					path := fmt.Sprintf("%s/private-key-%d", user, i)
					if backend == "local" {
						if err := os.WriteFile(filepath.Join(base, path), []byte("x"), 0600); err != nil {
							t.Fatal(err)
						}
					} else {
						remote.stored = append(remote.stored, "files/"+path)
					}
				}
				job := NewReconcileJob(p, NewLocalBackend(base), remote, base, func(string) string { return "files" }, NewSchemaRenderer(), nil)
				job.KeepMissing = true
				log := storageLog(t)
				before := storageSnapshot(t, p)
				result, err := job.Run(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				if result.MissingKept != 11-present || result.DanglingCleaned+result.DanglingRecords != 0 || storageSnapshot(t, p) != before {
					t.Fatalf("unexpected reconciliation: %+v", result)
				}
				_, summary, ok := strings.Cut(log.String(), "shadowfs reconcile: complete")
				if !ok || !strings.Contains(summary, fmt.Sprintf("missing_kept=%d", 11-present)) {
					t.Fatalf("missing total in %q", summary)
				}
				wantLog(t, log.String(), map[string]bool{"SKADIA_ALLOW_STORAGE_MISMATCH=true": true, fmt.Sprintf("missing=%d", 11-present): true, user: false, "private-key": false})
			})
		}
	}
}
