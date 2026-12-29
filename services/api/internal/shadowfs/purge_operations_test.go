package shadowfs

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPurgeObjectRequests(t *testing.T) {
	for _, former := range []bool{false, true} {
		u, id, s := purgeFixture(t, "s3", 100)
		root := id
		if former {
			root = "former"
			storageSQL(t, u.pool, "UPDATE user_files SET storage_path=replace(storage_path,$1,'former')", id)
		}
		for i := 1; i <= 100; i++ {
			s.objects.Store("files/"+purgeKey(root, i), true)
		}
		storageSQL(t, u.pool, `WITH others AS (INSERT INTO users(id,purge_started_at) SELECT gen_random_uuid(),now() FROM generate_series(1,100) RETURNING id)
   INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
   SELECT id,'s3',id::text||'/pending','activity','sample','application/octet-stream',1 FROM others`)
		var heads, lists, reads atomic.Int64
		s.intercept = func(method, key string) int {
			switch method {
			case "HEAD":
				heads.Add(1)
			case "GET":
				if strings.Contains(key, ".skadia/") {
					reads.Add(1)
				} else {
					lists.Add(1)
				}
			}
			return 0
		}
		if err := u.DeleteAllForUser(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		t.Logf("former=%t requests=%d HEAD=%d lists=%d marker reads=%d batch deletes=%d", former, s.requests.Load(), heads.Load(), lists.Load(), reads.Load(), s.batches.Load())
		want := int64(7)
		if former {
			want = 6
		}
		if heads.Load() != 40 || s.batches.Load() != want {
			t.Fatal("unexpected object requests")
		}
	}
}

func TestPurgeMarkerFailures(t *testing.T) {
	for _, step := range []string{"create", "remove", "wrong value", "missing", "lost reply", "unconfirmed key"} {
		t.Run(step, func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", 1)
			key := "files/" + purgeKey(id, 1)
			s.objects.Store(key, true)
			marker := "files/" + markerDir + "/" + id + "/" + string(activityGroup)
			before := storageSnapshot(t, u.pool)
			var deleted atomic.Bool
			s.afterDelete = func(k string) bool {
				if k == key {
					deleted.Store(true)
					if step == "missing" {
						s.objects.Delete(marker)
					}
					return step == "lost reply"
				}
				return false
			}
			if step == "wrong value" {
				s.objects.Store(marker, []byte("different"))
			}
			s.intercept = func(method, k string) int {
				if k == marker && (method == "PUT" && step == "create" || method == "DELETE" && step == "remove") {
					return 403
				}
				if step == "unconfirmed key" && method == "POST" {
					return 200
				}
				return 0
			}
			if err := u.DeleteAllForUser(t.Context(), id); err == nil {
				t.Fatal("failure ignored")
			} else if step == "wrong value" && !strings.Contains(err.Error(), "restore the former bucket or storage setting") {
				t.Fatal(err)
			}
			if step != "remove" && before != storageSnapshot(t, u.pool) {
				t.Fatal("unconfirmed registration removed")
			}
			if step == "wrong value" || step == "create" {
				if deleted.Load() {
					t.Fatal("deleted before marker")
				}
				if step == "wrong value" {
					v, _ := s.objects.Load(marker)
					if string(v.([]byte)) != "different" {
						t.Fatal("invalid marker replaced")
					}
					s.objects.Delete(marker)
				}
			}
			if step == "missing" {
				s.objects.Store(key, true)
			}
			s.intercept = nil
			s.afterDelete = nil
			if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
				t.Fatalf("retry: %v", err)
			}
			if _, ok := s.objects.Load(marker); ok {
				t.Fatal("marker remains")
			}
		})
	}
}

