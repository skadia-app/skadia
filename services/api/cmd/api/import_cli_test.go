package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

// The command line import has no job row. While it runs, the automatic
// workshop takeover waits for it like for an import job.
func TestImportCLIDefersWorkshopTakeover(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,email_verified,registration_source,is_active) VALUES($1,$2,$3,true,'test',true)`, id, "imp_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id) })
	failed := errors.New("import failed")
	_, err := runMarkedImport(t.Context(), db, id, func() (*dataimport.ImportResult, error) {
		result, err := db.RunWorkshopTakeover(t.Context(), id, database.WorkshopTakeoverOptions{})
		if err != nil || result.Skipped != database.WorkshopTakeoverDeferred {
			t.Errorf("takeover during the import %+v: %v", result, err)
		}
		return nil, failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("import: %v", err)
	}
	// The mark ends with the import, also a failed one.
	result, err := db.RunWorkshopTakeover(t.Context(), id, database.WorkshopTakeoverOptions{})
	if err != nil || result.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover after the import %+v: %v", result, err)
	}
}

func TestImportCLIStorageMismatch(t *testing.T) {
	pool := testdb.Open(t)
	t.Setenv("DATABASE_URL", testdb.RequireSafeDSN(t))
	var reachable atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected method %s", r.Method)
		}
		if r.URL.Path != "/files" || !reachable.Load() {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("SKADIA_STORAGE_MODE", "s3-external")
	t.Setenv("SKADIA_TASK_VOLUMES", "dem")
	t.Setenv("S3_ENDPOINT", srv.URL)
	t.Setenv("S3_ACCESS_KEY", "test")
	t.Setenv("S3_SECRET_KEY", "test")
	t.Setenv("S3_REGION", "auto")
	t.Setenv("S3_FORCE_PATH_STYLE", "true")
	t.Setenv("S3_BUCKET", "files")
	t.Setenv("S3_BUCKET_ACTIVITY", "")
	t.Setenv("S3_BUCKET_MEDIA", "")
	reachable.Store(true)
	t.Setenv("SKADIA_ALLOW_STORAGE_MISMATCH", "false")
	owner, target := uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, target} {
		if _, err := pool.Exec(t.Context(), `INSERT INTO users (id,username,email,email_verified,registration_source,is_active) VALUES($1,$2,$3,true,'test',true)`, id, "imp_"+id[:8], id+"@example.test"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM users WHERE id=$1", id) })
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO user_files(user_id,file_type,file_name,content_type,storage_backend,storage_path,size_bytes)
 VALUES($1,'activity','missing.fit','application/octet-stream','s3',$2,1)`, owner, owner+"/missing.fit"); err != nil {
		t.Fatal(err)
	}
	archive := t.TempDir()
	source, tag := uuid.NewString(), uuid.NewString()
	for name, data := range map[string]string{
		"manifest.json": fmt.Sprintf(`{"format_version":1,"schema_migration":444,"user_id":%q,"exported_at":"2025-01-01T00:00:00Z"}`, source),
		"profile.json":  fmt.Sprintf(`{"id":%q}`, source),
		"columns.json":  `{"tags":["id","user_id","name"]}`,
		"tags.json":     fmt.Sprintf(`[{"id":%q,"user_id":%q,"name":"imported"}]`, tag, source),
	} {
		dir := filepath.Join(archive, "data")
		if name == "manifest.json" {
			dir = archive
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"-target-user", target, "-archive", archive}
	msg := storageCLIRejection(t, runImportCLI, args)
	if !strings.Contains(msg, "import: aborted:") || !strings.Contains(msg, "missing 1 of 1") || strings.Contains(msg, owner) || strings.Contains(msg, "missing.fit") {
		t.Fatalf("unexpected import error %q", msg)
	}
	t.Setenv("SKADIA_ALLOW_STORAGE_MISMATCH", "true")
	reachable.Store(false)
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	msg = storageCLIRejection(t, runImportCLI, args)
	if !strings.Contains(msg, "import: aborted:") || !strings.Contains(msg, "HTTP 404") || !strings.Contains(msg, "./scripts/init-garage.sh --start, then retry api import") {
		t.Fatalf("unexpected import error %q", msg)
	}
	reachable.Store(true)
	if got := runImportCLI(args); got != 0 {
		t.Fatalf("override rejected: %d", got)
	}

	// The connections of the command see only the rows of the account it works for.
	_, db, err := openForAccount(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for account, want := range map[string]int{target: 1, owner: 0} {
		var tags int
		if err := db.Pool.QueryRow(dbaccount.As(t.Context(), account), `SELECT count(*) FROM tags WHERE name='imported' AND user_id=$1`, target).Scan(&tags); err != nil || tags != want {
			t.Errorf("%d imported tags, want %d: %v", tags, want, err)
		}
	}
	if err := db.Pool.QueryRow(t.Context(), "SELECT 1").Scan(new(int)); err == nil {
		t.Error("work without an account is allowed")
	}
}

func storageCLIRejection(t *testing.T, run func([]string) int, args []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stderr")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	before := os.Stderr
	os.Stderr = out
	defer func() { os.Stderr = before }()
	code := run(args)
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, data)
	}
	return string(data)
}
