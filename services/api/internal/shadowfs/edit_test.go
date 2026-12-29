package shadowfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func editEntry(t *testing.T, fs *UnifiedShadowFS) FileEntry {
	t.Helper()
	user := createPutStreamTestUser(t)
	var activity string
	if err := fs.pool.QueryRow(t.Context(), `INSERT INTO activities(user_id, started_at, sport_type)
		VALUES ($1, now(), 'running') RETURNING id`, user).Scan(&activity); err != nil {
		t.Fatal(err)
	}
	return FileEntry{UserID: user, FileType: "edit", FileName: activity + ".edits.json", ContentType: "application/json",
		ParentType: new("activity"), ParentID: &activity, LinkActivityEdits: true}
}

func putEdit(t *testing.T, fs *UnifiedShadowFS, entry FileEntry, data string) FileRecord {
	t.Helper()
	entry.SizeBytes = int64(len(data))
	rec, err := fs.Put(t.Context(), entry, strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	checkEdit(t, fs, rec, data)
	return rec
}

func checkEdit(t *testing.T, fs *UnifiedShadowFS, rec FileRecord, data string) {
	t.Helper()
	loc, err := OwnedEditSidecar(t.Context(), fs.pool, rec.UserID, *rec.ParentID)
	if err != nil || loc != (EditLocation{rec.ID, rec.StorageBackend, rec.StoragePath}) {
		t.Fatalf("edit link: %+v, %v", loc, err)
	}
	file, err := fs.Get(t.Context(), rec.UserID, loc.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if got, err := io.ReadAll(file); err != nil || string(got) != data {
		t.Fatalf("read edits %q, %v, want %q", got, err, data)
	}
}

func TestEditReplacement(t *testing.T) {
	local, objects := t.TempDir(), t.TempDir()
	fs := onceTestStore(t, "local", local, NewLocalBackend(local), 0)
	fs.s3 = NewLocalBackend(objects)
	entry := editEntry(t, fs)
	seen := map[string]bool{}
	for _, target := range []string{"local", "s3", "local"} {
		fs.target.Store(target)
		for _, data := range []string{"A", "A", "B", "A"} {
			rec := putEdit(t, fs, entry, data)
			if rec.StorageBackend != target || seen[rec.StoragePath] {
				t.Fatalf("expected a fresh location in %s, got %s/%s", target, rec.StorageBackend, rec.StoragePath)
			}
			files, err := fs.List(t.Context(), rec.UserID, new("edit"))
			if err != nil || len(files) != 1 {
				t.Fatalf("edit records: %d, %v", len(files), err)
			}
			seen[rec.StoragePath] = true
			if files := countFiles(t, local) + countFiles(t, objects); files != 1 {
				t.Fatalf("after save to %s: %d files, want one", target, files)
			}
		}
	}
}

func TestEditQuota(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			base := t.TempDir()
			fs := onceTestStore(t, target, base, NewLocalBackend(base), 4)
			entry := editEntry(t, fs)
			putEdit(t, fs, entry, "abc")
			old := putEdit(t, fs, entry, "abcd")
			// Unknown size passes the precheck. After the row changes its
			// new size must count in full, even though its ID is unchanged.
			if _, err := fs.Put(t.Context(), entry, strings.NewReader("abcde")); !errors.Is(err, ErrQuotaExceeded) {
				t.Fatalf("quota error = %v", err)
			}
			checkEdit(t, fs, old, "abcd")
			if files := countFiles(t, base); files != 1 {
				t.Fatalf("files after rollback: %d", files)
			}
		})
	}
}

type retainedEditBackend struct{ *LocalBackend }

func (b retainedEditBackend) Delete(context.Context, string, *BackendOpts) error {
	return errors.New("delete failed")
}

func TestEditCleanupFailure(t *testing.T) {
	base := t.TempDir()
	fs := onceTestStore(t, "local", base, retainedEditBackend{NewLocalBackend(base)}, 0)
	entry := editEntry(t, fs)
	old := putEdit(t, fs, entry, "old")
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(before)
	putEdit(t, fs, entry, "new")
	if countFiles(t, base) != 2 || !strings.Contains(log.String(), old.ID) || !strings.Contains(log.String(), "level=WARN") {
		t.Fatalf("expected a warning about the retained file: %s", log.String())
	}
}

type editQueryHook func(context.Context, *pgx.Conn, string)