func TestPurgeSwappedAfterInterruption(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 2)
	u.s3BucketMedia = "media"
	storageSQL(t, u.pool, "UPDATE user_files SET file_type='media' WHERE storage_path=$1", purgeKey(id, 2))
	for i, b := range []string{"files", "media"} {
		s.objects.Store(b+"/"+purgeKey(id, i+1), true)
	}
	interruptPurge(t, u, id, "objects removed")
	before := storageSnapshot(t, u.pool)
	calls := s.batches.Load()
	u.s3BucketActivity, u.s3BucketMedia = "media", "files"
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || before != storageSnapshot(t, u.pool) || s.batches.Load() != calls {
		t.Fatal("swapped buckets accepted")
	}
	u.s3BucketActivity, u.s3BucketMedia = "", "media"
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeReservedDirectories(t *testing.T) {
	for _, name := range []string{"gdpr", "incoming", "cells", "overview", ".probe", ".skadia"} {
		t.Run(name, func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", 0)
			u.LibraryDirs = LibraryDirs{"gdpr/out", "incoming/in", "cells", "overview", ".probe/"}
			storageSQL(t, u.pool, "UPDATE users SET library_dir_name=$1", name)
			keep := "files/" + name + "/other/transfer"
			s.objects.Store(keep, true)
			s.objects.Store("files/"+id+"/extra", true)
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if _, ok := s.objects.Load(keep); !ok {
				t.Fatal("other prefix removed")
			}
			if _, ok := s.objects.Load("files/" + id + "/extra"); ok {
				t.Fatal("account prefix remains")
			}
		})
	}
}

func TestPurgeOverrideWarning(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 55)
	log := storageLog(t)
	u.AllowStorageMismatch = true
	interruptPurge(t, u, id, "marker created")
	if !strings.Contains(log.String(), "SKADIA_ALLOW_STORAGE_MISMATCH=true") || !strings.Contains(log.String(), "registrations=55") {
		t.Fatal(log.String())
	}
	u.AllowStorageMismatch = false
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeLongCompanionAndMissingDirectory(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 4)
	long := "old/" + strings.Repeat("x", 255)
	storageSQL(t, u.pool, "UPDATE user_files SET storage_path=$1 WHERE storage_path=$2", long, purgeKey(id, 1))
	for i := 2; i <= 4; i++ {
		putLibraryFile(t, u.basePath, purgeKey(id, i))
	}
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("missing former directory accepted")
	}
	checkLibraryFile(t, u.basePath, purgeKey(id, 2), true)
	putLibraryFile(t, u.basePath, long)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, u.basePath, "old", false)
}

func TestPurgeTruncatedListing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>")
	}))
	defer server.Close()
	b := NewS3Backend(server.URL, "sample", "sample", "files", "auto", true)
	if err := b.ListFunc(t.Context(), "", nil, func(string) error { return nil }); err == nil {
		t.Fatal("truncated listing accepted")
	}
}

