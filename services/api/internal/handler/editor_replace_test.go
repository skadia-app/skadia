package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Exercise both write paths against real files, including the interval
// between placing the bytes and registering their location.
type editBackend struct {
	*shadowfs.LocalBackend
	failWrite  bool
	afterWrite func()
	beforeRead func()
}

func (b *editBackend) WriteNew(ctx context.Context, path string, data io.Reader, hash string, next func() (string, error)) (string, int64, string, error) {
	if b.failWrite {
		return "", 0, "", errors.New("write failed")
	}
	name, n, sum, err := b.LocalBackend.WriteNew(ctx, path, data, hash, next)
	if err == nil && b.afterWrite != nil {
		b.afterWrite()
	}
	return name, n, sum, err
}

func (b *editBackend) Write(ctx context.Context, path string, data io.Reader, contentType string, exclusive bool, opts *shadowfs.BackendOpts) (int64, string, error) {
	if b.failWrite {
		return 0, "", errors.New("write failed")
	}
	n, sum, err := b.LocalBackend.Write(ctx, path, data, contentType, exclusive, opts)
	if err == nil && b.afterWrite != nil {
		b.afterWrite()
	}
	return n, sum, err
}

func (b *editBackend) Read(ctx context.Context, path string, opts *shadowfs.BackendOpts) (io.ReadCloser, error) {
	if before := b.beforeRead; before != nil {
		b.beforeRead = nil
		before()
	}
	return b.LocalBackend.Read(ctx, path, opts)
}

type editSaveFixture struct {
	sportFlowFixture
	id      string
	backend *editBackend
	old     shadowfs.EditLocation
	raw     []byte
}

func newEditSaveFixture(t *testing.T, target string) editSaveFixture {
	t.Helper()
	f := newSportFlowFixture(t)
	base := t.TempDir()
	be := &editBackend{LocalBackend: shadowfs.NewLocalBackend(base)}
	f.h.ShadowFS = shadowfs.NewUnifiedShadowFS(f.pool, be, be, target, base, shadowfs.NewSchemaRenderer(), nil, 0, "library", "", "")
	id := insertMinimalActivity(t, f.h.DB, f.userID)
	f.putDraft(t, id, []editor.Edit{{Type: "smooth_hr"}})
	old, err := shadowfs.OwnedEditSidecar(t.Context(), f.pool, f.userID, id)
	if err != nil || old.ID == "" {
		t.Fatalf("initial edit: %+v, %v", old, err)
	}
	raw, err := os.ReadFile(filepath.Join(base, old.Path))
	if err != nil {
		t.Fatal(err)
	}
	return editSaveFixture{f, id, be, old, raw}
}

func (f editSaveFixture) checkUnchanged(t *testing.T) {
	t.Helper()
	var linked bool
	var count int
	if err := f.pool.QueryRow(t.Context(), `SELECT has_edits AND sidecar_file_id IS NOT DISTINCT FROM $1,
		(SELECT count(*) FROM user_files WHERE user_id = $2 AND file_type = 'edit')
		FROM activities WHERE id = $3`, f.old.ID, f.userID, f.id).Scan(&linked, &count); err != nil || !linked || count != 1 {
		t.Fatalf("edit link retained = %v, records = %d, err = %v", linked, count, err)
	}
	if code, got := f.getDraft(t, f.id); code != http.StatusOK || len(got.Edits) != 1 || got.Edits[0].Type != "smooth_hr" {
		t.Fatalf("saved draft: status %d, edits %+v", code, got.Edits)
	}
	base := f.backend.BasePath()
	raw, err := os.ReadFile(filepath.Join(base, f.old.Path))
	if err != nil || string(raw) != string(f.raw) {
		t.Fatalf("previous file changed: %v", err)
	}
	n := 0
	if err := filepath.WalkDir(base, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	}); err != nil || n != 1 {
		t.Fatalf("stored files = %d, want 1, err = %v", n, err)
	}
}

