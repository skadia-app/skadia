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

func TestPurgeVersionChain(t *testing.T) {
	for _, stop := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(stop), func(t *testing.T) {
			u, id, _ := purgeFixture(t, "local", 41)
			storageSQL(t, u.pool, `WITH chain AS (SELECT id,lag(id) OVER(ORDER BY id) AS newer FROM user_files)
    UPDATE user_files f SET replaced_by=chain.newer,status='archived' FROM chain
    WHERE f.id=chain.id AND chain.newer IS NOT NULL`)
			for i := 1; i <= 41; i++ {
				putLibraryFile(t, u.basePath, purgeKey(id, i))
			}
			batches := 0
			type crash struct{}
			func() {
				defer func() {
					if v := recover(); v != nil && v != (crash{}) {
						panic(v)
					}
				}()
				if err := u.deleteAccountFiles(t.Context(), id, func(step string) {
					if step == "registrations removed" {
						batches++
						if batches == stop {
							panic(crash{})
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
			}()
			if stop > 0 {
				if batches != stop || strings.Count(storageSnapshot(t, u.pool), "storage_path") != 41-20*stop {
					t.Fatal("wrong batch boundary")
				}
				checkLibraryFile(t, u.basePath, purgeKey(id, 41), false)
				if err := u.DeleteAllForUser(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
			if storageSnapshot(t, u.pool) != "" {
				t.Fatal("registrations remain")
			}
		})
	}
}

func TestPurgePublishedMarker(t *testing.T) {
	for _, step := range []string{"pending marker created", "pending marker written", "marker staged", "marker renamed", "marker directory synced", "marker created"} {
		t.Run(step, func(t *testing.T) {
			u, id, _ := purgeFixture(t, "local", 1)
			key := purgeKey(id, 1)
			putLibraryFile(t, u.basePath, key)
			interruptPurge(t, u, id, step)
			checkLibraryFile(t, u.basePath, key, true)
			name, pending := markerDir+"/"+id, markerDir+"/.pending-"+id
			if strings.HasPrefix(step, "pending") || step == "marker staged" {
				checkLibraryFile(t, u.basePath, name, false)
				name = pending
			} else {
				checkLibraryFile(t, u.basePath, pending, false)
			}
			data, err := os.ReadFile(filepath.Join(u.basePath, name))
			want := "skadia-purge-v1\n" + markerDir + "/" + id + "\nlocal\n\n"
			if step == "pending marker created" {
				want = ""
			}
			if err != nil || string(data) != want {
				t.Fatalf("marker %q, error %v", data, err)
			}
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			checkLibraryFile(t, u.basePath, markerDir, false)
		})
	}
}

func TestPurgeSyncsExistingMarker(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	interruptPurge(t, u, id, "marker renamed")
	var synced int
	if err := u.deleteAccountFiles(t.Context(), id, func(event string) {
		if event == "marker directory synced" {
			synced++
		}
		if event == "file removed" && synced != 3 {
			t.Errorf("removed a file after %d directory syncs", synced)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPurgeUnrelatedLink(t *testing.T) {
	for _, dest := range []string{"unrelated", "current", "former", "former.meta", "missing", "other-link", "file/child", "closed/target"} {
		t.Run(dest, func(t *testing.T) {
			u, id, _ := purgeFixture(t, "local", 2)
			storageSQL(t, u.pool, "UPDATE user_files SET storage_path='former' WHERE storage_path=$1", purgeKey(id, 2))
			for _, name := range []string{purgeKey(id, 1), id + "/extra", "former", "former.meta", "unrelated", "file", "closed/target"} {
				putLibraryFile(t, u.basePath, name)
			}
			if dest == "current" {
				dest = id + "/extra"
			}
			if dest == "closed/target" {
				dir := filepath.Join(u.basePath, "closed")
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			}
			storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
    VALUES($1,'local','other-link','preview','sample','application/octet-stream',1)`, otherPurgeUser(t, u.pool))
			for _, suffix := range []string{"", ".meta", ".meta.json"} {
				if err := os.Symlink(dest, filepath.Join(u.basePath, "other-link"+suffix)); err != nil {
					t.Fatal(err)
				}
			}
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"", ".meta", ".meta.json"} {
				if got, err := os.Readlink(filepath.Join(u.basePath, "other-link"+suffix)); err != nil || got != dest {
					t.Fatalf("foreign link %q changed: %q, %v", suffix, got, err)
				}
			}
			checkLibraryFile(t, u.basePath, "unrelated", true)
			for _, key := range []string{id, "former", "former.meta", markerDir} {
				checkLibraryFile(t, u.basePath, key, false)
			}
		})
	}
}

func TestPurgePreviousMount(t *testing.T) {
	for _, backend := range []string{"local", "s3"} {
		t.Run(backend, func(t *testing.T) {
			u, id, s := purgeFixture(t, backend, 1)
			other := otherPurgeUser(t, u.pool)
			for _, path := range []string{id + "/item", "_temp/" + id + "/file"} {
				storageSQL(t, u.pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
      VALUES($1,$2,$3,'activity','sample','application/octet-stream',1)`, other, backend, filepath.Join(t.TempDir(), path))
				for _, suffix := range []string{"", ".meta", ".meta.json"} {
					if backend == "local" {
						putLibraryFile(t, u.basePath, path+suffix)
					} else {
						s.objects.Store("files/"+path+suffix, true)
					}
				}
			}
			if backend == "local" {
				putLibraryFile(t, u.basePath, purgeKey(id, 1))
			} else {
				s.objects.Store("files/"+purgeKey(id, 1), true)
			}
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{id + "/item", "_temp/" + id + "/file"} {
				for _, suffix := range []string{"", ".meta", ".meta.json"} {
					if backend == "local" {
						checkLibraryFile(t, u.basePath, path+suffix, true)
					} else if _, ok := s.objects.Load("files/" + path + suffix); !ok {
						t.Errorf("missing %s%s", path, suffix)
					}
				}
			}
		})
	}
}

func TestPurgeRemountedLibrary(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	key := purgeKey(id, 1)
	putLibraryFile(t, u.basePath, key)
	storageSQL(t, u.pool, "UPDATE user_files SET storage_path=$1", filepath.Join(u.basePath, key))
	interruptPurge(t, u, id, "marker created")
	next := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(u.basePath, next); err != nil {
		t.Fatal(err)
	}
	u.basePath = next
	u.local = NewLocalBackend(next)
	if err := u.DeleteAllForUser(t.Context(), id); err == nil || !strings.Contains(err.Error(), "outside library") {
		t.Fatalf("outside path accepted: %v", err)
	}
	checkLibraryFile(t, next, key, true)
	log := storageLog(t)
	u.AllowStorageMismatch = true
	if err := u.DeleteAllForUser(t.Context(), id); err != nil || !strings.Contains(log.String(), "registrations=1") {
		t.Fatalf("override: %v %s", err, log)
	}
}

func TestPurgeLocalByteNames(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	putLibraryFile(t, u.basePath, id+"/\xff/file")
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, u.basePath, id, false)
}

func TestPurgeTornResponse(t *testing.T) {
	for _, permanent := range []bool{false, true} {
		t.Run(fmt.Sprint(permanent), func(t *testing.T) {
			u, id, s := purgeFixture(t, "s3", 20)
			storageSQL(t, u.pool, "UPDATE user_files SET storage_path=replace(storage_path,$1,'former')", id)
			for i := 1; i <= 20; i++ {
				s.objects.Store("files/"+purgeKey("former", i), true)
			}
			var attempts atomic.Int32
			s.tearResponse = func() bool { return attempts.Add(1) == 1 || permanent }
			before := storageSnapshot(t, u.pool)
			err := u.DeleteAllForUser(t.Context(), id)
			if attempts.Load() < 2 {
				t.Fatal("lost response was not retried")
			}
			if !permanent {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), "ten consecutive") || before != storageSnapshot(t, u.pool) {
				t.Fatalf("failed request: %v", err)
			}
			s.tearResponse = nil
			if err := u.DeleteAllForUser(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPurgePlainMarkerPut(t *testing.T) {
	u, id, s := purgeFixture(t, "s3", 1)
	s.objects.Store("files/"+purgeKey(id, 1), true)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
}

func TestPurgePendingMarker(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	putLibraryFile(t, u.basePath, purgeKey(id, 1))
	foreign := markerDir + "/.pending-" + uuid.NewString()
	pending := markerDir + "/.pending-" + id
	putLibraryFile(t, u.basePath, pending)
	putLibraryFile(t, u.basePath, foreign)
	interruptPurge(t, u, id, "pending marker removed")
	checkLibraryFile(t, u.basePath, pending, false)
	interruptPurge(t, u, id, "marker staged")
	checkLibraryFile(t, u.basePath, purgeKey(id, 1), true)
	checkLibraryFile(t, u.basePath, markerDir+"/"+id, false)
	entries, err := os.ReadDir(filepath.Join(u.basePath, markerDir))
	if err != nil || len(entries) != 2 {
		t.Fatalf("pending files=%d error=%v", len(entries), err)
	}
	interruptPurge(t, u, id, "marker created")
	putLibraryFile(t, u.basePath, pending)
	if err := u.DeleteAllForUser(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	checkLibraryFile(t, u.basePath, foreign, true)
	entries, err = os.ReadDir(filepath.Join(u.basePath, markerDir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("remaining files=%d error=%v", len(entries), err)
	}
}

func TestPurgePendingMarkerLink(t *testing.T) {
	u, id, _ := purgeFixture(t, "local", 1)
	key := purgeKey(id, 1)
	putLibraryFile(t, u.basePath, key)
	putLibraryFile(t, u.basePath, markerDir+"/target")
	name := filepath.Join(u.basePath, markerDir, ".pending-"+id)
	if err := os.Symlink("target", name); err != nil {
		t.Fatal(err)
	}
	if err := u.DeleteAllForUser(t.Context(), id); err == nil {
		t.Fatal("accepted pending link")
	}
	if target, err := os.Readlink(name); err != nil || target != "target" {
		t.Fatal("pending link changed")
	}
	checkLibraryFile(t, u.basePath, key, true)
	checkLibraryFile(t, u.basePath, markerDir+"/target", true)
	checkLibraryFile(t, u.basePath, markerDir+"/"+id, false)
}