func (h editQueryHook) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h(ctx, conn, data.SQL)
	return ctx
}
func (editQueryHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func traceEditSave(t *testing.T, fs *UnifiedShadowFS, hook editQueryHook) {
	t.Helper()
	cfg := fs.pool.Config()
	cfg.ConnConfig.Tracer = hook
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	fs.pool = pool
}

func TestEditCommitUnconfirmed(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			base := t.TempDir()
			fs := onceTestStore(t, target, base, NewLocalBackend(base), 0)
			entry := editEntry(t, fs)
			old := putEdit(t, fs, entry, "old")
			committed := false
			traceEditSave(t, fs, func(ctx context.Context, conn *pgx.Conn, sql string) {
				if sql != "commit" || committed {
					return
				}
				// Commit through the underlying connection and close it before
				// the driver receives its own COMMIT response.
				pg := conn.PgConn()
				if _, err := pg.Exec(ctx, "COMMIT").ReadAll(); err != nil {
					t.Fatal(err)
				}
				committed = true
				if err := pg.Close(ctx); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := fs.Put(t.Context(), entry, strings.NewReader("new")); err == nil || !committed {
				t.Fatalf("commit reached=%v, save error=%v", committed, err)
			}
			loc, err := OwnedEditSidecar(t.Context(), fs.pool, entry.UserID, *entry.ParentID)
			if err != nil || loc.ID != old.ID || loc.Path == old.StoragePath {
				t.Fatalf("new registration: %+v, %v", loc, err)
			}
			old.StoragePath = loc.Path
			checkEdit(t, fs, old, "new")
			if n := countFiles(t, base); n != 2 {
				t.Fatalf("files after an unconfirmed commit: %d", n)
			}
		})
	}
}

func TestEditConcurrentFirstRegistration(t *testing.T) {
	base := t.TempDir()
	be := NewLocalBackend(base)
	editor := onceTestStore(t, "local", base, be, 0)
	restore := onceTestStore(t, "local", base, be, 0)
	entry := editEntry(t, editor)
	// A restore commits between the editor's empty lookup and registration.
	var imported FileRecord
	traceEditSave(t, editor, func(ctx context.Context, _ *pgx.Conn, sql string) {
		if imported.ID != "" || !strings.Contains(sql, "pg_advisory_xact_lock") {
			return
		}
		other := entry
		other.LinkActivityEdits = false
		var err error
		imported, err = restore.Put(ctx, other, strings.NewReader("restored"))
		if err != nil {
			t.Fatal(err)
		}
	})
	rec := putEdit(t, editor, entry, "edited")
	if rec.ID != imported.ID || countFiles(t, base) != 1 {
		t.Fatalf("saved %s, restored %s", rec.ID, imported.ID)
	}
}

func TestEditSaveDuringPurge(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		base := t.TempDir()
		fs := onceTestStore(t, "local", base, NewLocalBackend(base), 0)
		entry := editEntry(t, fs)
		old := putEdit(t, fs, entry, "old")
		if claimed {
			storageSQL(t, fs.pool, "UPDATE users SET is_active=false,deleted_at=now(),purge_started_at=now() WHERE id=$1", entry.UserID)
		} else {
			storageSQL(t, fs.pool, "UPDATE user_files SET status='purging' WHERE id=$1", old.ID)
		}
		if _, err := fs.Put(t.Context(), entry, strings.NewReader("new")); err == nil {
			t.Fatal("save succeeded during purge")
		}
		var unchanged bool
		err := fs.pool.QueryRow(t.Context(), `SELECT storage_path = $2 AND (status = 'purging' OR $3) FROM user_files WHERE id=$1`, old.ID, old.StoragePath, claimed).Scan(&unchanged)
		if err != nil || !unchanged || countFiles(t, base) != 1 {
			t.Fatalf("claimed=%v, registration retained=%v, error=%v", claimed, unchanged, err)
		}
	}
}

// A new activity changes the user's row through the fusion cache trigger. Its
// transaction may take long and must not hold up edits of other activities.
func TestEditSaveBesideNewActivity(t *testing.T) {
	base := t.TempDir()
	fs := onceTestStore(t, "local", base, NewLocalBackend(base), 0)
	entry := editEntry(t, fs)
	tx, err := fs.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), `INSERT INTO activities(user_id, started_at, sport_type) VALUES ($1, now(), 'running')`, entry.UserID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := fs.Put(ctx, entry, strings.NewReader("new")); err != nil {
		t.Fatalf("save waited for another activity: %v", err)
	}
}

func TestEditRetryAfterDeadlock(t *testing.T) {
	base := t.TempDir()
	fs := onceTestStore(t, "local", base, NewLocalBackend(base), 0)
	entry := editEntry(t, fs)
	old := putEdit(t, fs, entry, "old")
	// The first update aborts the transaction. Sequence increments survive
	// rollback, so the second attempt can finish with the same upload.
	name := "edit_retry_" + strings.ReplaceAll(old.ID, "-", "")
	storageSQL(t, fs.pool, `CREATE SEQUENCE `+name+`;
		CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('`+name+`')=1 THEN RAISE EXCEPTION 'deadlock' USING ERRCODE='40P01'; END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER `+name+` BEFORE UPDATE ON user_files FOR EACH ROW
		WHEN (OLD.id='`+old.ID+`') EXECUTE FUNCTION `+name+`()`)
	defer storageSQL(t, fs.pool, "DROP FUNCTION "+name+"() CASCADE; DROP SEQUENCE "+name)
	putEdit(t, fs, entry, "new")
	if n := countFiles(t, base); n != 1 {
		t.Fatalf("%d files after retry", n)
	}
}
