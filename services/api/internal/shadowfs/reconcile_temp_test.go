package shadowfs

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestReconcileTempKeepsRegistrations(t *testing.T) {
	pool := testdb.Open(t)
	u, base := testUnifiedStore(t, pool)
	old := time.Now().Add(-40 * 24 * time.Hour)
	write := func(key string) {
		path := filepath.Join(base, key)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	var keep []string
	for _, status := range []string{"active", "archived", "purging"} {
		id := createShadowFSTestUser(t, pool)
		key := "_temp/" + id + "/track.fit"
		raw := key
		if status != "active" {
			storageSQL(t, pool, "UPDATE users SET deleted_at=now(), is_active=false, purge_started_at=now() WHERE id=$1", id)
			raw = filepath.Join(base, key)
		}
		storageSQL(t, pool, `INSERT INTO user_files(user_id,storage_backend,storage_path,file_type,file_name,content_type,size_bytes,status)
 VALUES($1,'local',$2,'activity','track.fit','application/octet-stream',6,$3)`, id, raw, status)
		for _, suffix := range []string{"", ".meta", ".meta.json"} {
			write(key + suffix)
			keep = append(keep, key+suffix)
		}
	}
	write("_temp/stale.fit")
	j := NewReconcileJob(pool, u.local, nil, base, nil, nil, nil, -1)
	var report ReconcileResult
	if err := j.checkTempCleanup(t.Context(), &report); err != nil {
		t.Fatal(err)
	}
	for _, key := range keep {
		if _, err := os.Stat(filepath.Join(base, key)); err != nil {
			t.Errorf("registration or companion lost: %v", err)
		}
	}
	if report.TempCleaned != 1 {
		t.Fatalf("removed %d files, want only one unregistered file", report.TempCleaned)
	}
}
