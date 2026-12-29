package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type purgeLibrary struct {
	shadowfs.ShadowFS
	cleanup func(string) error
}

func (l purgeLibrary) DeleteAllForUser(_ context.Context, id string) error { return l.cleanup(id) }

func TestScheduledTransferCleanup(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	id, other := uuid.NewString(), uuid.NewString()
	exp, imp := filepath.Join(t.TempDir(), "exports"), filepath.Join(t.TempDir(), "imports")
	store, err := gdprartifacts.NewLocalStore(exp, imp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users (id,username,registration_source,deleted_at,is_active)
 VALUES ($1,$2,'test',now()-interval '31 days',false)`, id, "cleanup_"+id[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id=$1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, id)
	})
	for _, file := range []struct{ base, user, jobType, status string }{
		{exp, id, "gdpr_export", "completed"}, {imp, id, "data_import", "failed"}, {imp, id, "", ""}, {exp, other, "", ""}, {imp, other, "", ""},
	} {
		job := uuid.NewString()
		dir := filepath.Join(file.base, file.user, job)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "archive.zip"), []byte("sample"), 0600); err != nil {
			t.Fatal(err)
		}
		if file.jobType != "" {
			if _, err := pool.Exec(ctx, `INSERT INTO background_jobs(id,user_id,job_type,status,started_at,updated_at,metadata)
 VALUES($1,$2,$3,$4,now(),now(),'{"artifact":{"objects":[{"backend":"local"}]}}')`, job, id, file.jobType, file.status); err != nil {
				t.Fatal(err)
			}
		}
	}
	h := &handler.Handler{DB: db, ShadowFS: purgeLibrary{cleanup: func(string) error { return nil }}}
	run := newMaintenanceDeps(&config.Config{}, h, &auth.Handler{DB: db, ArtifactStore: store}, nil, nil).purgeDeletedUsers
	if err := os.Rename(imp, imp+".away"); err != nil {
		t.Fatal(err)
	}
	var previous string
	for range 2 {
		err = run(ctx)
		if err == nil || strings.Contains(err.Error(), imp) || !strings.Contains(err.Error(), "import: 1 missing storage directory") ||
			!strings.Contains(err.Error(), "create an empty directory only after confirming permanent storage loss") {
			t.Fatalf("missing import base: %v", err)
		}
		if previous != "" && previous != err.Error() {
			t.Fatal("retry reported a different error")
		}
		previous = err.Error()
	}
	var kept bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM users WHERE id=$1 AND purge_started_at IS NOT NULL)`, id).Scan(&kept); err != nil || !kept {
		t.Fatalf("claim: %v %v", kept, err)
	}
	if err := os.Rename(imp+".away", imp); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{imp, exp} {
		if _, err := os.Lstat(filepath.Join(base, id)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("account directory: %v", err)
		}
		if files, err := filepath.Glob(filepath.Join(base, other, "*", "archive.zip")); err != nil || len(files) != 1 {
			t.Fatalf("other account: %v %v", files, err)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM users WHERE id=$1)`, id).Scan(&kept); err != nil || kept {
		t.Fatalf("retry: %v %v", kept, err)
	}
}
