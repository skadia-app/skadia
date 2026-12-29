package shadowfs

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// LIKE INCLUDING ALL omits foreign keys. Rebind the migrated constraints
// to this connection's temporary tables, including the version chain.
func purgeForeignKeys(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	storageSQL(t, pool, `DO $$ DECLARE fk text; BEGIN
 FOR fk IN SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid='public.user_files'::regclass AND contype='f'
 LOOP EXECUTE 'ALTER TABLE pg_temp.user_files ADD ' || replace(fk,'public.','pg_temp.'); END LOOP;
 END $$`)
}
func otherPurgeUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	storageSQL(t, pool, "INSERT INTO users(id) VALUES ($1)", id)
	return id
}

func purgeFixture(t *testing.T, backend string, n int) (*UnifiedShadowFS, string, *purgeObjects) {
	t.Helper()
	pool := storageTestPool(t)
	user := storageFiles(t, pool, backend, "activity", n)
	storageSQL(t, pool, `CREATE TEMP TABLE users(id uuid PRIMARY KEY, library_dir_name text, purge_started_at timestamptz, username text)`)
	storageSQL(t, pool, `INSERT INTO users VALUES ($1,NULL,now(),'sample')`, user)
	purgeForeignKeys(t, pool)
	s := &purgeObjects{}
	store := NewUnifiedShadowFS(pool, nil, s.backend(t), "s3", "", nil, nil, 0, "files", "", "")
	if backend == "local" {
		store, _ = testUnifiedStore(t, pool)
	}
	return store, user, s
}

func purgeKey(user string, n int) string { return fmt.Sprintf("%s/private-key-%d", user, n) }

func TestPurgeDeniedObject(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 3)
	key := "files/" + purgeKey(id, 2)
	for i := 1; i <= 3; i++ {
		s.objects.Store("files/"+purgeKey(id, i), true)
	}
	storageSQL(t, u.pool, `UPDATE user_files SET status='archived' WHERE storage_path=$1`, purgeKey(id, 2))
	var denied atomic.Bool
	denied.Store(true)
	var deletes atomic.Int32
	s.intercept = func(method, k string) int {
		if method == http.MethodDelete {
			deletes.Add(1)
			if k == key && denied.Load() {
				return 403
			}
		}
		return 0
	}
	err := u.DeleteAllForUser(t.Context(), id)
	if err == nil || strings.Contains(err.Error(), id) {
		t.Fatalf("delete outcome: %v", err)
	}
	var status string
	if err := u.pool.QueryRow(t.Context(), `SELECT status FROM user_files WHERE storage_path=$1`, purgeKey(id, 2)).Scan(&status); err != nil || status != "archived" {
		t.Fatalf("status %s, error %v", status, err)
	}
	for i := 1; i <= 3; i++ {
		if _, ok := s.objects.Load("files/" + purgeKey(id, i)); ok != (i == 2) {
			t.Fatalf("object %d present=%v", i, ok)
		}
	}
	denied.Store(false)
	if strings.Count(storageSnapshot(t, u.pool), "storage_path") != 3 {
		t.Error("incomplete prefix sweep retired registrations")
	}
	if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
		t.Fatalf("retry: %v", err)
	}
}

func TestPurgeLibraryWithoutRoot(t *testing.T) {
	pool := testdb.Open(t)
	id := createShadowFSTestUser(t, pool)
	base := filepath.Join(t.TempDir(), "absent")
	u := NewUnifiedShadowFS(pool, NewLocalBackend(base), nil, "local", base, nil, nil, 0, "", "", "")
	storageSQL(t, pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES ($1,'local',$2,'activity','sample.fit','application/octet-stream',1)`, id, id+"/sample.fit")
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Error("expected missing library error")
	}
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE user_id=$1 AND status='active'`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("registrations %d, error %v", n, err)
	}
}

func TestPurgeCompanionRetry(t *testing.T) {
	for _, suffix := range []string{".meta", ".meta.json"} {
		t.Run(suffix, func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", 3)
			key := "files/" + purgeKey(id, 3) + suffix
			s.objects.Store(key, true)
			for i := 1; i <= 2; i++ {
				s.objects.Store("files/"+purgeKey(id, i), true)
			}
			var deny atomic.Bool
			deny.Store(true)
			s.intercept = func(method, k string) int {
				if method == "DELETE" && k == key && deny.Load() {
					return 403
				}
				return 0
			}
			if err := u.DeleteAllForUser(t.Context(), id); err == nil {
				t.Fatal("expected companion failure")
			}
			snapshot := storageSnapshot(t, u.pool)
			if strings.Count(snapshot, "storage_path") != 3 || !strings.Contains(snapshot, "active") {
				t.Fatal(snapshot)
			}
			deny.Store(false)
			if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
				t.Fatalf("companion retry: %v", err)
			}
			if _, ok := s.objects.Load(key); ok {
				t.Fatal("companion remains")
			}
		})
	}
}

