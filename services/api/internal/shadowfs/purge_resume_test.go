package shadowfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

// Each attempt starts with a fresh registry and storage. Stop inside a
// multi-object request too, after each key that actually existed.
func TestPurgeCrashAtEveryMutation(t *testing.T) {
	for _, mode := range []string{"local", "s3", "both"} {
		for _, wrong := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replacement=%t", mode, wrong), func(t *testing.T) {
				for step := 1; ; step++ {
					var finished bool
					if !t.Run(fmt.Sprint(step), func(t *testing.T) {
						finished = crashAndResume(t, mode, int32(step), wrong)
					}) {
						return
					}
					if finished {
						t.Logf("%s: %d interruption points", mode, step-1)
						return
					}
				}
			})
		}
	}
}

func crashAndResume(t *testing.T, mode string, step int32, wrong bool) bool {
	u, id, objects := purgeFixture(t, "local", 0)
	if mode == "s3" {
		u.local = nil
		u.basePath = ""
		u.target.Store("s3")
	}
	if mode != "local" {
		u.s3 = objects.backend(t)
		u.s3BucketDefault = "files"
		u.s3BucketMedia = "media"
	}
	var n atomic.Int32
	objects.afterDelete = func(key string) bool { return !strings.Contains(key, "/"+markerDir+"/") && n.Add(1) == step }
	for _, backend := range []string{"local", "s3"} {
		if backend != mode && mode != "both" {
			continue
		}
		for i := range 5 {
			key := fmt.Sprintf("%s/%s-%d", id, backend, i)
			kind, bucket := "activity", "files"
			if i == 3 {
				key = "former/" + backend
			}
			if i == 4 && backend == "s3" {
				kind, bucket = "media", "media"
			}
			storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
    VALUES($1,$2,$3,$4,'sample','application/octet-stream',6)`, id, backend, key, kind)
			for _, suffix := range []string{"", ".meta", ".meta.json"} {
				if backend == "local" {
					putLibraryFile(t, u.basePath, key+suffix)
				} else {
					objects.objects.Store(bucket+"/"+key+suffix, true)
				}
			}
		}
	}
	type crash struct{}
	var stopped bool
	func() {
		defer func() {
			if v := recover(); v != nil {
				if v != (crash{}) {
					panic(v)
				}
				stopped = true
			}
		}()
		if err := u.deleteAccountFiles(t.Context(), id, func(event string) {
			if event != "objects removed" {
				n.Add(1)
			}
			if n.Load() == step {
				panic(crash{})
			}
		}); err != nil {
			t.Fatal(err)
		}
	}()
	if stopped {
		if err := u.CheckStorage(t.Context(), StorageCheck{}); err != nil {
			t.Fatalf("startup after interruption: %v", err)
		}
		if wrong {
			before := storageSnapshot(t, u.pool)
			for _, replacement := range []string{"missing", "empty", "old"} {
				base := t.TempDir()
				if replacement == "missing" {
					base = filepath.Join(base, "missing")
				}
				other := &purgeObjects{}
				if replacement == "missing" {
					other.intercept = func(string, string) int { return 403 }
				}
				if replacement == "old" {
					putLibraryFile(t, base, id+"/local-0")
					other.objects.Store("files/"+id+"/s3-0", true)
				}
				wrong := NewUnifiedShadowFS(u.pool, nil, nil, u.target.Load().(string), base, nil, nil, 1, 0, "files", "", "media")
				if u.local != nil {
					wrong.local = NewLocalBackend(base)
				}
				if u.s3 != nil {
					wrong.s3 = other.backend(t)
				}
				err := wrong.DeleteAllForUser(t.Context(), id)
				if before != "" && (err == nil || before != storageSnapshot(t, u.pool)) {
					t.Fatalf("%s storage accepted: %v", replacement, err)
				}
			}
		}
		if err := u.DeleteAllForUser(t.Context(), id); err != nil {
			t.Fatalf("retry on original: %v", err)
		}
	}
	if storageSnapshot(t, u.pool) != "" {
		t.Fatal("registration remains")
	}
	objects.objects.Range(func(k, v any) bool { t.Errorf("object %v remains", k); return true })
	if u.local != nil {
		entries, err := os.ReadDir(u.basePath)
		if err != nil || len(entries) > 0 {
			t.Fatalf("library not empty: %v, %v", entries, err)
		}
	}
	return !stopped
}

func TestPurgeDuplicateRegistrations(t *testing.T) {
	for _, alias := range []bool{false, true} {
		u, id, _ := purgeFixture(t, "local", 2)
		key := purgeKey(id, 1)
		other := key + ".meta"
		if alias {
			other = filepath.Join(u.basePath, key)
		}
		storageSQL(t, u.pool, "UPDATE user_files SET storage_path=$1 WHERE storage_path=$2", other, purgeKey(id, 2))
		for _, suffix := range []string{"", ".meta", ".meta.json", ".meta.meta.json"} {
			if !alias || suffix != ".meta.meta.json" {
				putLibraryFile(t, u.basePath, key+suffix)
			}
		}
		second := id + "/PRIVATE-KEY-1"
		if err := os.Link(filepath.Join(u.basePath, key), filepath.Join(u.basePath, second)); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
		interruptPurge(t, u, id, "file removed")
		if err := u.DeleteAllForUser(t.Context(), id); err != nil || storageSnapshot(t, u.pool) != "" {
			t.Fatalf("resume: %v", err)
		}
		checkLibraryFile(t, u.basePath, id, false)
	}
}

func interruptPurge(t *testing.T, u *UnifiedShadowFS, id, event string) {
	t.Helper()
	type crash struct{}
	defer func() {
		if v := recover(); v != (crash{}) {
			t.Fatalf("did not interrupt at %q: %v", event, v)
		}
	}()
	err := u.deleteAccountFiles(t.Context(), id, func(kind string) {
		if event == kind {
			panic(crash{})
		}
	})
	t.Fatalf("uninterrupted run: %v", err)
}

func TestPurgeForeignLinksBeforeMutation(t *testing.T) {
	for _, link := range []string{"parent", "", ".meta", ".meta.json"} {
		t.Run(link, func(t *testing.T) {
			u, id, _ := purgeFixture(t, "local", 1)
			target := purgeKey(id, 1)
			putLibraryFile(t, u.basePath, target)
			putLibraryFile(t, u.basePath, id+"/a")
			registered := id + "/z"
			path, dest := registered+link, target
			if link == "parent" {
				registered = "alias/private-key-1"
				path, dest = "alias", id
			}
			storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
     VALUES($1,'local',$2,'preview','sample','application/octet-stream',6)`, otherPurgeUser(t, u.pool), registered)
			if err := os.Symlink(filepath.Join(u.basePath, dest), filepath.Join(u.basePath, path)); err != nil {
				t.Fatal(err)
			}
			before := storageSnapshot(t, u.pool)
			log := storageLog(t)
			if err := u.DeleteAllForUser(t.Context(), id); err == nil || storageSnapshot(t, u.pool) != before {
				t.Fatal("unsafe link accepted")
			}
			if !strings.Contains(log.String(), "user_id="+id) || !strings.Contains(log.String(), "file_id=") || (link != "parent" && !strings.Contains(log.String(), "registered link")) || strings.Contains(log.String(), registered) {
				t.Fatal(log.String())
			}
			checkLibraryFile(t, u.basePath, ".skadia", false)
			checkLibraryFile(t, u.basePath, target, true)
			checkLibraryFile(t, u.basePath, id+"/a", true)
		})
	}
}

