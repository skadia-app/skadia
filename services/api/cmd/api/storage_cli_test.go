package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestMigrateStorageCLIReportsBucketFailure(t *testing.T) {
	t.Setenv("DATABASE_URL", testdb.RequireSafeDSN(t))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("unexpected request %s", r.Method)
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("STORAGE_BACKEND", "s3")
	t.Setenv("SKADIA_STORAGE_MODE", "s3-local-garage")
	t.Setenv("S3_ENDPOINT", srv.URL)
	t.Setenv("S3_ACCESS_KEY", "test")
	t.Setenv("S3_SECRET_KEY", "test")
	t.Setenv("S3_BUCKET", "files")
	t.Setenv("SKADIA_ALLOW_STORAGE_MISMATCH", "true")
	msg := storageCLIRejection(t, runMigrateStorageCLI, []string{"-target=s3", "-dry-run"})
	for _, want := range []string{"migrate-storage: aborted:", "HTTP 404", "./scripts/init-garage.sh --start, then retry migrate-storage"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in %q", want, msg)
		}
	}
}