func TestPurgeStorageEvidence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		n            int
		present      func(int) bool
		status, kind string
		denied, ok   bool
	}{
		{"no records", 0, nil, "", "", false, true},
		{"empty", 1, nil, "", "", false, false},
		{"archived", 1, nil, "archived", "", false, false},
		{"previews", 2, nil, "", "preview", false, true},
		{"one interrupted batch", 20, nil, "purging", "", false, false},
		{"larger interrupted batch", 21, nil, "purging", "", false, false},
		{"no older files", 10, func(i int) bool { return i > 5 }, "", "", false, false},
		{"no recent files", 10, func(i int) bool { return i <= 5 }, "", "", false, false},
		{"uncertain", 1, nil, "", "", true, false},
		{"a few missing", 12, func(i int) bool { return i%4 != 0 }, "", "", false, true},
		{"complete", 12, func(i int) bool { return true }, "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", tc.n)
			if tc.status != "" {
				storageSQL(t, u.pool, "UPDATE user_files SET status=$1", tc.status)
			}
			if tc.kind != "" {
				storageSQL(t, u.pool, "UPDATE user_files SET file_type=$1", tc.kind)
			}
			for i := 1; i <= tc.n; i++ {
				if tc.present != nil && tc.present(i) {
					s.objects.Store("files/"+purgeKey(id, i), true)
				}
			}
			if tc.denied {
				s.intercept = func(method, key string) int {
					if method == "HEAD" {
						return 403
					}
					return 0
				}
			}
			extra := "files/" + id + "/extra"
			s.objects.Store(extra, true)
			before := storageSnapshot(t, u.pool)
			err := u.DeleteAllForUser(t.Context(), id)
			if (err == nil) != tc.ok {
				t.Fatalf("outcome: %v", err)
			}
			if _, ok := s.objects.Load(extra); ok == tc.ok {
				t.Fatal("unexpected prefix cleanup")
			}
			if !tc.ok && before != storageSnapshot(t, u.pool) {
				t.Fatal("changed registry without proof")
			}
			if tc.ok && storageSnapshot(t, u.pool) != "" {
				t.Fatal("registry not empty")
			}
		})
	}
}