func TestPurgeClaimedReaders(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	fileID := uuid.MustParse("00000000-0000-0000-0000-000000000001").String()
	path := purgeKey(id, 1)
	key := id + "/activity-" + uuid.NewString() + ".meta"
	putLibraryFile(t, u.basePath, path)
	storageSQL(t, u.pool, "UPDATE users SET purge_started_at=NULL")
	loc := storageLocation{backend: "local"}
	sample, err := u.sampleFiles(t.Context(), loc, []string{"activity"})
	if err != nil || len(sample) != 1 {
		t.Fatal("expected one candidate")
	}
	storageSQL(t, u.pool, "UPDATE users SET purge_started_at=now()")
	stable, err := u.unchangedMissing(t.Context(), loc, sample, lookupCache{sample[0]: lookupMissing})
	if err != nil || len(stable) != 0 {
		t.Fatalf("re-read: %v, %v", stable, err)
	}
	if files, err := u.sampleFiles(t.Context(), loc, []string{"activity"}); err != nil || len(files) > 0 {
		t.Fatal("claimed file sampled")
	}
	if inventory, err := u.inventory(t.Context(), ""); err != nil || len(inventory) > 0 {
		t.Fatal("claimed file inventoried")
	}
	if _, err := u.Get(t.Context(), id, fileID); err == nil {
		t.Fatal("claimed file read")
	}
	if _, err := u.Resolve(t.Context(), id, fileID); err == nil {
		t.Fatal("claimed file resolved")
	}
	before := storageSnapshot(t, u.pool)
	if err := RunRepairRegistry(t.Context(), u.pool, u.local, nil, nil); err != nil || before != storageSnapshot(t, u.pool) {
		t.Fatalf("registry repair: %v", err)
	}
	if rows, err := u.List(t.Context(), id, nil); err != nil || len(rows) != 0 {
		t.Fatalf("exportable files=%d error=%v", len(rows), err)
	}
	if err := u.PutCompanion(t.Context(), id, fileID, ".meta", []byte("sample")); err == nil {
		t.Fatal("companion accepted")
	}
	if err := u.PutCompanionAt(t.Context(), key, []byte("sample")); err == nil {
		t.Fatal("path companion accepted")
	}
	checkLibraryFile(t, u.basePath, path+".meta", false)
	checkLibraryFile(t, u.basePath, key, false)
	storageSQL(t, u.pool, "UPDATE users SET purge_started_at=NULL")
	if err := u.PutCompanion(t.Context(), id, fileID, ".meta", []byte("sample")); err != nil {
		t.Fatal(err)
	}
	if err := u.PutCompanionAt(t.Context(), key, []byte("sample")); err != nil {
		t.Fatal(err)
	}
}