func TestPurgeChangedRegistration(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	storageSQL(t, u.pool, `CREATE FUNCTION pg_temp.skip_changed() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NULL;END$$;
 CREATE TRIGGER skip_changed BEFORE DELETE ON user_files FOR EACH ROW EXECUTE FUNCTION pg_temp.skip_changed()`)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || storageSnapshot(t, u.pool) == "" {
		t.Fatal("missing affected row ignored")
	}
	storageSQL(t, u.pool, "DROP TRIGGER skip_changed ON user_files")
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeLostLock(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	storageSQL(t, u.pool, `CREATE FUNCTION pg_temp.lose_lock() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN PERFORM pg_advisory_unlock_all();RETURN OLD;END$$;
 CREATE TRIGGER lose_lock BEFORE DELETE ON user_files FOR EACH ROW EXECUTE FUNCTION pg_temp.lose_lock()`)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || !strings.Contains(err.Error(), "lock failure") {
		t.Fatalf("lock lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(u.basePath, markerDir, id)); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeRegisteredObjectFailure(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 3)
	storageSQL(t, u.pool, `UPDATE user_files SET storage_path=replace(storage_path,$1,'former')`, id)
	for i := 1; i <= 3; i++ {
		s.objects.Store("files/"+purgeKey("former", i), true)
	}
	failed := "files/" + purgeKey("former", 2)
	s.intercept = func(method, key string) int {
		if method == "DELETE" && key == failed {
			return 403
		}
		return 0
	}
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("missing error")
	}
	snapshot := storageSnapshot(t, u.pool)
	if strings.Count(snapshot, "storage_path") != 1 || !strings.Contains(snapshot, purgeKey("former", 2)) {
		t.Fatalf("unexpected registrations: %s", snapshot)
	}
	s.intercept = nil
	if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
		t.Fatalf("retry: %v", err)
	}
}

func TestPurgeNoMarkerOnIncompleteProof(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 1)
	u.basePath = t.TempDir()
	u.local = NewLocalBackend(u.basePath)
	putLibraryFile(t, u.basePath, id+"/local")
	storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES($1,'local',$2,'activity','sample','application/octet-stream',6)`, id, id+"/local")
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("missing object accepted")
	}
	checkLibraryFile(t, u.basePath, ".skadia", false)
	s.objects.Store("files/"+purgeKey(id, 1), true)
	s.intercept = func(method, key string) int {
		if method == "PUT" {
			return 403
		}
		return 0
	}
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("missing remote marker accepted")
	}
	checkLibraryFile(t, u.basePath, id+"/local", true)
	if _, ok := s.objects.Load("files/" + purgeKey(id, 1)); !ok {
		t.Fatal("object removed before all markers")
	}
	s.intercept = nil
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeFailureLimit(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 100)
	storageSQL(t, u.pool, "UPDATE user_files SET storage_path=replace(storage_path,$1,'former')", id)
	for i := 1; i <= 100; i++ {
		s.objects.Store("files/"+purgeKey("former", i), true)
	}
	s.intercept = func(method, k string) int {
		if method == "DELETE" {
			return 403
		}
		return 0
	}
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || !strings.Contains(err.Error(), "ten consecutive") || s.batches.Load() != 1 {
		t.Fatalf("stop condition %v batches=%d", err, s.batches.Load())
	}
}

func TestPurgeIgnoreInternalFiles(t *testing.T) {
	u, _, _ := purgeFixture(t, "local", 0)
	path := markerDir + "/_temp/" + uuid.NewString()
	putLibraryFile(t, u.basePath, path)
	old := time.Now().Add(-40 * 24 * time.Hour)
	full := filepath.Join(u.basePath, path)
	if err := os.Chtimes(full, old, old); err != nil {
		t.Fatal(err)
	}
	job := NewReconcileJob(u.pool, u.local, nil, u.basePath, nil, nil, nil)
	if r, err := job.Run(t.Context(), nil); err != nil || r.OrphanedFiles != 0 || r.TempCleaned != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	checkLibraryFile(t, u.basePath, path, true)
}

func TestPurgePreviewsFirst(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 22)
	storageSQL(t, u.pool, `UPDATE user_files SET storage_path=replace(storage_path,$1,'former'),
 file_type=CASE WHEN storage_path=$2 THEN 'preview' WHEN storage_path=$3 THEN 'thumb' ELSE 'activity' END`, id, purgeKey(id, 21), purgeKey(id, 22))
	for i := 1; i <= 22; i++ {
		putLibraryFile(t, u.basePath, purgeKey("former", i))
	}
	interruptPurge(t, u, id, "registrations removed")
	for _, i := range []int{21, 22} {
		checkLibraryFile(t, u.basePath, purgeKey("former", i), false)
	}
	checkLibraryFile(t, u.basePath, purgeKey("former", 20), true)
}

func TestPurgeSharedBucketFailure(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 2)
	storageSQL(t, u.pool, "UPDATE user_files SET file_type='media' WHERE storage_path=$1", purgeKey(id, 2))
	for i := 1; i <= 2; i++ {
		s.objects.Store("files/"+purgeKey(id, i), true)
	}
	s.intercept = func(method, k string) int {
		if method == "DELETE" && k == "files/"+purgeKey(id, 1) {
			return 403
		}
		return 0
	}
	log := storageLog(t)
	before := storageSnapshot(t, u.pool)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || before != storageSnapshot(t, u.pool) {
		t.Fatalf("incomplete sweep: %v", err)
	}
	for _, part := range []string{"user_id=" + id, "permission denied"} {
		if !strings.Contains(log.String(), part) {
			t.Fatal(log.String())
		}
	}
	if strings.Count(log.String(), "library cleanup failed") != 1 || strings.Contains(log.String(), "private-key") || strings.Contains(log.String(), "file_id=") {
		t.Fatal(log.String())
	}
	s.intercept = nil
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeLocalMarkerConflict(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	key := purgeKey(id, 1)
	putLibraryFile(t, u.basePath, key)
	log := storageLog(t)
	err := u.deleteAccountFiles(t.Context(), id, func(step string) {
		if step == "marker staged" {
			putLibraryFile(t, u.basePath, markerDir+"/"+id)
		}
	})
	if err == nil || storageSnapshot(t, u.pool) == "" || !strings.Contains(log.String(), "write marker") || !strings.Contains(log.String(), "user_id="+id) || strings.Contains(log.String(), u.basePath) {
		t.Fatalf("marker error=%v log=%s", err, log)
	}
	checkLibraryFile(t, u.basePath, key, true)
	checkLibraryFile(t, u.basePath, markerDir+"/"+id, true)
}

func TestPurgeBlockedLocalCompanion(t *testing.T) {
	for _, former := range []bool{false, true} {
		u, id, _ := purgeFixture(t, "local", 1)
		path := purgeKey(id, 1)
		if former {
			path = "former/track"
			storageSQL(t, u.pool, "UPDATE user_files SET storage_path=$1", path)
		}
		putLibraryFile(t, u.basePath, path)
		keep := path + ".meta/other"
		putLibraryFile(t, u.basePath, keep)
		storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
  VALUES($1,'local',$2,'preview','sample','application/octet-stream',1)`, otherPurgeUser(t, u.pool), keep)
		log := storageLog(t)
		before := storageSnapshot(t, u.pool)
		if err := u.DeleteAllForUser(t.Context(), id); err == nil || before != storageSnapshot(t, u.pool) || !strings.Contains(log.String(), "file_id=") || strings.Contains(log.String(), path) {
			t.Fatalf("blocked companion: %v %s", err, log)
		}
		checkLibraryFile(t, u.basePath, keep, true)
		checkLibraryFile(t, u.basePath, path, false)
		if err := os.Remove(filepath.Join(u.basePath, keep)); err != nil {
			t.Fatal(err)
		}
		if err := u.DeleteAllForUser(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		checkLibraryFile(t, u.basePath, path+".meta", false)
	}
}