func TestEditSaveFailure(t *testing.T) {
	replacement := []editor.Edit{{Type: "smooth_gps"}}
	for _, target := range []string{"local", "s3"} {
		t.Run(target+"/write", func(t *testing.T) {
			f := newEditSaveFixture(t, target)
			f.backend.failWrite = true
			if w := f.putDraftResponse(t.Context(), f.id, replacement); w.Code != http.StatusInternalServerError {
				t.Fatalf("write failure: status %d", w.Code)
			}
			f.checkUnchanged(t)
		})
		t.Run(target+"/append", func(t *testing.T) {
			f := newEditSaveFixture(t, target)
			f.backend.failWrite = true
			f.h.appendSidecarEdits(t.Context(), f.userID, f.id, replacement)
			f.checkUnchanged(t)
		})
		t.Run(target+"/disconnect", func(t *testing.T) {
			f := newEditSaveFixture(t, target)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.backend.afterWrite = cancel
			w := f.putDraftResponse(ctx, f.id, replacement)
			if ctx.Err() == nil || w.Code != http.StatusInternalServerError {
				t.Fatalf("cancellation: status %d, error %v", w.Code, ctx.Err())
			}
			f.checkUnchanged(t)
		})
		for _, stage := range []string{"registration", "link"} {
			t.Run(target+"/"+stage, func(t *testing.T) {
				f := newEditSaveFixture(t, target)
				table, condition := "user_files", "NEW.user_id = '"+f.userID+"' AND NEW.file_type = 'edit'"
				if stage == "link" {
					table, condition = "activities", "NEW.id = '"+f.id+"' AND NEW.sidecar_file_id IS NOT NULL"
				}
				fn := "fail_edit_save_" + randomHex(6)
				_, err := f.pool.Exec(t.Context(), `CREATE FUNCTION `+fn+`() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'save rejected'; END $$;
					CREATE TRIGGER `+fn+` BEFORE INSERT OR UPDATE ON `+table+` FOR EACH ROW
					WHEN (`+condition+`) EXECUTE FUNCTION `+fn+`()`)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if _, err := f.pool.Exec(context.Background(), "DROP FUNCTION "+fn+"() CASCADE"); err != nil {
						t.Error(err)
					}
				})
				if w := f.putDraftResponse(t.Context(), f.id, replacement); w.Code != http.StatusInternalServerError {
					t.Fatalf("%s failure: status %d", stage, w.Code)
				}
				f.checkUnchanged(t)
			})
		}
	}
}

func TestEditReadDuringSave(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			f := newEditSaveFixture(t, target)
			// The reader already holds the old path. Finish another save
			// before opening it, so the first open really does miss.
			f.backend.beforeRead = func() {
				f.backend.afterWrite = func() {
					if got := f.getEditDraft(t, f.id); len(got.Edits) != 1 || got.Edits[0].Type != "smooth_hr" {
						t.Fatalf("edits before registration: %+v", got.Edits)
					}
				}
				f.putDraft(t, f.id, []editor.Edit{{Type: "smooth_gps"}})
				if _, err := os.Stat(filepath.Join(f.backend.BasePath(), f.old.Path)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("old file not retired: %v", err)
				}
			}
			if code, got := f.getDraft(t, f.id); code != http.StatusOK || len(got.Edits) != 1 || got.Edits[0].Type != "smooth_gps" {
				t.Fatalf("concurrent read: status %d, edits %+v", code, got.Edits)
			}
		})
	}
}

type beforeEditOpen struct {
	shadowfs.ShadowFS
	before func()
}

func (fs *beforeEditOpen) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	if before := fs.before; before != nil {
		fs.before = nil
		before()
	}
	return fs.ShadowFS.Get(ctx, userID, fileID)
}

func TestEditSaveLegacy(t *testing.T) {
	f := newEditSaveFixture(t, "local")
	// Earlier versions stored every local draft under the activity ID.
	base := f.backend.BasePath()
	fixed := filepath.Join(filepath.Dir(f.old.Path), f.id+".json")
	if err := os.Rename(filepath.Join(base, f.old.Path), filepath.Join(base, fixed)); err != nil {
		t.Fatal(err)
	}
	f.old.Path = fixed
	if _, err := f.pool.Exec(t.Context(), "UPDATE user_files SET parent_id = NULL, parent_type = NULL, storage_path = $2 WHERE id = $1", f.old.ID, fixed); err != nil {
		t.Fatal(err)
	}
	replacement := []editor.Edit{{Type: "smooth_gps"}}
	f.backend.failWrite = true
	if w := f.putDraftResponse(t.Context(), f.id, replacement); w.Code != http.StatusInternalServerError {
		t.Fatalf("write failure: status %d", w.Code)
	}
	f.checkUnchanged(t)
	f.backend.failWrite = false
	// A restore also left an owned record. Resolve the legacy link,
	// then let a save consolidate the two before opening the old row.
	rec, err := f.h.ShadowFS.Put(t.Context(), shadowfs.FileEntry{
		UserID: f.userID, FileType: "edit", FileName: "draft.json", ContentType: "application/json",
		ParentType: new("activity"), ParentID: &f.id,
	}, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	f.h.ShadowFS = &beforeEditOpen{ShadowFS: f.h.ShadowFS, before: func() { f.putDraft(t, f.id, replacement) }}
	got := f.getEditDraft(t, f.id)
	if len(got.Edits) != 1 || got.Edits[0].Type != "smooth_gps" || sidecarFileIDFor(t, f.sportFlowFixture, f.id) != rec.ID {
		t.Fatalf("updated edits: %+v", got.Edits)
	}
	if _, err := os.Stat(filepath.Join(base, fixed)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy file not retired: %v", err)
	}
}
