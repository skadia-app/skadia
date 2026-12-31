package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// A stored fusion with everything a revert touches: the result has its own
// original, streams and a direct photo, and holds the photo of a source.
type revertFixture struct {
	singleDeleteFixture
	result, source, other            string
	resultFile, sourceFile           string
	directPhotoFile, sourcePhotoFile string
}

func newRevertFixture(t *testing.T) revertFixture {
	t.Helper()
	ctx := t.Context()
	f := revertFixture{singleDeleteFixture: newSingleDeleteFixture(t, 8)}
	t.Cleanup(shutdown.Reset)
	f.result, f.resultFile = f.activity(t, "")
	f.source, f.sourceFile = f.activity(t, f.result)
	f.other, _ = f.activity(t, f.result)
	for _, id := range []string{f.source, f.other} {
		if _, err := f.pool.Exec(ctx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
			VALUES ($1, $2, 'hr', $3)`, f.result, id, f.user); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, f.h.DB, f.result, []model.StreamPoint{
		{Time: now, HeartRate: new(int16(130))}, {Time: now.Add(time.Second), HeartRate: new(int16(132))},
	})
	f.directPhotoFile = f.photo(t, "")
	f.sourcePhotoFile = f.photo(t, f.source)
	return f
}

func (f revertFixture) photo(t *testing.T, sourceID string) string {
	t.Helper()
	id, parentType := uuid.NewString(), "photo"
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO activity_photos
		(id, activity_id, user_id, original_filename, content_type, file_size_bytes, source_activity_id)
		VALUES ($1, $2, $3, 'photo.jpg', 'image/jpeg', 5, NULLIF($4, '')::uuid)`, id, f.result, f.user, sourceID); err != nil {
		t.Fatal(err)
	}
	rec, err := f.h.ShadowFS.Put(t.Context(), shadowfs.FileEntry{
		UserID: f.user, FileType: "media", FileName: id + ".jpg", ContentType: "image/jpeg", SizeBytes: 5,
		ParentType: &parentType, ParentID: &id,
		Tags: map[string]string{"year": "2026", "month": "01", "day": "01", "time": id, "sport": "cycling"},
	}, bytes.NewBufferString("photo"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `UPDATE activity_photos SET file_id = $1 WHERE id = $2`, rec.ID, id); err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func (f revertFixture) revert(ctx context.Context) *httptest.ResponseRecorder {
	return f.revertID(ctx, f.result)
}

func (f revertFixture) revertID(ctx context.Context, id string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(withUserAndAdmin(ctx, f.user, false),
		http.MethodPost, "/api/v1/activities/"+id+"/revert-fusion", nil)
	f.h.RevertFusion(rr, injectChiURLParam(req, "id", id))
	return rr
}

func (f revertFixture) fileExists(t *testing.T, id string) bool {
	t.Helper()
	file, err := f.h.ShadowFS.Get(t.Context(), f.user, id)
	if err != nil {
		return false
	}
	_ = file.Close()
	return true
}

func (f revertFixture) assertUnchanged(t *testing.T) {
	t.Helper()
	var hidden, memberships, samples, photos int
	if err := f.pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM activities s JOIN activities r ON r.id = s.parent_id WHERE r.id = $1),
		(SELECT count(*) FROM activity_fusion_memberships WHERE merged_id = $1),
		(SELECT count(*) FROM activity_streams WHERE activity_id = $1),
		(SELECT count(*) FROM activity_photos WHERE activity_id = $1)`, f.result).
		Scan(&hidden, &memberships, &samples, &photos); err != nil {
		t.Fatal(err)
	}
	if hidden != 2 || memberships != 2 || samples != 2 || photos != 2 {
		t.Errorf("hidden sources = %d, memberships = %d, samples = %d, photos = %d; want 2 each", hidden, memberships, samples, photos)
	}
	for _, id := range []string{f.resultFile, f.sourceFile, f.directPhotoFile, f.sourcePhotoFile} {
		if !f.fileExists(t, id) {
			t.Errorf("a failed revert deleted file %s", id)
		}
	}
}

func (f revertFixture) assertReverted(t *testing.T) {
	t.Helper()
	var activities, visible, memberships, samples, photos int
	if err := f.pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM activities WHERE user_id = $2),
		(SELECT count(*) FROM activities WHERE id IN ($3, $4) AND parent_id IS NULL),
		(SELECT count(*) FROM activity_fusion_memberships WHERE merged_id = $1),
		(SELECT count(*) FROM activity_streams WHERE activity_id = $1),
		(SELECT count(*) FROM activity_photos WHERE user_id = $2 AND activity_id IN ($3, $4) AND source_activity_id IS NULL)`,
		f.result, f.user, f.source, f.other).Scan(&activities, &visible, &memberships, &samples, &photos); err != nil {
		t.Fatal(err)
	}
	if activities != 2 || visible != 2 || memberships != 0 || samples != 0 || photos != 2 {
		t.Errorf("activities = %d, visible sources = %d, memberships = %d, samples = %d, source photos = %d; want 2, 2, 0, 0, 2",
			activities, visible, memberships, samples, photos)
	}
	for id, want := range map[string]bool{f.resultFile: false, f.directPhotoFile: true, f.sourceFile: true, f.sourcePhotoFile: true} {
		if got := f.fileExists(t, id); got != want {
			t.Errorf("file %s exists = %t, want %t", id, got, want)
		}
	}
}

func TestRevertFusionFailureChangesNothingAndCanBeRetried(t *testing.T) {
	t.Run("result_cannot_be_deleted", func(t *testing.T) {
		f := newRevertFixture(t)
		ctx := context.Background()
		// A foreign key without an action makes the real DELETE fail.
		schema := pgx.Identifier{"revert_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
		if _, err := f.pool.Exec(ctx, `CREATE SCHEMA `+schema); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := f.pool.Exec(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
				t.Errorf("drop guard: %v", err)
			}
		}()
		if _, err := f.pool.Exec(ctx, `CREATE TABLE `+schema+`.guard (activity_id uuid REFERENCES public.activities(id))`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `INSERT INTO `+schema+`.guard VALUES ($1)`, f.result); err != nil {
			t.Fatal(err)
		}
		if rr := f.revert(t.Context()); rr.Code != http.StatusInternalServerError {
			t.Fatalf("blocked revert: %d %s", rr.Code, rr.Body.String())
		}
		f.assertUnchanged(t)

		if _, err := f.pool.Exec(ctx, `DELETE FROM `+schema+`.guard`); err != nil {
			t.Fatal(err)
		}
		if rr := f.revert(t.Context()); rr.Code != http.StatusNoContent {
			t.Fatalf("retry: %d %s", rr.Code, rr.Body.String())
		}
		f.assertReverted(t)
	})

	t.Run("commit_fails", func(t *testing.T) {
		f := newRevertFixture(t)
		f.h.TxFactory = func(ctx context.Context) (pgx.Tx, error) {
			tx, err := f.pool.Begin(ctx)
			return failingCommitTx{tx}, err
		}
		if rr := f.revert(t.Context()); rr.Code != http.StatusInternalServerError {
			t.Fatalf("revert without commit: %d %s", rr.Code, rr.Body.String())
		}
		f.assertUnchanged(t)

		f.h.TxFactory = nil
		if rr := f.revert(t.Context()); rr.Code != http.StatusNoContent {
			t.Fatalf("retry: %d %s", rr.Code, rr.Body.String())
		}
		f.assertReverted(t)
	})
}

type failingCommitTx struct{ pgx.Tx }

func (tx failingCommitTx) Commit(ctx context.Context) error {
	if err := tx.Rollback(ctx); err != nil {
		return err
	}
	return errors.New("connection lost before commit")
}

// A client that leaves once the revert has started must not undo it.
func TestRevertFusionFinishesWithoutClient(t *testing.T) {
	f := newRevertFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.h.TxFactory = func(txCtx context.Context) (pgx.Tx, error) {
		tx, err := f.pool.Begin(txCtx)
		cancel()
		return tx, err
	}
	if rr := f.revert(ctx); rr.Code != http.StatusNoContent {
		t.Fatalf("revert: %d %s", rr.Code, rr.Body.String())
	}
	f.assertReverted(t)
}

func TestRevertFusionAcceptsAnotherSpellingOfTheID(t *testing.T) {
	f := newRevertFixture(t)
	if rr := f.revertID(t.Context(), strings.ToUpper(f.result)); rr.Code != http.StatusNoContent {
		t.Fatalf("revert: %d %s", rr.Code, rr.Body.String())
	}
	f.assertReverted(t)
}