func TestPurgeAccountEvidence(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	for i := range 5 {
		path := purgeKey(uuid.NewString(), i)
		putLibraryFile(t, u.basePath, path)
		storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes) VALUES($2,'local',$1,'activity','sample.fit','application/octet-stream',1)`, path, otherPurgeUser(t, u.pool))
	}
	before := storageSnapshot(t, u.pool)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("missing account folder accepted")
	}
	j := NewReconcileJob(u.pool, u.local, nil, u.basePath, nil, nil, nil)
	if err := j.checkDanglingRecords(t.Context(), &ReconcileResult{}); err != nil {
		t.Fatal(err)
	}
	if before != storageSnapshot(t, u.pool) {
		t.Fatal("registry changed")
	}
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeAbsolutePaths(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 2)
	outside := filepath.Join(t.TempDir(), "other.fit")
	if err := os.WriteFile(outside, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	inside := purgeKey(id, 1)
	putLibraryFile(t, u.basePath, inside)
	storageSQL(t, u.pool, `UPDATE user_files SET storage_path=CASE WHEN storage_path=$1 THEN $2 ELSE $3 END`, inside, filepath.Join(u.basePath, inside), outside)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("expected outside path error")
	}
	checkLibraryFile(t, u.basePath, inside, true)
	storageSQL(t, u.pool, `UPDATE user_files SET user_id=$2 WHERE storage_path=$1`, outside, otherPurgeUser(t, u.pool))
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, u.basePath, inside, false)
	storageSQL(t, u.pool, `UPDATE user_files SET user_id=$1`, id)
	u.AllowStorageMismatch = true
	if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
		t.Fatal(err)
	}
	checkLibraryFile(t, filepath.Dir(outside), "other.fit", true)
}

func TestPurgeConfiguredStorage(t *testing.T) {
	for _, tc := range []string{"unavailable", "swapped", "prefix", "both", "local replaced", "export only", "unconfigured", "override unavailable", "override empty", "maintenance", "object storage only", "other account"} {
		t.Run(tc, func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", 1)
			u.basePath = t.TempDir()
			u.local = NewLocalBackend(u.basePath)
			remote := "files/" + purgeKey(id, 1)
			local := id + "/track"
			s.objects.Store(remote, true)
			putLibraryFile(t, u.basePath, local)
			storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES ($1,'local',$2,'activity','sample.fit','application/octet-stream',1)`, id, local)
			var deletes atomic.Int32
			var changed atomic.Bool
			s.intercept = func(method, k string) int {
				if method == "DELETE" {
					deletes.Add(1)
				}
				switch tc {
				case "unavailable", "override unavailable", "export only", "other account":
					if method == "GET" {
						return 403
					}
				case "prefix":
					if method == "DELETE" && strings.HasSuffix(k, "extra") {
						return 403
					}
				case "local replaced":
					if method == "DELETE" && strings.HasSuffix(k, "extra") && changed.CompareAndSwap(false, true) {
						dir := u.basePath
						if err := os.Rename(dir, filepath.Join(t.TempDir(), "saved")); err != nil {
							t.Error(err)
						}
						if err := os.Mkdir(dir, 0700); err != nil {
							t.Error(err)
						}
					}
				}
				return 0
			}
			wantOK := false
			switch tc {
			case "both":
				wantOK = true
			case "maintenance":
				storageSQL(t, u.pool, `INSERT INTO system_flags(key,value,expires_at) VALUES('maintenance_mode','sample',now()+interval '1 hour')`)
			case "prefix", "local replaced":
				s.objects.Store("files/"+id+"/extra", true)
			case "override unavailable":
				u.AllowStorageMismatch = true
			case "override empty":
				s.objects.Delete(remote)
				u.AllowStorageMismatch = true
				wantOK = true
			case "swapped":
				u.s3BucketActivity = "photos"
				u.s3BucketMedia = "files"
			case "export only":
				storageSQL(t, u.pool, "DELETE FROM user_files WHERE storage_backend='s3'")
				wantOK = true
			case "other account":
				storageSQL(t, u.pool, "UPDATE user_files SET user_id=$1 WHERE storage_backend='s3'", otherPurgeUser(t, u.pool))
			case "unconfigured":
				u.s3 = nil
			case "object storage only":
				storageSQL(t, u.pool, "DELETE FROM user_files WHERE storage_backend='local'")
				u.basePath = filepath.Join(u.basePath, "absent")
				u.local = NewLocalBackend(u.basePath)
				wantOK = true
			}
			before := storageSnapshot(t, u.pool)
			err := u.DeleteAllForUser(t.Context(), id)
			if (err == nil) != wantOK {
				t.Fatalf("outcome: %v", err)
			}
			if wantOK {
				if storageSnapshot(t, u.pool) != "" {
					t.Fatal("registry not empty")
				}
				if tc == "both" {
					checkLibraryFile(t, u.basePath, local, false)
					if _, ok := s.objects.Load(remote); ok {
						t.Error("remote object remains")
					}
				}
				return
			}
			if tc == "prefix" {
				if !strings.Contains(storageSnapshot(t, u.pool), purgeKey(id, 1)) {
					t.Fatal("lost registration after failed prefix sweep")
				}
				return
			}
			if changed.Load() {
				if !strings.Contains(storageSnapshot(t, u.pool), local) {
					t.Fatal("lost local registration")
				}
				return
			}
			if storageSnapshot(t, u.pool) != before {
				t.Fatal("registry changed")
			}
			checkLibraryFile(t, u.basePath, local, true)
			if deletes.Load() != 0 && tc != "prefix" {
				t.Fatal("deleted before verification")
			}
			if tc == "unconfigured" || tc == "maintenance" {
				u.AllowStorageMismatch = tc == "unconfigured"
				storageSQL(t, u.pool, "DELETE FROM system_flags WHERE key='maintenance_mode'")
				if err := u.DeleteAllForUser(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPurgeRegistryMaintenance(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 3)
	storageSQL(t, u.pool, `UPDATE user_files SET status='purging' WHERE storage_path=$1`, purgeKey(id, 1))
	storageSQL(t, u.pool, `UPDATE user_files SET status='archived' WHERE storage_path=$1`, purgeKey(id, 2))
	before := storageSnapshot(t, u.pool)
	j := NewReconcileJob(u.pool, nil, u.s3, "", u.bucketFor, nil, nil)
	if err := j.checkS3Dangling(t.Context(), &ReconcileResult{}); err != nil {
		t.Fatal(err)
	}
	log := storageLog(t)
	base := t.TempDir()
	for _, dry := range []bool{false, true} {
		if err := runMigrateStorage(t.Context(), u.pool, u.s3, NewLocalBackend(base), "local", u.bucketFor, base, nil, nil, dry, 1, 1, true, migrateScope{userID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(log.String(), "files=3") || !strings.Contains(log.String(), "keep the original storage accessible") {
		t.Fatal(log.String())
	}
	if storageSnapshot(t, u.pool) != before {
		t.Fatal("maintenance changed the registry")
	}
	s.objects.Store("files/"+purgeKey(id, 2), true)
	s.objects.Store("files/"+purgeKey(id, 3), true)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeEmptyLocalStorage(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 3)
	storageSQL(t, u.pool, `UPDATE user_files SET status='purging' WHERE storage_path=$1`, purgeKey(id, 1))
	before := storageSnapshot(t, u.pool)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("empty folder accepted")
	}
	j := NewReconcileJob(u.pool, u.local, nil, u.basePath, nil, nil, nil)
	if _, err := j.Run(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if storageSnapshot(t, u.pool) != before {
		t.Fatal("registry changed")
	}
}

func TestPurgeOldParentBeforeRegistry(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	storageSQL(t, u.pool, "UPDATE user_files SET storage_path='former/dir/track.fit'")
	putLibraryFile(t, u.basePath, "former/dir/track.fit")
	storageSQL(t, u.pool, `CREATE FUNCTION pg_temp.block_finish() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'interrupted'; END$$;
 CREATE TRIGGER block_finish BEFORE DELETE ON user_files FOR EACH ROW EXECUTE FUNCTION pg_temp.block_finish()`)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("expected interruption")
	}
	checkLibraryFile(t, u.basePath, "former", false)
	storageSQL(t, u.pool, "DROP TRIGGER block_finish ON user_files")
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeClaimedPathOnlySidecar(t *testing.T) {
	pool := testdb.Open(t)
	id := createShadowFSTestUser(t, pool)
	activity := uuid.NewString()
	storageSQL(t, pool, "INSERT INTO activities(id,user_id,sport_type,started_at) VALUES($1,$2,'cycling',now())", activity, id)
	storageSQL(t, pool, "UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1", id)
	key := id + "/activity-" + activity + ".meta"
	base, dest := t.TempDir(), t.TempDir()
	putLibraryFile(t, base, key)
	source, target := NewLocalBackend(base), NewLocalBackend(dest)
	scope := migrateScope{userID: id}
	bucket := func(string) string { return "" }
	for _, fn := range []func(context.Context, *pgxpool.Pool, StorageBackend, StorageBackend, func(string) string, migrateScope) (int64, error){validateDryRunPathOnlySidecars, migratePathOnlySidecars} {
		if n, err := fn(t.Context(), pool, source, target, bucket, scope); err != nil || n != 0 {
			t.Errorf("%d claimed sidecars selected: %v", n, err)
		}
	}
	checkLibraryFile(t, dest, key, false)
	j := NewReconcileJob(pool, nil, nil, "", bucket, nil, nil)
	keys, err := j.pathOnlySidecars(t.Context(), []string{activity})
	if _, ok := keys[key]; err != nil || !ok {
		t.Fatalf("reconciliation lost sidecar: %v", err)
	}
}

func TestPurgeAccountWithoutFiles(t *testing.T) {
	pool := testdb.Open(t)
	id := createShadowFSTestUser(t, pool)
	db := &database.DB{Pool: pool}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id) })
	storageSQL(t, pool, `UPDATE users SET deleted_at=now()-interval '31 days',is_active=false WHERE id=$1`, id)
	store, base := testUnifiedStore(t, pool)
	if err := db.DeleteUserData(t.Context(), id, store.DeleteAllForUser); err != nil {
		t.Fatal(err)
	}
	var remains bool
	if err := pool.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM users WHERE id=$1)", id).Scan(&remains); err != nil || remains {
		t.Fatalf("account remains: %v, %v", remains, err)
	}
	checkLibraryFile(t, base, ".skadia", false)
}

