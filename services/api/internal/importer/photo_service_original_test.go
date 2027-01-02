package importer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// photoTest imports photos as one account and looks at what is stored as the
// owner of the database.
type photoTest struct {
	*testing.T
	svc     *Service
	fixture *pgxpool.Pool
	dir     string
	user    string
	ctx     context.Context
}

const storagePathSQL = `SELECT storage_path FROM user_files WHERE id = $1`

var questionTime = time.Date(2031, 5, 4, 9, 0, 0, 0, time.UTC)

func newPhotoTest(t *testing.T, maxUserBytes int64) *photoTest {
	t.Helper()
	pool, accounts := strict.Open(t)
	return newPhotoTestOn(t, maxUserBytes, pool, accounts)
}

func newPhotoTestOn(t *testing.T, maxUserBytes int64, pool *pgxpool.Pool, accounts *dbaccount.Switch) *photoTest {
	t.Helper()
	fixture := testdb.Open(t)
	dir := t.TempDir()
	svc := NewService(&database.DB{Pool: pool, Accounts: accounts},
		shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, maxUserBytes, "", "", ""), nil)
	t.Cleanup(svc.Close)
	q := &photoTest{T: t, svc: svc, fixture: fixture, dir: dir}
	return q.as(insertImporterPhotoTestUser(t, fixture))
}

// as returns the same installation as seen by another account.
func (q *photoTest) as(user string) *photoTest {
	other := *q
	other.user, other.ctx = user, dbaccount.As(q.Context(), user)
	return &other
}

// activity adds an activity of an hour that starts at questionTime + offset.
func (q *photoTest) activity(offset time.Duration) string {
	q.Helper()
	start := questionTime.Add(offset)
	act, err := (&database.DB{Pool: q.fixture}).InsertActivity(q.Context(), q.user, &model.ActivityData{
		SportType: "cycling", StartedAt: start, EndedAt: start.Add(time.Hour), FileHash: uuid.NewString(),
	})
	if err != nil {
		q.Fatal(err)
	}
	return act.ID
}

// photo returns a photo of the given size, taken half an hour after questionTime.
func (q *photoTest) photo(size int) []byte {
	q.Helper()
	return exiftest.JPEG(q, encodeJPEGImage(q.T, photoPatternImage(size, size), 90),
		exiftest.Tags{Original: questionTime.Add(30 * time.Minute).Format("2006:01:02 15:04:05"), OriginalOffset: "+00:00"})
}

func (q *photoTest) attach(photo []byte, activityID string) (*PhotoResult, error) {
	return q.svc.ProcessPhotoWithOptions(q.ctx, q.user, activityID, photo, PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg"},
		PhotoProcessOptions{EnforceActivityPhotoLimit: true})
}

func (q *photoTest) text(sql string, args ...any) (value string) {
	q.Helper()
	if err := q.fixture.QueryRow(q.Context(), sql, args...).Scan(&value); err != nil {
		q.Fatalf("%s: %v", sql, err)
	}
	return value
}

// check compares the open questions, the import log entries that wait for one,
// the photos on an activity, the discarded photos and the stored originals.
func (q *photoTest) check(step string, open, waiting, attached, discarded, files int) {
	q.Helper()
	const format = "%d open, %d waiting, %d attached, %d discarded, %d files"
	want := fmt.Sprintf(format, open, waiting, attached, discarded, files)
	if got := q.text(`SELECT format('%s open, %s waiting, %s attached, %s discarded, %s files',
		(SELECT count(*) FROM import_queue WHERE user_id = $1 AND status = 'pending'),
		(SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'queued'),
		(SELECT count(*) FROM activity_photos WHERE user_id = $1 AND activity_id IS NOT NULL),
		(SELECT count(*) FROM import_ignored_photos WHERE user_id = $1),
		(SELECT count(*) FROM user_files WHERE user_id = $1 AND file_type = 'media' AND status = 'active'))`, q.user); got != want {
		q.Errorf("%s: %s, want %s", step, got, want)
	}
	q.checkFiles(step)
}

