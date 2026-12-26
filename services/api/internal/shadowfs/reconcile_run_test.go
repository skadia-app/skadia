package shadowfs

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReconcileRunReturnsErrorsOfChecks(t *testing.T) {
	pool := testdb.OpenOwn(t)
	done := 0
	job := NewReconcileJob(pool, nil, nil, t.TempDir(), nil, NewSchemaRenderer(), nil, 1)
	if _, err := job.Run(t.Context(), func(current int) { done = current }); err != nil {
		t.Fatal(err)
	}
	if done != ReconcileChecks {
		t.Errorf("%d checks done, want %d", done, ReconcileChecks)
	}
	pool.Close()
	done = 0
	_, err := job.Run(t.Context(), func(current int) { done = current })
	if err == nil || !strings.Contains(err.Error(), "archive_warnings: ") {
		t.Errorf("error %v, want that of the failed check", err)
	}
	if done != ReconcileChecks {
		t.Errorf("%d checks done after a failure, want %d", done, ReconcileChecks)
	}
}

func TestS3DanglingKeepsRecordsOfUnreadableBucket(t *testing.T) {
	pool := testdb.Open(t)
	user := createPutStreamTestUser(t)
	for _, tc := range []struct {
		name               string
		headStatus, status int
		kept               bool
	}{
		{"object gone", http.StatusNotFound, http.StatusOK, false},
		{"bucket gone", http.StatusNotFound, http.StatusNotFound, true},
		{"bucket refused", http.StatusNotFound, http.StatusForbidden, true},
		{"object refused", http.StatusForbidden, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					if !strings.HasSuffix(r.URL.Path, "/present.fit") {
						w.WriteHeader(tc.headStatus)
					}
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte("<ListBucketResult/>"))
			}))
			defer srv.Close()
			var ids []string
			for _, name := range []string{"a.fit", "present.fit"} {
				path := user + "/activities/" + name
				ids = append(ids, insertMigrateUserFile(t, pool, user, migrateRecord{
					FileType: "activity", FileName: name, ContentType: "application/octet-stream",
					StorageBackend: "s3", StoragePath: path, SizeBytes: 1, FileHash: sha256Hex([]byte(path)),
				}))
			}
			job := NewReconcileJob(pool, nil, NewS3Backend(srv.URL, "key", "secret", "files", "auto", true), "",
				func(string) string { return "files" }, nil, nil, 1)
			var r ReconcileResult
			err := job.checkS3Dangling(t.Context(), &r)
			if (err != nil) != tc.kept {
				t.Errorf("error %v, want one: %v", err, tc.kept)
			}
			var rows int
			if err := pool.QueryRow(t.Context(), `
				WITH gone AS (DELETE FROM user_files WHERE id = ANY($1) RETURNING id)
				SELECT count(*) FROM gone WHERE id = $2`, ids, ids[0]).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if (rows == 1) != tc.kept {
				t.Errorf("%d records left, want the record kept: %v", rows, tc.kept)
			}
		})
	}
}

func TestS3DanglingChecksEveryBucket(t *testing.T) {
	pool := testdb.Open(t)
	user := createPutStreamTestUser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "-present") {
			return
		}
		if r.Method == http.MethodHead || strings.HasPrefix(r.URL.Path, "/gone") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("<ListBucketResult/>"))
	}))
	defer srv.Close()
	for i, fileType := range []string{"activity", "media", "activity", "media", "activity", "media", "activity", "media"} {
		path := user + "/" + uuid.NewString()
		if i >= 4 {
			path += "-present"
		}
		insertMigrateUserFile(t, pool, user, migrateRecord{
			FileType: fileType, FileName: "a", ContentType: "application/octet-stream",
			StorageBackend: "s3", StoragePath: path, SizeBytes: 1, FileHash: sha256Hex([]byte(path)),
		})
	}
	job := NewReconcileJob(pool, nil, NewS3Backend(srv.URL, "key", "secret", "", "auto", true), "", func(fileType string) string {
		if fileType == "activity" {
			return "gone"
		}
		return "files"
	}, nil, nil, 1)
	var r ReconcileResult
	err := job.checkS3Dangling(t.Context(), &r)
	if err == nil || strings.Count(err.Error(), "bucket ") != 1 || !strings.Contains(err.Error(), "bucket gone, records kept") {
		t.Errorf("error %v, want one for the bucket gone", err)
	}
	var activities, media int
	if err := pool.QueryRow(t.Context(), `
		SELECT count(*) FILTER (WHERE file_type = 'activity'), count(*) FILTER (WHERE file_type = 'media')
		FROM user_files WHERE user_id = $1`, user).Scan(&activities, &media); err != nil {
		t.Fatal(err)
	}
	if activities != 4 || media != 2 || r.DanglingCleaned != 2 {
		t.Errorf("%d and %d records left, %d removed, want 4, 2 and 2", activities, media, r.DanglingCleaned)
	}
}
