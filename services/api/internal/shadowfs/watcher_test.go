package shadowfs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestLibraryWatcherAccounts(t *testing.T) {
	fixture := resolverTestPool(t)
	db := &database.DB{}
	db.Pool, db.Accounts = strict.Open(t)
	w := NewLibraryWatcher(db, t.TempDir(), true)
	for _, active := range []bool{true, false} {
		id := resolverTestUser(t, fixture)
		dir := "library-" + id
		if _, err := fixture.Exec(t.Context(), "UPDATE users SET is_active=$2,library_dir_name=$3 WHERE id=$1", id, active, dir); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "activities", "sample.fit")
		abs := filepath.Join(w.basePath, path)
		if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
		w.poll(t.Context())
		var found bool
		if err := fixture.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM user_files WHERE user_id=$1 AND storage_path=$2)", id, path).Scan(&found); err != nil || found != active {
			t.Fatal(active, found, err)
		}
	}
}
