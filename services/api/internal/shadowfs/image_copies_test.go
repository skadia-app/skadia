package shadowfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestReconcileRemovesCopiesOfMissingFiles(t *testing.T) {
	pool := testdb.Open(t)
	app, _ := strict.Open(t)
	u, base := testUnifiedStore(t, app)
	user := createShadowFSTestUser(t, pool)
	put := func(entry FileEntry) FileRecord {
		t.Helper()
		rec, err := u.Put(dbaccount.As(t.Context(), user), entry, strings.NewReader("data"))
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	image := func(name string) FileRecord {
		return put(FileEntry{UserID: user, FileType: "media", FileName: name, ContentType: "image/jpeg", SizeBytes: 4, DistinctUpload: true})
	}
	gone, kept := image("gone.jpg"), image("kept.jpg")
	goneCopy, keptCopy := put(ImageCopy(user, gone.ID, 800, []byte("data"))), put(ImageCopy(user, kept.ID, 800, []byte("data")))
	storageSQL(t, pool, `UPDATE user_files SET updated_at = NOW() - INTERVAL '2 hours'`)
	if err := os.Remove(filepath.Join(base, gone.StoragePath)); err != nil {
		t.Fatal(err)
	}

	var report ReconcileResult
	job := NewReconcileJob(app, u.local, nil, base, nil, nil, nil)
	if err := job.checkDanglingRecords(dbaccount.System(t.Context(), dbaccount.Upkeep), &report); err != nil || report.DanglingRecords != 1 {
		t.Fatalf("removed %d records, %v; want 1", report.DanglingRecords, err)
	}
	var left int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM user_files WHERE id = ANY($1::uuid[])`, []string{kept.ID, keptCopy.ID}).Scan(&left); err != nil || left != 2 {
		t.Errorf("%d of the 2 other files are left, %v", left, err)
	}
	if id, err := FindImageCopy(t.Context(), pool, user, gone.ID, 800); id != "" || err != nil {
		t.Errorf("copy %q is left, %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(base, goneCopy.StoragePath)); !os.IsNotExist(err) {
		t.Errorf("the file of the copy is left: %v", err)
	}
}
