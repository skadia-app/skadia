package shadowfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// A directory stands in for the object storage. Its keys come from the content.
func onceTestStore(t *testing.T, target, base string, backend StorageBackend, maxBytes int64) *UnifiedShadowFS {
	return NewUnifiedShadowFS(testdb.Open(t), backend, backend, target, base, NewSchemaRenderer(), nil, maxBytes, "library", "", "")
}

func countFiles(t *testing.T, base string) int {
	t.Helper()
	files := 0
	if err := filepath.WalkDir(base, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestPutOncePerContent(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) { testPutOncePerContent(t, target) })
	}
}

func testPutOncePerContent(t *testing.T, target string) {
	pool := testdb.Open(t)
	base := t.TempDir()
	content := []byte("one sensor file")
	store := func(maxBytes int64) *UnifiedShadowFS {
		return onceTestStore(t, target, base, NewLocalBackend(base), maxBytes)
	}
	entry := func(userID, fileType string) FileEntry {
		e := putStreamActivityEntry(userID, content)
		e.FileType, e.OncePerContent = fileType, true
		return e
	}
	put := func(maxBytes int64, e FileEntry) FileRecord {
		t.Helper()
		rec, err := store(maxBytes).Put(t.Context(), e, bytes.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	userID, otherID := createPutStreamTestUser(t), createPutStreamTestUser(t)

	// Imports at the same time, also from several servers.
	var group errgroup.Group
	ids := make([]string, 8)
	for i := range ids {
		group.Go(func() error {
			rec, err := store(0).Put(t.Context(), entry(userID, "health"), bytes.NewReader(content))
			ids[i] = rec.ID
			return err
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Errorf("records %v, want one", ids)
			break
		}
	}
	if files := countFiles(t, base); files != 1 {
		t.Errorf("%d files on disk, want 1", files)
	}

	// A stored file needs no space, a new one does.
	if rec := put(1, entry(userID, "health")); rec.ID != ids[0] {
		t.Errorf("record %s, want %s", rec.ID, ids[0])
	}
	if _, err := store(1).Put(t.Context(), entry(otherID, "health"), bytes.NewReader(content)); !errors.Is(err, ErrQuotaExceeded) {
		t.Errorf("new file over the quota: %v", err)
	}

	for name, e := range map[string]FileEntry{"other user": entry(otherID, "health"), "other type": entry(userID, "route")} {
		if rec := put(0, e); rec.ID == ids[0] {
			t.Errorf("%s got the record of the first file", name)
		}
	}

	// A registered file that is missing or out of reach does not count as stored.
	var path string
	if err := pool.QueryRow(t.Context(), `SELECT storage_path FROM user_files WHERE id = $1`, ids[0]).Scan(&path); err != nil {
		t.Fatal(err)
	}
	stored, moved := filepath.Join(base, path), filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(stored, moved); err != nil {
		t.Fatal(err)
	}
	if rec, err := store(0).Put(t.Context(), entry(userID, "health"), bytes.NewReader(content)); err == nil {
		t.Errorf("a missing file counts as stored: %s", rec.ID)
	}
	if err := os.Rename(moved, stored); err != nil {
		t.Fatal(err)
	}
	unconfigured := NewUnifiedShadowFS(pool, nil, nil, target, base, NewSchemaRenderer(), nil, 0, "library", "", "")
	if rec, err := unconfigured.Put(t.Context(), entry(userID, "health"), bytes.NewReader(content)); err == nil {
		t.Errorf("a file in a storage that is not configured counts as stored: %s", rec.ID)
	}

	// A file that is being deleted does not count as stored. A new local copy
	// gets its own place, an object storage has only one for the content.
	if _, err := pool.Exec(t.Context(), `UPDATE user_files SET status = 'purging' WHERE id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	rec, err := store(0).Put(t.Context(), entry(userID, "health"), bytes.NewReader(content))
	if target == "s3" && err == nil || target == "local" && (err != nil || rec.ID == ids[0]) {
		t.Errorf("a file being deleted counts as stored: %s, %v", rec.ID, err)
	}
}

// interruptedBackend runs a step of another process around the next write:
// before the written data gets its name, or after it.
type interruptedBackend struct {
	*LocalBackend
	before, after func(path string)
}

func (b *interruptedBackend) steps() (before, after func(path string)) {
	before, after = b.before, b.after
	b.before, b.after = nil, nil
	return before, after
}

func (b *interruptedBackend) WriteStream(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, expectedHash string, opts *BackendOpts) (int64, string, error) {
	_, after := b.steps()
	written, hash, err := b.LocalBackend.WriteStream(ctx, path, data, contentType, exclusive, expectedHash, opts)
	if after != nil {
		after(path)
	}
	return written, hash, err
}

func (b *interruptedBackend) WriteNew(ctx context.Context, path string, data io.Reader, expectedHash string, nextName func() (string, error)) (string, int64, string, error) {
	before, after := b.steps()
	name, written, hash, err := b.LocalBackend.WriteNew(ctx, path, data, expectedHash, func() (string, error) {
		name, err := nextName()
		if before != nil {
			before(name)
			before = nil
		}
		return name, err
	})
	if after != nil {
		after(name)
	}
	return name, written, hash, err
}

func TestPutOncePerContentRaces(t *testing.T) {
	pool := testdb.Open(t)
	content := []byte("one sensor file")
	type race struct {
		base    string
		backend *interruptedBackend
		entry   FileEntry
	}
	start := func(t *testing.T) race {
		base := t.TempDir()
		e := putStreamActivityEntry(createPutStreamTestUser(t), content)
		e.FileType, e.OncePerContent = "health", true
		return race{base, &interruptedBackend{LocalBackend: NewLocalBackend(base)}, e}
	}
	put := func(ctx context.Context, t *testing.T, r race, target string, maxBytes int64) (FileRecord, error) {
		return onceTestStore(t, target, r.base, r.backend, maxBytes).Put(ctx, r.entry, bytes.NewReader(content))
	}
	mustPut := func(t *testing.T, r race, target string) FileRecord {
		t.Helper()
		rec, err := put(t.Context(), t, r, target, 0)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	checkStored := func(t *testing.T, r race, rec FileRecord) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(r.base, rec.StoragePath)); err != nil || !bytes.Equal(got, content) {
			t.Errorf("stored %q, %v", got, err)
		}
	}
	records := func(t *testing.T, r race) (count int) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM user_files WHERE user_id = $1`, r.entry.UserID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}

	t.Run("another file takes the name", func(t *testing.T) {
		r := start(t)
		var taken string
		r.backend.before = func(path string) {
			taken = path
			if err := os.WriteFile(filepath.Join(r.base, path), []byte("another file"), 0o600); err != nil {
				t.Error(err)
			}
		}
		// The content of an archive can be read only once.
		rec, err := onceTestStore(t, "local", r.base, r.backend, 0).Put(t.Context(), r.entry, io.MultiReader(bytes.NewReader(content)))
		if err != nil {
			t.Fatal(err)
		}
		if rec.StoragePath == taken {
			t.Errorf("stored under the taken name %s", taken)
		}
		checkStored(t, r, rec)
	})
	t.Run("a dead link has the name", func(t *testing.T) {
		r := start(t)
		first := mustPut(t, r, "local")
		path := filepath.Join(r.base, first.StoragePath)
		if err := errors.Join(os.Remove(path), os.Symlink("gone.fit", path)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `DELETE FROM user_files WHERE id = $1`, first.ID); err != nil {
			t.Fatal(err)
		}
		checkStored(t, r, mustPut(t, r, "local"))
	})
	t.Run("another record has the name", func(t *testing.T) {
		r := start(t)
		first := mustPut(t, r, "local")
		if err := os.Remove(filepath.Join(r.base, first.StoragePath)); err != nil {
			t.Fatal(err)
		}
		other := putStreamActivityEntry(r.entry.UserID, []byte("another file"))
		other.FileType = "health"
		rec, err := onceTestStore(t, "local", r.base, r.backend, 0).Put(t.Context(), other, strings.NewReader("another file"))
		if err != nil || rec.StoragePath == first.StoragePath {
			t.Errorf("stored under %s: %v", rec.StoragePath, err)
		}
	})
	for _, target := range []string{"local", "s3"} {
		t.Run("canceled after another import/"+target, func(t *testing.T) {
			r := start(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var other FileRecord
			r.backend.after = func(string) {
				other = mustPut(t, r, target)
				cancel()
			}
			if _, err := put(ctx, t, r, target, 0); !errors.Is(err, context.Canceled) {
				t.Errorf("error %v", err)
			}
			checkStored(t, r, other)
			if files := countFiles(t, r.base); files != 1 {
				t.Errorf("%d files, want 1", files)
			}
		})
		t.Run("quota reached after another import/"+target, func(t *testing.T) {
			r := start(t)
			var other FileRecord
			r.backend.after = func(string) {
				other = mustPut(t, r, target)
				if _, err := pool.Exec(t.Context(), `UPDATE user_files SET size_bytes = 1000 WHERE id = $1`, other.ID); err != nil {
					t.Error(err)
				}
			}
			if rec, err := put(t.Context(), t, r, target, 100); err != nil || rec.ID != other.ID {
				t.Errorf("record %s, %v, want %s", rec.ID, err, other.ID)
			}
			checkStored(t, r, other)
		})
		t.Run("quota reached by another file/"+target, func(t *testing.T) {
			r := start(t)
			r.backend.after = func(string) {
				bigger := putStreamActivityEntry(r.entry.UserID, []byte("another file"))
				bigger.SizeBytes = 1000
				if _, err := onceTestStore(t, target, r.base, r.backend, 0).Put(t.Context(), bigger, strings.NewReader("another file")); err != nil {
					t.Error(err)
				}
			}
			if _, err := put(t.Context(), t, r, target, 100); !errors.Is(err, ErrQuotaExceeded) {
				t.Errorf("error %v", err)
			}
			if got := records(t, r); got != 1 {
				t.Errorf("%d records, want only the other file", got)
			}
		})
		// The confirmation of a commit got lost while the database still works on it.
		t.Run("registered after all/"+target, func(t *testing.T) {
			r := start(t)
			rec := mustPut(t, r, target)
			if _, err := pool.Exec(t.Context(), `DELETE FROM user_files WHERE id = $1`, rec.ID); err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
			if err := lockRegistration(t.Context(), tx, r.entry.UserID); err != nil {
				t.Fatal(err)
			}
			if _, err := insertFile(t.Context(), tx, r.entry, rec); err != nil {
				t.Fatal(err)
			}
			var group errgroup.Group
			group.Go(func() error {
				time.Sleep(200 * time.Millisecond)
				return tx.Commit(t.Context())
			})
			discardUnregistered(t.Context(), pool, r.backend, target, r.entry.UserID, rec.StoragePath, false, nil)
			if err := group.Wait(); err != nil {
				t.Fatal(err)
			}
			checkStored(t, r, rec)
		})
	}
	t.Run("account deleted during the import", func(t *testing.T) {
		r := start(t)
		r.backend.after = func(string) {
			if _, err := pool.Exec(t.Context(), `DELETE FROM users WHERE id = $1`, r.entry.UserID); err != nil {
				t.Error(err)
			}
		}
		if _, err := put(t.Context(), t, r, "s3", 0); err == nil {
			t.Error("stored a file of a deleted account")
		}
		if files := countFiles(t, r.base); files != 0 {
			t.Errorf("%d files left", files)
		}
	})
	t.Run("rejected edits", func(t *testing.T) {
		r := start(t)
		parentType, parentID := "activity", uuid.NewString()
		r.entry.FileType, r.entry.OncePerContent = "edit", false
		r.entry.ParentType, r.entry.ParentID = &parentType, &parentID
		reject := func() {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.backend.after = func(string) { cancel() }
			if _, err := put(ctx, t, r, "local", 0); err == nil {
				t.Error("edits stored after a cancellation")
			}
		}
		if reject(); countFiles(t, r.base) != 0 {
			t.Error("rejected edits left behind")
		}
		rec := mustPut(t, r, "local")
		reject()
		checkStored(t, r, rec) // still registered
	})
}

func TestActivityContentBelongsToOneOwner(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			ctx := t.Context()
			base := t.TempDir()
			body := []byte("activity file")
			fs := onceTestStore(t, target, base, NewLocalBackend(base), int64(2*len(body)))
			entry := putStreamActivityEntry(createPutStreamTestUser(t), body)
			entry.DistinctUpload, entry.OncePerContent = true, true
			entry.ParentType = new("activity")
			owner := func() string {
				var id string
				if err := fs.pool.QueryRow(ctx, `INSERT INTO activities(user_id,started_at,sport_type)
 VALUES ($1,now(),'running') RETURNING id`, entry.UserID).Scan(&id); err != nil {
					t.Fatal(err)
				}
				return id
			}
			put := func(id string, reused bool) FileRecord {
				t.Helper()
				entry.ParentID = &id
				rec, err := fs.Put(ctx, entry, bytes.NewReader(body))
				if err != nil || rec.Reused != reused {
					t.Fatalf("reuse=%v, want %v: %v", rec.Reused, reused, err)
				}
				return rec
			}
			a, b := owner(), owner()
			first := put(a, false)
			second := put(b, false)
			if first.ID == second.ID || first.StoragePath == second.StoragePath || put(a, true).ID != first.ID {
				t.Fatal("original shared across activities or stored twice")
			}
			if err := fs.Archive(ctx, entry.UserID, first.ID, ""); err != nil {
				t.Fatal(err)
			}
			if again := put(a, false); again.ID == first.ID || target == "s3" && again.StoragePath == first.StoragePath {
				t.Fatal("reused an archived object")
			}
			entry.QuotaCreditFileIDs = []string{second.ID}
			entry.ParentID = new(uuid.NewString())
			if _, err := fs.Put(ctx, entry, bytes.NewReader(body)); !errors.Is(err, ErrOriginalOwnerGone) {
				t.Fatalf("missing owner: %v", err)
			}
			if got := countFiles(t, base); got != 3 {
				t.Fatalf("%d files, want two active and one archived", got)
			}
		})
	}
}