func TestPurgeLongForeignCompanion(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	prefix := id + "/" + strings.Repeat("x", 246)
	foreign := prefix + "e\u0301e\u0301"
	putLibraryFile(t, u.basePath, foreign)
	putLibraryFile(t, u.basePath, prefix+"éé.meta")
	storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES($1,'local',$2,'preview','sample','application/octet-stream',1)`, otherPurgeUser(t, u.pool), foreign)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, u.basePath, foreign, true)
	checkLibraryFile(t, u.basePath, prefix+"éé.meta", false)
}

func TestMigrateStorageClaimNoteOnFailure(t *testing.T) {
	u, _, _ := purgeFixture(t, "s3", 1)
	registerS3File(t, u.pool, otherPurgeUser(t, u.pool), "missing/file")
	log := storageLog(t)
	base := t.TempDir()
	err := runMigrateStorage(t.Context(), u.pool, u.s3, NewLocalBackend(base), "local", u.bucketFor, base, nil, nil, false, 1, 1, true, migrateScope{})
	if err == nil || !strings.Contains(log.String(), "keep the original storage accessible") || !strings.Contains(log.String(), "files=1") {
		t.Fatalf("migration error=%v log=%s", err, log)
	}
}

func TestPurgeDirectoryFailureLimit(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	other := otherPurgeUser(t, u.pool)
	// Each directory has a file whose alternative spelling will become
	// inaccessible after the inventory. Empty subdirectories can be removed.
	for i := range 10 {
		dir := fmt.Sprintf("group/%d", i)
		putLibraryFile(t, u.basePath, dir+"/file")
		if err := os.Mkdir(filepath.Join(u.basePath, dir, "empty"), 0700); err != nil {
			t.Fatal(err)
		}
		storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES($1,'local',$2,'preview','sample','application/octet-stream',1)`, other, strings.ToUpper(dir)+"/file")
	}
	storageSQL(t, u.pool, "UPDATE users SET library_dir_name='group' WHERE id=$1", id)
	log := storageLog(t)
	err := u.deleteAccountFiles(t.Context(), id, func(step string) {
		if step == "marker created" {
			putLibraryFile(t, u.basePath, "GROUP")
		}
	})
	if err == nil || !strings.Contains(err.Error(), "ten consecutive") || !strings.Contains(log.String(), "not a directory") || strings.Contains(log.String(), "network") {
		t.Fatalf("outcome %v, log %s", err, log)
	}
}