// checkFiles requires a readable file for every open question and every photo.
func (q *photoTest) checkFiles(step string) {
	q.Helper()
	rows, err := q.fixture.Query(q.Context(), `
		SELECT COALESCE(metadata->>'file_store_id', ''), COALESCE(file_size_bytes, 0) FROM import_queue WHERE user_id = $1 AND status = 'pending'
		UNION ALL SELECT COALESCE(file_id::text, ''), file_size_bytes FROM activity_photos WHERE user_id = $1`, q.user)
	if err != nil {
		q.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var size int64
		if err := rows.Scan(&id, &size); err != nil {
			q.Fatal(err)
		}
		if state, err := q.svc.ShadowFS.CheckFile(q.ctx, q.user, id, size); err != nil || state != shadowfs.FileIntact {
			q.Errorf("%s: file %q of a question or photo is missing, %v", step, id, err)
		}
	}
	if err := rows.Err(); err != nil {
		q.Fatal(err)
	}
}

func (q *photoTest) lose(fileID string) {
	q.Helper()
	if err := os.Remove(filepath.Join(q.dir, q.text(storagePathSQL, fileID))); err != nil {
		q.Fatal(err)
	}
}

// afterPut runs once, right after the first file of the type was stored.
func (q *photoTest) afterPut(fileType string, run func()) {
	done := false
	inner := q.svc.ShadowFS
	q.svc.ShadowFS = &photoReplacementStorageObserver{ShadowFS: inner, afterPut: func(entry shadowfs.FileEntry, _ shadowfs.FileRecord) {
		if !done && entry.FileType == fileType {
			done = true
			run()
		}
	}}
	q.Cleanup(func() {
		if !done {
			q.Errorf("no %s was stored", fileType)
		}
	})
}

// A photo that comes again brings back its original, its thumbnail and its
// preview, as far as they are missing.
func TestKnownPhotoReplacesItsMissingFiles(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo, activity := q.photo(2800), q.activity(0)
	first, err := q.attach(photo, activity)
	if err != nil {
		t.Fatal(err)
	}
	const fileSQL = `SELECT file_id FROM activity_photos WHERE id = $1`
	const copySQL = `SELECT id FROM user_files WHERE parent_id = $1 AND file_type = 'preview' AND status = 'active'`
	original, preview := q.text(fileSQL, first.PhotoID), q.text(copySQL, first.PhotoID)
	again := func(step string) {
		t.Helper()
		if result, err := q.attach(photo, activity); err != nil || result.Status != "duplicate_exact" || result.PhotoID != first.PhotoID {
			t.Fatalf("%s = %+v, %v", step, result, err)
		}
		q.check(step, 0, 0, 1, 0, 1)
	}
	again("nothing missing")
	if got := q.text(fileSQL, first.PhotoID); got != original {
		t.Errorf("original %s, want %s to stay", got, original)
	}
	q.lose(original)
	q.lose(preview)
	again("original missing")
	if got := q.text(copySQL, first.PhotoID); got == preview {
		t.Error("the missing preview was not made again")
	}
	rc, err := q.svc.ShadowFS.Get(q.ctx, q.user, q.text(fileSQL, first.PhotoID))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, photo) {
		t.Errorf("original of %d bytes, %v, want the photo", len(got), err)
	}
}

func TestSimilarPhotoReplacesAMissingOriginal(t *testing.T) {
	q := newPhotoTest(t, 0)
	setPhotoPhashThreshold(t, q.fixture, q.user, 64)
	activity := q.activity(0)
	large, err := q.attach(q.photo(600), activity)
	if err != nil {
		t.Fatal(err)
	}
	q.lose(q.text(`SELECT file_id FROM activity_photos WHERE id = $1`, large.PhotoID))
	if result, err := q.attach(q.photo(300), activity); err != nil || result.Status != "replaced" || result.PhotoID != large.PhotoID {
		t.Fatalf("smaller photo = %+v, %v, want it in place of the missing one", result, err)
	}
	q.check("replaced", 0, 0, 1, 1, 1)
}