func TestPurgeCallbackEndToEnd(t *testing.T) {
	pool := testdb.Open(t)
	id := createShadowFSTestUser(t, pool)
	db := &database.DB{Pool: pool}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id) })
	storageSQL(t, pool, `UPDATE users SET deleted_at=now()-interval '31 days',is_active=false WHERE id=$1`, id)
	s := &purgeObjects{}
	store := NewUnifiedShadowFS(pool, nil, s.backend(t), "s3", "", nil, nil, 0, "files", "", "")
	var deny atomic.Bool
	deny.Store(true)
	for i := 1; i <= 2; i++ {
		path := purgeKey(id, i)
		registerS3File(t, pool, id, path)
		s.objects.Store("files/"+path, true)
	}
	s.intercept = func(method, key string) int {
		if method == "DELETE" && deny.Load() && strings.HasSuffix(key, "-1") {
			return 403
		}
		return 0
	}
	err := db.DeleteUserData(t.Context(), id, store.DeleteAllForUser)
	if err == nil || strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "S3") {
		t.Fatalf("storage result: %v", err)
	}
	var remaining int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files f JOIN users u ON u.id=f.user_id WHERE u.id=$1 AND u.purge_started_at IS NOT NULL AND f.status='active'`, id).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("remaining %d: %v", remaining, err)
	}
	deny.Store(false)
	if err := db.DeleteUserData(t.Context(), id, store.DeleteAllForUser); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM users WHERE id=$1`, id).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("account count %d: %v", remaining, err)
	}
}