func TestPurgeLocalMarkerHint(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	putLibraryFile(t, u.basePath, markerDir+"/"+id)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || strings.Contains(err.Error(), "bucket") || !strings.Contains(err.Error(), "former storage location") {
		t.Fatalf("local hint: %v", err)
	}
}

func TestPurgeLookupCounts(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 2)
	s.intercept = func(method, key string) int {
		if method == "HEAD" && strings.HasPrefix(key, "files/"+id+"/") {
			return 403
		}
		return 0
	}
	log := storageLog(t)
	err := u.DeleteAllForUser(t.Context(), id)
	if err == nil || strings.Count(log.String(), "library cleanup failed") != 1 || !strings.Contains(log.String(), "user_id="+id) || !strings.Contains(log.String(), "denied=2") || strings.Contains(log.String(), "file_id=") {
		t.Fatalf("lookup: %v, %s", err, log)
	}
}

func TestPurgeFileParentReason(t *testing.T) {
	base := t.TempDir()
	putLibraryFile(t, base, "entry")
	_, err := os.Lstat(filepath.Join(base, "entry", "child"))
	if err == nil {
		t.Fatal("expected a file in place of a directory")
	}
	log := storageLog(t)
	p := accountPurge{user: uuid.NewString()}
	p.logFailure(&purgePlace{backend: "local"}, "", "inspect path", err)
	if !strings.Contains(log.String(), "not a directory") || strings.Contains(log.String(), "network") || strings.Contains(log.String(), base) {
		t.Fatal(log.String())
	}
}

func TestPurgeSharedTransferRoot(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 0)
	other := uuid.NewString()
	storageSQL(t, u.pool, "UPDATE users SET library_dir_name='transfer'")
	storageSQL(t, u.pool, "INSERT INTO users(id) VALUES ($1)", other)
	u.LibraryDirs = LibraryDirs{"original/../transfer/exports", "./transfer/imports"}
	keep := "files/transfer/exports/" + other + "/archive.zip"
	remove := "files/gear/" + id + "/item"
	s.objects.Store(keep, true)
	s.objects.Store(remove, true)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.objects.Load(keep); !ok {
		t.Fatal("other account transfer missing")
	}
	if _, ok := s.objects.Load(remove); ok {
		t.Fatal("own legacy object remains")
	}
}
