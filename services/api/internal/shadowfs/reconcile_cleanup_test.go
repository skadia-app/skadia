package shadowfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReconcileTempCheckFailureContinues(t *testing.T) {
	pool := testdb.Open(t)
	u, base := testUnifiedStore(t, pool)
	id := createShadowFSTestUser(t, pool)
	storageSQL(t, pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes)
 VALUES ($1,'local','_temp/A/file','activity','sample.fit','application/octet-stream',1)`, id)
	dir := filepath.Join(base, "_temp")
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0700); err != nil {
		t.Fatal(err)
	}
	// The alternative spelling of the parent cannot be traversed.
	for _, name := range []string{"A", "a/file", "z"} {
		full := filepath.Join(dir, name)
		if err := os.WriteFile(full, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		if name != "A" {
			old := time.Now().Add(-40 * 24 * time.Hour)
			if err := os.Chtimes(full, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	j := NewReconcileJob(pool, u.local, nil, base, nil, nil, nil, -1)
	var r ReconcileResult
	if err := j.checkTempCleanup(t.Context(), &r); err == nil || r.TempCleaned != 1 {
		t.Fatalf("count=%d error=%v", r.TempCleaned, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a/file")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "z")); !os.IsNotExist(err) {
		t.Fatal("other file remains")
	}
}

type vanishedTempFile struct{ fs.DirEntry }

func (vanishedTempFile) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

func TestReconcileTempGoneOrBroken(t *testing.T) {
	pool := testdb.Open(t)
	u, base := testUnifiedStore(t, pool)
	job := NewReconcileJob(pool, u.local, nil, base, nil, nil, nil, -1)
	const rel = "_temp/file"
	path := filepath.Join(base, rel)
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-40 * 24 * time.Hour)
	var report ReconcileResult
	log := storageLog(t)
	var info fs.FileInfo
	for _, target := range []string{"missing", "file", t.TempDir()} {
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if err := job.removeStaleTemp(t.Context(), &report, path, rel, old); err != nil {
			t.Error(err)
		}
		var err error
		info, err = os.Lstat(path)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Fatal("link was removed")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	entry := vanishedTempFile{fs.FileInfoToDirEntry(info)}
	if _, found, err := expiredTempFile(base, path, entry, time.Now()); found != nil || err != nil {
		t.Errorf("entry disappeared during walk: %v, %v", found, err)
	}
	if err := job.removeStaleTemp(t.Context(), &report, path, rel, old); err != nil {
		t.Error(err)
	}
	if report.TempCleaned != 0 || strings.Count(log.String(), "keeping temp link") != 3 || strings.Count(log.String(), "level=WARN") != 3 {
		t.Fatalf("cleaned=%d log=%s", report.TempCleaned, log)
	}
}