func TestPurgeMovedRegistration(t *testing.T) {
	for _, step := range []string{"path", "backend", "revision", "removed"} {
		t.Run(step, func(t *testing.T) {
			pool := testdb.Open(t)
			id := createShadowFSTestUser(t, pool)
			storageSQL(t, pool, "UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1", id)
			objects := &purgeObjects{}
			base := t.TempDir()
			u := NewUnifiedShadowFS(pool, NewLocalBackend(base), objects.backend(t), "s3", base, nil, nil, 0, "files", "", "")
			key := id + "/track.fit"
			fileID := registerS3File(t, pool, id, key)
			objects.objects.Store("files/"+key, true)
			moved := "earlier/moved.fit"
			err := u.deleteAccountFiles(t.Context(), id, func(kind string) {
				event := "marker created"
				if step == "revision" {
					event = "objects removed"
				}
				if kind != event {
					return
				}
				switch step {
				case "path":
					objects.objects.Store("files/"+moved, true)
					storageSQL(t, pool, "UPDATE user_files SET storage_path=$1 WHERE id=$2", moved, fileID)
				case "backend":
					putLibraryFile(t, base, key)
					storageSQL(t, pool, "UPDATE user_files SET storage_backend='local' WHERE id=$1", fileID)
				case "revision":
					storageSQL(t, pool, "UPDATE user_files SET updated_at=clock_timestamp() WHERE id=$1", fileID)
				case "removed":
					storageSQL(t, pool, "DELETE FROM user_files WHERE id=$1", fileID)
				}
			})
			if err == nil || !strings.Contains(err.Error(), "registration changed") {
				t.Fatalf("outcome: %v", err)
			}
			if step == "backend" {
				checkLibraryFile(t, base, key, true)
			}
			if step != "removed" {
				var path string
				if err := pool.QueryRow(t.Context(), "SELECT storage_path FROM user_files WHERE id=$1", fileID).Scan(&path); err != nil || step == "path" && path != moved {
					t.Fatalf("changed file: %q, %v", path, err)
				}
			}
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if _, ok := objects.objects.Load("files/" + moved); ok {
				t.Error("moved object remains")
			}
			checkLibraryFile(t, base, key, false)
		})
	}
}

func TestPurgeConcurrentMaintenance(t *testing.T) {
	u, id, _ := purgeFixture(t, "s3", 1)
	f := missingFile{userID: id, path: purgeKey(id, 1)}
	if err := u.pool.QueryRow(t.Context(), "SELECT id, updated_at FROM user_files WHERE user_id=$1", id).Scan(&f.id, &f.updatedAt); err != nil {
		t.Fatal(err)
	}
	before := storageSnapshot(t, u.pool)
	job := &ReconcileJob{pool: u.pool}
	if removed, err := job.deleteMissing(t.Context(), "s3", f); err != nil || removed {
		t.Fatalf("concurrent delete: %t, %v", removed, err)
	}
	if err := updateMigrRecord(t.Context(), u.pool, migrateRecord{ID: f.id, StorageBackend: "s3", StoragePath: f.path}, "s3", "earlier/new.fit", sha256Hex([]byte(f.path))); err == nil {
		t.Fatal("moved file after claim")
	}
	if before != storageSnapshot(t, u.pool) {
		t.Fatal("concurrent maintenance changed file")
	}
}