// Somebody edited the original in the library folder. The reconciliation of the
// storage only takes the new size over to the record of the file.
func TestEditedOriginalIsNeverDeleted(t *testing.T) {
	edited := []byte("synthetic edit of the photo")
	const originalSQL = `SELECT file_id FROM activity_photos WHERE id = $1`
	prepare := func(t *testing.T, size int) (q *photoTest, photo []byte, activity, photoID, original string) {
		q = newPhotoTest(t, 0)
		setPhotoPhashThreshold(t, q.fixture, q.user, 64)
		photo, activity = q.photo(size), q.activity(0)
		first, err := q.attach(photo, activity)
		if err != nil {
			t.Fatal(err)
		}
		original = q.text(originalSQL, first.PhotoID)
		if err := os.WriteFile(filepath.Join(q.dir, q.text(storagePathSQL, original)), edited, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := q.fixture.Exec(t.Context(), `UPDATE user_files SET size_bytes = $2 WHERE id = $1`, original, len(edited)); err != nil {
			t.Fatal(err)
		}
		return q, photo, activity, first.PhotoID, original
	}
	stored := func(q *photoTest, step, fileID, status string, want []byte) {
		q.Helper()
		if got := q.text(`SELECT COALESCE((SELECT status FROM user_files WHERE id = $1), 'deleted')`, fileID); got != status {
			q.Fatalf("%s: file is %s, want %s", step, got, status)
		}
		if got, err := os.ReadFile(filepath.Join(q.dir, q.text(storagePathSQL, fileID))); err != nil || !bytes.Equal(got, want) {
			q.Errorf("%s: %d bytes, %v, want %d", step, len(got), err, len(want))
		}
	}

	t.Run("smaller similar photo", func(t *testing.T) {
		q, _, activity, photoID, original := prepare(t, 600)
		if result, err := q.attach(q.photo(300), activity); err != nil || result.Status != "duplicate_phash" {
			t.Fatalf("result = %+v, %v, want the photo to stay", result, err)
		}
		if got := q.text(originalSQL, photoID); got != original {
			t.Errorf("original %s, want %s", got, original)
		}
		stored(q, "edited file", original, "active", edited)
	})
	t.Run("larger similar photo", func(t *testing.T) {
		q, _, activity, photoID, original := prepare(t, 300)
		larger := q.photo(600)
		if result, err := q.attach(larger, activity); err != nil || result.Status != "replaced" {
			t.Fatalf("result = %+v, %v, want a replacement", result, err)
		}
		stored(q, "edited file", original, "archived", edited)
		stored(q, "original", q.text(originalSQL, photoID), "active", larger)
	})
	for name, deliver := range map[string]func(q *photoTest, photo []byte, activity string) error{
		"same photo": func(q *photoTest, photo []byte, activity string) error {
			_, err := q.attach(photo, activity)
			return err
		},
		"answer about the same photo": func(q *photoTest, photo []byte, activity string) error {
			_, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, q.twin(photo), activity)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			q, photo, activity, photoID, original := prepare(t, 600)
			if err := deliver(q, photo, activity); err != nil {
				t.Fatal(err)
			}
			q.check(name, 0, 0, 1, 0, 1)
			stored(q, "edited file", original, "archived", edited)
			stored(q, "original", q.text(originalSQL, photoID), "active", photo)
		})
	}
}

// Photos from earlier versions can be without an activity.
func TestMissingOriginalOfAPhotoWithoutActivityIsRestored(t *testing.T) {
	for name, deliver := range map[string]func(q *photoTest, photo []byte, activity string) error{
		"upload to the activity": func(q *photoTest, photo []byte, activity string) error {
			_, err := q.attach(photo, activity)
			return err
		},
		"answer": func(q *photoTest, photo []byte, activity string) error {
			_, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, q.want(photo, true, "queued").QueueEntryID, activity)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo, activity := q.photo(60), q.activity(100*time.Hour)
			first, err := q.attach(photo, activity)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.fixture.Exec(t.Context(), `UPDATE activity_photos SET activity_id = NULL WHERE id = $1`, first.PhotoID); err != nil {
				t.Fatal(err)
			}
			q.lose(q.text(`SELECT file_id FROM activity_photos WHERE id = $1`, first.PhotoID))
			if err := deliver(q, photo, activity); err != nil {
				t.Fatal(err)
			}
			q.check(name, 0, 0, 1, 0, 1)
			if got := q.text(`SELECT activity_id FROM activity_photos WHERE id = $1`, first.PhotoID); got != activity {
				t.Errorf("photo on %s, want %s", got, activity)
			}
		})
	}
}
