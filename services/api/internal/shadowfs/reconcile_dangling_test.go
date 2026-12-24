package shadowfs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// bucketStore answers Exists from a set of "bucket/path" keys. It fails for
// every other user, so records of other tests are never judged.
type bucketStore struct {
	StorageBackend
	userID  string
	stored  []string
	failing []string
}

func (b *bucketStore) Exists(_ context.Context, path string, opts *BackendOpts) (bool, error) {
	key := opts.Bucket + "/" + path
	if !strings.HasPrefix(path, b.userID+"/") || slices.Contains(b.failing, key) {
		return false, errors.New("store unavailable")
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
		job := NewReconcileJob(pool, nil, store, "", bucketFn, NewSchemaRenderer(), nil, 1)
		if err := job.checkS3Dangling(t.Context(), &result); err != nil {
			kept = strings.Contains(err.Error(), fileType+" files not found, records kept")
		}
		if err := pool.QueryRow(t.Context(), count).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if result.DanglingCleaned != before-after {
			t.Errorf("reported %d deleted records, want %d", result.DanglingCleaned, before-after)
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
}
