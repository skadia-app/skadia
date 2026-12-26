package shadowfs

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// listOnlyS3 is an object store that answers nothing but listings and fails
// the test on every other request.
type listOnlyS3 struct {
	t        *testing.T
	mu       sync.Mutex
	buckets  map[string][]string
	pageSize int
	failPage map[string]int // bucket → page that is refused, from 1
	listings map[string]int // bucket → listings started
}

func (s *listOnlyS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	if r.Method != http.MethodGet || q.Get("list-type") != "2" {
		s.t.Errorf("request %s %s, want listings only", r.Method, r.URL)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	bucket := strings.Trim(r.URL.Path, "/")
	start, _ := strconv.Atoi(q.Get("continuation-token"))
	if start == 0 {
		s.listings[bucket]++
	}
	keys, ok := s.buckets[bucket]
	if !ok || s.failPage[bucket] == start/s.pageSize+1 {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<Error><Code>AccessDenied</Code><Message>refused</Message></Error>`)
		return
	}
	keys = slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !strings.HasPrefix(k, q.Get("prefix")) })
	type object struct{ Key string }
	page := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []object
	}{}
	end := min(start+s.pageSize, len(keys))
	for _, key := range keys[start:end] {
		page.Contents = append(page.Contents, object{key})
	}
	if end < len(keys) {
		page.IsTruncated, page.NextContinuationToken = true, strconv.Itoa(end)
	}
	w.Header().Set("Content-Type", "application/xml")
	if err := xml.NewEncoder(w).Encode(page); err != nil {
		s.t.Error(err)
	}
}

// runS3Check runs check 11 on the given buckets and returns its log too.
// Activities are in the bucket "tracks", everything else in "files".
func runS3Check(t *testing.T, pool *pgxpool.Pool, store *listOnlyS3) (ReconcileResult, string, error) {
	t.Helper()
	store.t, store.listings = t, map[string]int{}
	if store.pageSize == 0 {
		store.pageSize = 1000
	}
	srv := httptest.NewServer(store)
	defer srv.Close()
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)

	job := NewReconcileJob(pool, nil, NewS3Backend(srv.URL, "key", "secret", "files", "auto", true), "", func(fileType string) string {
		if fileType == "activity" {
			return "tracks"
		}
		return "files"
	}, nil, nil, 1)
	var r ReconcileResult
	err := job.checkS3Orphans(t.Context(), &r)
	return r, log.String(), err
}

func registerS3File(t *testing.T, pool *pgxpool.Pool, userID, path string) string {
	t.Helper()
	return insertMigrateUserFile(t, pool, userID, migrateRecord{
		FileType: "activity", FileName: "ride.fit", ContentType: "application/octet-stream",
		StorageBackend: "s3", StoragePath: path, SizeBytes: 1, FileHash: sha256Hex([]byte(path)),
	})
}

func wantLog(t *testing.T, log string, want map[string]bool) {
	t.Helper()
	for text, wanted := range want {
		if strings.Contains(log, text) != wanted {
			t.Errorf("log mentions %q: %v, want %v\n%s", text, !wanted, wanted, log)
		}
	}
}

func TestS3OrphansOfUnknownAccounts(t *testing.T) {
	pool := testdb.Open(t)
	user := createPutStreamTestUser(t)
	gone, gone2 := uuid.NewString(), uuid.NewString()
	registerS3File(t, pool, user, user+"/activities/a.fit")

	store := &listOnlyS3{pageSize: 2, buckets: map[string][]string{
		"tracks": {
			user + "/activities/a.fit", user + "/activities/a.fit.meta", user + "/activities/lost.fit",
			gone + "/activities/b.fit", gone + "/activities/b.fit.meta", gone + "/activities/c.fit",
		},
		"files": {
			"activity-photos/" + gone + "/p.jpg", "media-temp/" + gone2 + "/t.jpg",
			".skadia/status-probe/" + uuid.NewString(), ".skadia/purge/" + gone + "/media", "gdpr/exports/" + gone + "/job/export.zip", "other-app/file", "file",
		},
	}}
	r, log, err := runS3Check(t, pool, store)
	if err != nil {
		t.Fatal(err)
	}
	if r.OrphanWarnings != 6 || r.UnknownAccounts != 5 {
		t.Errorf("%d orphans, %d of unknown accounts, want 6 and 5", r.OrphanWarnings, r.UnknownAccounts)
	}
	for bucket, n := range store.listings {
		if n != 1 {
			t.Errorf("bucket %s listed %d times", bucket, n)
		}
	}
	wantLog(t, log, map[string]bool{
		`msg="reconcile: orphan S3 object" bucket=tracks key=` + user + "/activities/lost.fit": true,
		"a.fit": false,
		"bucket=tracks prefix=" + gone + "/ objects=3":                true,
		"bucket=files prefix=activity-photos/" + gone + "/ objects=1": true,
		"bucket=files prefix=media-temp/" + gone2 + "/ objects=1":     true,
		"outside the library not checked\" bucket=files objects=3":    true,
		"other-app": false, "gdpr": false, "status-probe": false,
	})
}

func TestS3OrphansActivitySidecar(t *testing.T) {
	pool := testdb.Open(t)
	user, other := createPutStreamTestUser(t), createPutStreamTestUser(t)
	fileID := registerS3File(t, pool, user, user+"/activities/a.fit")
	activity := func(fileID *string) string {
		var id string
		if err := pool.QueryRow(t.Context(), `
			INSERT INTO activities (user_id, sport_type, started_at, file_id)
			VALUES ($1, 'cycling', now(), $2) RETURNING id::text`, user, fileID).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	fused, withFile, deleted := activity(nil), activity(&fileID), uuid.NewString()

	r, log, err := runS3Check(t, pool, &listOnlyS3{buckets: map[string][]string{"files": {}, "tracks": {
		pathOnlyActivitySidecarPath(user, fused),
		pathOnlyActivitySidecarPath(user, withFile),
		pathOnlyActivitySidecarPath(user, deleted),
		pathOnlyActivitySidecarPath(other, fused),
		user + "/activity-notes.meta",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	// The account other has no registered file in S3, so its key is not listed.
	if r.OrphanWarnings != 4 || r.UnknownAccounts != 0 {
		t.Errorf("%d orphans, %d of unknown accounts, want 4 and 0", r.OrphanWarnings, r.UnknownAccounts)
	}
	wantLog(t, log, map[string]bool{
		"key=" + pathOnlyActivitySidecarPath(user, fused):                                false,
		"key=" + pathOnlyActivitySidecarPath(user, withFile):                             true,
		"key=" + pathOnlyActivitySidecarPath(user, deleted):                              true,
		"key=" + pathOnlyActivitySidecarPath(other, fused):                               false,
		"without registered files in S3\" bucket=tracks prefix=" + other + "/ objects=1": true,
		"activity-notes.meta": true,
	})
}

func TestS3OrphansListingFails(t *testing.T) {
	pool := testdb.Open(t)
	gone := uuid.NewString()
	check := func(t *testing.T, failPage, wantObjects int, wantErr bool) string {
		t.Helper()
		r, log, err := runS3Check(t, pool, &listOnlyS3{pageSize: 2, failPage: map[string]int{"tracks": failPage}, buckets: map[string][]string{
			"tracks": {gone + "/a", gone + "/b", gone + "/c"},
			"files":  {gone + "/d"},
		}})
		if r.UnknownAccounts != wantObjects {
			t.Errorf("%d objects of unknown accounts, want %d", r.UnknownAccounts, wantObjects)
		}
		if (err != nil) != wantErr || wantErr && (!strings.Contains(err.Error(), "bucket tracks not fully checked") || strings.Contains(err.Error(), "bucket files")) {
			t.Errorf("error %v, want one for the bucket tracks: %v", err, wantErr)
		}
		return log
	}

	var used bool
	if err := pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM user_files WHERE storage_backend = 's3')`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if used {
		t.Fatal("another test left S3 files in the registry")
	}
	log := check(t, 1, 1, false)
	wantLog(t, log, map[string]bool{"without registered files not checked\" bucket=tracks": true})
	check(t, 2, 3, true)

	user := createPutStreamTestUser(t)
	registerS3File(t, pool, user, user+"/activities/a.fit")
	check(t, 1, 1, true)
	check(t, 2, 3, true)
}

func TestS3OrphansCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { cancel() }))
	defer srv.Close()
	job := NewReconcileJob(testdb.Open(t), nil, NewS3Backend(srv.URL, "key", "secret", "files", "auto", true), "",
		func(string) string { return "files" }, nil, nil, 1)
	if err := job.checkS3Orphans(ctx, &ReconcileResult{}); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v, want that of the cancellation", err)
	}
}

