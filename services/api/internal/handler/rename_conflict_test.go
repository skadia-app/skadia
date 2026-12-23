package handler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// Two files get the same new name, which a record without file has already.
func TestRenameToTakenName(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	userID, base := insertTestUser(t, pool), t.TempDir()
	register := func(path, content string) string {
		t.Helper()
		if content != "" {
			full := filepath.Join(base, userID, "health", path)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		id := uuid.NewString()
		if _, err := pool.Exec(t.Context(), `INSERT INTO user_files (id, user_id, file_type, storage_backend, storage_path,
			content_type, file_name, size_bytes, status) VALUES ($1, $2, 'health', 'local', $3, 'application/octet-stream', 'name.fit', $4, 'active')`,
			id, userID, filepath.Join(userID, "health", path), len(content)); err != nil {
			t.Fatal(err)
		}
		return id
	}
	register("name.fit", "")
	files := map[string]string{register("old/1.fit", "first"): "first", register("old/2.fit", "second"): "second"}

	h.executeFileRenameBackground(t.Context(), userID, "health", base, uuid.NewString(), "{title}", userID)

	for id, want := range files {
		var path string
		if err := pool.QueryRow(t.Context(), `SELECT storage_path FROM user_files WHERE id = $1 AND NOT is_renaming`, id).Scan(&path); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(base, path)); err != nil || string(got) != want || filepath.Dir(path) != filepath.Join(userID, "health") {
			t.Errorf("%s holds %q, %v, want %q", path, got, err, want)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(base, userID, "health", "old", "*")); len(left) != 0 {
		t.Errorf("left at the old place: %v", left)
	}
}