func TestS3OrphansManyObjects(t *testing.T) {
	pool := testdb.Open(t)
	user, gone := createPutStreamTestUser(t), uuid.NewString()
	registerS3File(t, pool, user, user+"/activities/0999")
	var keys []string
	for i := range 2*s3OrphanPageSize + 1 {
		keys = append(keys, fmt.Sprintf("%s/activities/%04d", user, i))
	}
	for range s3OrphanLogLimit + 1 {
		keys = append(keys, uuid.NewString()+"/a", gone+"/a")
	}
	r, log, err := runS3Check(t, pool, &listOnlyS3{buckets: map[string][]string{"tracks": keys, "files": {}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := len(keys) - 1; r.OrphanWarnings != want || r.UnknownAccounts != 2*(s3OrphanLogLimit+1) {
		t.Errorf("%d orphans, %d of unknown accounts, want %d and %d", r.OrphanWarnings, r.UnknownAccounts, want, 2*(s3OrphanLogLimit+1))
	}
	if n := strings.Count(log, "orphan S3 object\""); n != s3OrphanLogLimit {
		t.Errorf("%d files named, want %d", n, s3OrphanLogLimit)
	}
	if n := strings.Count(log, "account that does not exist"); n != s3OrphanLogLimit {
		t.Errorf("%d directories named, want %d", n, s3OrphanLogLimit)
	}
	wantLog(t, log, map[string]bool{
		"activities/0999": false,
		fmt.Sprintf("prefix=%s/ objects=%d", gone, s3OrphanLogLimit+1): true,
		// 1000 of 2000 files, and 2 of 1002 directories with one object each.
		"not named\" bucket=tracks objects=1002": true,
	})
}

func TestS3OrphansLookupFails(t *testing.T) {
	user := createPutStreamTestUser(t)
	registerS3File(t, testdb.Open(t), user, user+"/activities/a.fit")
	for _, statement := range []string{"FROM import_queue", "FROM activities", "FROM users WHERE", "FROM users u"} {
		t.Run(statement, func(t *testing.T) {
			_, _, err := runS3Check(t, testdb.OpenFailing(t, statement), &listOnlyS3{buckets: map[string][]string{
				"tracks": {pathOnlyActivitySidecarPath(user, uuid.NewString())},
				"files":  {},
			}})
			if err == nil || !strings.Contains(err.Error(), "bucket tracks not fully checked") {
				t.Errorf("error %v, want one for the bucket tracks", err)
			}
		})
	}
}

func TestS3OrphansOfAccountAwaitingDeletionAndQueue(t *testing.T) {
	pool := testdb.Open(t)
	user := createPutStreamTestUser(t)
	queued := "import-queue/" + user + "/photo"
	for _, sql := range []string{
		`UPDATE users SET deleted_at = now() WHERE id = $1`,
		`INSERT INTO import_queue (user_id, queue_type, original_filename, content_type, storage_backend, storage_path)
		 VALUES ($1, 'image_no_exif', 'photo.jpg', 'image/jpeg', 's3', 'import-queue/' || $1::uuid || '/photo')`,
	} {
		if _, err := pool.Exec(t.Context(), sql, user); err != nil {
			t.Fatal(err)
		}
	}
	r, log, err := runS3Check(t, pool, &listOnlyS3{buckets: map[string][]string{"tracks": {}, "files": {queued, user + "/lost"}}})
	if err != nil || r.OrphanWarnings != 1 || r.UnknownAccounts != 0 {
		t.Errorf("%d orphans, %d of unknown accounts, error %v, want 1, 0 and none", r.OrphanWarnings, r.UnknownAccounts, err)
	}
	wantLog(t, log, map[string]bool{"import-queue": false, "prefix=" + user + "/ objects=1": true})
}

func TestReconcileRunReportsFailedListing(t *testing.T) {
	pool := testdb.Open(t)
	user := createPutStreamTestUser(t)
	registerS3File(t, pool, user, user+"/activities/a.fit")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead { // Check 10 finds the object.
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer srv.Close()
	job := NewReconcileJob(pool, nil, NewS3Backend(srv.URL, "key", "secret", "files", "auto", true), t.TempDir(),
		func(string) string { return "files" }, NewSchemaRenderer(), nil, 1)
	if _, err := job.Run(t.Context(), nil); err == nil || !strings.HasPrefix(err.Error(), "s3_orphans: bucket files") {
		t.Errorf("error %v, want that of the listing", err)
	}
}

func TestUserPrefix(t *testing.T) {
	id := uuid.NewString()
	for key, want := range map[string]string{
		id + "/a":                   id + "/",
		"gear/" + id + "/x/y.jpg":   "gear/" + id + "/",
		"import-queue/" + id + "/a": "import-queue/" + id + "/",
		id:                          "",
		"gear/" + id:                "",
		"gear/bike/a.jpg":           "",
		"offline/" + id + "/a":      "",
		strings.ToUpper(id) + "/a":  "",
		"urn:uuid:" + id + "/a":     "",
	} {
		prefix, userID, ok := userPrefix(key)
		if prefix != want || ok != (want != "") || ok && userID != id {
			t.Errorf("userPrefix(%q) = %q, %q, %v, want %q", key, prefix, userID, ok, want)
		}
	}
}
