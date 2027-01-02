package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// photoQuestions runs the requests around a waiting photo as its account.
type photoQuestions struct {
	*testing.T
	h        *Handler
	fixture  *pgxpool.Pool
	dir      string
	user     string
	activity string
	ctx      context.Context
}

func newPhotoQuestions(t *testing.T) *photoQuestions {
	t.Helper()
	pool, accounts := strict.Open(t)
	fixture := fusionTestPool(t)
	user := insertTestUser(t, fixture)
	dir := t.TempDir()
	db := &database.DB{Pool: pool, Accounts: accounts}
	fs := shadowfs.NewUnifiedShadowFS(pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
	svc := importer.NewService(db, fs, nil)
	t.Cleanup(svc.Close)
	return &photoQuestions{
		T: t, h: &Handler{DB: db, ShadowFS: fs, ImportService: svc}, fixture: fixture, dir: dir, user: user,
		activity: insertMinimalActivity(t, &database.DB{Pool: fixture}, user), ctx: dbaccount.As(t.Context(), user),
	}
}

// upload sends the photo without naming an activity.
func (q *photoQuestions) upload(data []byte) mediaUploadResult {
	q.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("files", "synthetic.jpg")
	if err != nil {
		q.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		q.Fatal(err)
	}
	if err := form.Close(); err != nil {
		q.Fatal(err)
	}
	req := httptest.NewRequestWithContext(withUserAndAdmin(q.ctx, q.user, false), http.MethodPost, "/upload/media", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rec := httptest.NewRecorder()
	q.h.UploadMedia(rec, req)
	var response struct{ Results []mediaUploadResult }
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Results) != 1 {
		q.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	return response.Results[0]
}

// ask uploads a photo that leads to a question and returns its ID.
func (q *photoQuestions) ask(data []byte) string {
	q.Helper()
	result := q.upload(data)
	if result.Status != "queued" || result.QueueID == nil {
		q.Fatalf("upload = %+v, want a question", result)
	}
	return *result.QueueID
}

// uploadToActivity sends the photo from the page of the activity.
func (q *photoQuestions) uploadToActivity(data []byte) {
	q.Helper()
	req := newPhotoUploadRequest(q.T, q.user, q.activity, "synthetic.jpg", data)
	rec := httptest.NewRecorder()
	q.h.UploadActivityPhoto(rec, req.WithContext(dbaccount.As(req.Context(), q.user)))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		q.Fatalf("upload to the activity = %d %s", rec.Code, rec.Body)
	}
}

func (q *photoQuestions) request(handle http.HandlerFunc, method, id, body string) *httptest.ResponseRecorder {
	q.Helper()
	req := httptest.NewRequestWithContext(withUserAndAdmin(q.ctx, q.user, false), method, "/import-queue/"+id, strings.NewReader(body))
	rec := httptest.NewRecorder()
	handle(rec, injectChiURLParam(req, "id", id))
	return rec
}

func (q *photoQuestions) answer(id string) *httptest.ResponseRecorder {
	q.Helper()
	return q.request(q.h.AssignImportQueueItem, http.MethodPost, id, `{"activity_id":"`+q.activity+`"}`)
}

// oldQuestion adds a question as earlier versions did for an upload, also next
// to one about the same file.
func (q *photoQuestions) oldQuestion(data []byte) (id, fileID string) {
	q.Helper()
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	rec, err := q.h.ShadowFS.Put(q.ctx, shadowfs.FileEntry{
		UserID: q.user, FileType: "media", ContentType: "image/jpeg", FileName: "synthetic.jpg", SizeBytes: int64(len(data)), FileHash: hash,
	}, bytes.NewReader(data))
	if err != nil {
		q.Fatal(err)
	}
	size := int64(len(data))
	id, err = q.h.DB.CreateImportQueueItem(q.ctx, database.ImportQueueItem{
		UserID: q.user, QueueType: "image_no_exif", OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg", FileSizeBytes: &size,
		Metadata: map[string]any{"file_store_id": rec.ID},
	})
	if err != nil {
		q.Fatal(err)
	}
	if _, err := q.fixture.Exec(q.ctx, `INSERT INTO import_log (user_id, source_platform, filename, file_hash, status, metadata)
		VALUES ($1, 'upload', 'synthetic.jpg', $2, 'queued', jsonb_build_object('queue_id', $3::text))`, q.user, hash, id); err != nil {
		q.Fatal(err)
	}
	return id, rec.ID
}

// lose removes a stored file behind the back of the library. With record, the
// reconciliation of the storage has noticed it already.
func (q *photoQuestions) lose(fileID string, record bool) {
	q.Helper()
	var path string
	if err := q.fixture.QueryRow(q.ctx, `SELECT storage_path FROM user_files WHERE id = $1`, fileID).Scan(&path); err != nil {
		q.Fatal(err)
	}
	if err := os.Remove(filepath.Join(q.dir, path)); err != nil {
		q.Fatal(err)
	}
	if record {
		if _, err := q.fixture.Exec(q.ctx, `DELETE FROM user_files WHERE id = $1`, fileID); err != nil {
			q.Fatal(err)
		}
	}
}

func (q *photoQuestions) text(sql string, args ...any) (value string) {
	q.Helper()
	if err := q.fixture.QueryRow(q.ctx, sql, args...).Scan(&value); err != nil {
		q.Fatalf("%s: %v", sql, err)
	}
	return value
}

// state counts the open questions, the import log entries that wait for one,
// and the photos on an activity.
func (q *photoQuestions) state() string {
	q.Helper()
	return q.text(`SELECT concat_ws(', ',
		(SELECT count(*) FROM import_queue WHERE user_id = $1 AND status = 'pending') || ' open',
		(SELECT count(*) FROM import_log WHERE user_id = $1 AND status = 'queued') || ' waiting',
		(SELECT count(*) FROM activity_photos WHERE user_id = $1 AND activity_id IS NOT NULL) || ' attached')`, q.user)
}

func (q *photoQuestions) check(step, want string) {
	q.Helper()
	if got := q.state(); got != want {
		q.Errorf("%s: %s, want %s", step, got, want)
	}
}

func (q *photoQuestions) checkFile(step, fileID string, want []byte) {
	q.Helper()
	rc, err := q.h.ShadowFS.Get(q.ctx, q.user, fileID)
	if err != nil {
		q.Errorf("%s: file cannot be read: %v", step, err)
		return
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, want) {
		q.Errorf("%s: %d bytes, %v, want the %d bytes of the photo", step, len(got), err, len(want))
	}
}

const photoOriginalSQL = `SELECT COALESCE(file_id::text, '') FROM activity_photos WHERE user_id = $1`

func TestUploadedPhotoHasOneQuestion(t *testing.T) {
	photo := jpegPatternTestImage(t, 48, 48, 90)
	t.Run("uploaded twice", func(t *testing.T) {
		q := newPhotoQuestions(t)
		first, second := q.ask(photo), q.ask(photo)
		if first != second {
			q.Errorf("questions %s and %s, want the same one", first, second)
		}
		q.check("second upload", "1 open, 2 waiting, 0 attached")
		if rec := q.answer(first); rec.Code != http.StatusCreated {
			q.Errorf("answer = %d %s", rec.Code, rec.Body)
		}
		q.check("answered", "0 open, 0 waiting, 1 attached")
	})
	t.Run("imported before", func(t *testing.T) {
		q := newPhotoQuestions(t)
		imported, err := q.h.ImportService.ProcessOrphanPhoto(q.ctx, q.user, photo, importer.PhotoMetadata{OriginalFilename: "import.jpg", ContentType: "image/jpeg"})
		if err != nil || imported.Status != "queued" {
			q.Fatalf("import = %+v, %v", imported, err)
		}
		if id := q.ask(photo); id != imported.QueueEntryID {
			q.Errorf("question %s, want the one of the import, %s", id, imported.QueueEntryID)
		}
		q.check("upload", "1 open, 1 waiting, 0 attached")
	})
}

func TestUploadToActivityClosesTheQuestion(t *testing.T) {
	q := newPhotoQuestions(t)
	photo := jpegPatternTestImage(t, 48, 48, 90)
	id := q.ask(photo)
	waiting := q.text(`SELECT metadata->>'file_store_id' FROM import_queue WHERE id = $1`, id)
	q.uploadToActivity(photo)
	q.check("uploaded to the activity", "0 open, 0 waiting, 1 attached")
	if got := q.text(`SELECT count(*)::text FROM user_files WHERE id = $1`, waiting); got != "0" {
		q.Error("the file of the question is still stored")
	}
	if got := q.text(`SELECT concat_ws(' ', status, activity_id) FROM import_log WHERE user_id = $1 ORDER BY created_at LIMIT 1`, q.user); got != "completed "+q.activity {
		q.Errorf("import log of the question: %s", got)
	}
}

func TestMissingPhotoOriginalIsRestored(t *testing.T) {
	photo := jpegPatternTestImage(t, 2800, 300, 90) // Large enough for a preview.
	for _, record := range []bool{false, true} {
		for name, deliver := range map[string]func(q *photoQuestions, id string){
			"answer": func(q *photoQuestions, id string) {
				if rec := q.answer(id); rec.Code != http.StatusCreated {
					q.Errorf("answer = %d %s", rec.Code, rec.Body)
				}
			},
			"upload to the activity": func(q *photoQuestions, _ string) { q.uploadToActivity(photo) },
			"upload": func(q *photoQuestions, _ string) {
				if result := q.upload(photo); result.Status != "duplicate" {
					q.Errorf("upload = %+v, want duplicate", result)
				}
			},
		} {
			t.Run(fmt.Sprintf("%s, noticed %t", name, record), func(t *testing.T) {
				q := newPhotoQuestions(t)
				q.uploadToActivity(photo)
				photoID := q.text(`SELECT id FROM activity_photos WHERE user_id = $1`, q.user)
				question, waiting := q.oldQuestion(photo)
				q.lose(q.text(photoOriginalSQL, q.user), record)
				for _, kind := range []string{"thumb", "preview"} {
					q.lose(q.text(`SELECT id FROM user_files WHERE parent_id = $1 AND file_type = $2`, photoID, kind), record)
				}

				deliver(q, question)
				q.check(name, "0 open, 0 waiting, 1 attached")
				if got := q.text(`SELECT id FROM activity_photos WHERE user_id = $1`, q.user); got != photoID {
					q.Errorf("photo %s, want it to stay %s", got, photoID)
				}
				q.checkFile(name, q.text(photoOriginalSQL, q.user), photo)
				if got := q.text(`SELECT count(*)::text FROM user_files WHERE id = $1`, waiting); got != "0" {
					q.Error("the file of the question is still stored")
				}
				if got := q.text(`SELECT string_agg(file_type, ' ' ORDER BY file_type) FROM user_files WHERE user_id = $1`, q.user); got != "media preview thumb" {
					q.Errorf("stored files: %s", got)
				}
			})
		}
	}
}

func TestQuestionGetsItsFileBack(t *testing.T) {
	photo := jpegPatternTestImage(t, 48, 48, 90)
	for _, record := range []bool{false, true} {
		for _, twins := range []bool{false, true} {
			t.Run(fmt.Sprintf("two questions %t, noticed %t", twins, record), func(t *testing.T) {
				q := newPhotoQuestions(t)
				question, fileID := q.oldQuestion(photo)
				entries := 2
				if twins {
					q.oldQuestion(photo) // The newer one still has its file.
					entries++
				}
				q.lose(fileID, record)
				if got := q.ask(photo); got != question {
					q.Errorf("question %s, want the oldest one, %s", got, question)
				}
				q.check("uploaded again", fmt.Sprintf("1 open, %d waiting, 0 attached", entries))
				fileID = q.text(`SELECT metadata->>'file_store_id' FROM import_queue WHERE id = $1`, question)
				q.checkFile("question", fileID, photo)
				if got := q.text(`SELECT count(*)::text FROM user_files WHERE user_id = $1 AND file_type = 'media'`, q.user); got != "1" {
					q.Errorf("%s stored photos, want 1", got)
				}
				if rec := q.answer(question); rec.Code != http.StatusCreated {
					q.Errorf("answer = %d %s", rec.Code, rec.Body)
				}
				q.check("answered", "0 open, 0 waiting, 1 attached")
			})
		}
	}
}

// A question can still be open in another window.
func TestClosedPhotoQuestionIsAConflict(t *testing.T) {
	q := newPhotoQuestions(t)
	conflict := func(step string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"photo_question_closed"`) {
			t.Errorf("%s = %d %s, want a conflict with its own code", step, rec.Code, rec.Body)
		}
	}
	reopen := func(id string) *httptest.ResponseRecorder {
		return q.request(q.h.PatchImportQueueItem, http.MethodPatch, id, `{"status":"pending"}`)
	}
	discard := func(id string) *httptest.ResponseRecorder {
		return q.request(q.h.DeleteImportQueueItem, http.MethodDelete, id, "")
	}
	answered := q.ask(jpegPatternTestImage(t, 48, 48, 90))
	if rec := reopen(answered); rec.Code != http.StatusNoContent {
		t.Errorf("open question = %d %s", rec.Code, rec.Body)
	}
	if rec := q.answer(answered); rec.Code != http.StatusCreated {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body)
	}
	conflict("second answer", q.answer(answered))
	conflict("open again", reopen(answered))
	// The question shows that the user put the photo there.
	notDiscarded := func(step, id string) {
		t.Helper()
		conflict(step+", discard", discard(id))
		conflict(step+", dismiss", q.request(q.h.PatchImportQueueItem, http.MethodPatch, id, `{"status":"dismissed"}`))
		if got := q.text(`SELECT COALESCE((SELECT status FROM import_queue WHERE id = $1), 'gone')`, id); got != "resolved" {
			t.Errorf("%s: question is %s, want it to stay resolved", step, got)
		}
	}
	notDiscarded("answered", answered)

	discarded := q.ask(jpegPatternTestImage(t, 60, 20, 90))
	for _, step := range []string{"discard", "second discard"} {
		if rec := discard(discarded); rec.Code != http.StatusNoContent {
			t.Fatalf("%s = %d %s", step, rec.Code, rec.Body)
		}
	}
	conflict("answer after a discard", q.answer(discarded))

	photo := jpegPatternTestImage(t, 20, 60, 90)
	closed := q.ask(photo)
	q.uploadToActivity(photo)
	conflict("answer to a closed question", q.answer(closed))
	notDiscarded("closed", closed)
	q.check("nothing else changed", "0 open, 0 waiting, 2 attached")
	conflict("unknown question", q.answer(uuid.NewString()))

	other, err := q.h.DB.CreateImportQueueItem(q.ctx, database.ImportQueueItem{UserID: q.user, QueueType: "duplicate", OriginalFilename: "ride.gpx"})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"dismissed", "pending", "resolved"} {
		if rec := q.request(q.h.PatchImportQueueItem, http.MethodPatch, other, `{"status":"`+status+`"}`); rec.Code != http.StatusNoContent {
			t.Errorf("other item, %s = %d %s", status, rec.Code, rec.Body)
		}
	}
	if rec := discard(other); rec.Code != http.StatusNoContent {
		t.Errorf("other item, discard once it is done = %d %s", rec.Code, rec.Body)
	}
}

// The user leaves the page while the photo waits for another import.
func TestAbortedUploadDoesNotStayInProgress(t *testing.T) {
	q := newPhotoQuestions(t)
	other, err := q.fixture.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(t.Context()) //nolint:errcheck
	if _, err := other.Exec(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "activity_photo_dedup:"+q.user); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	done := make(chan mediaUploadResult, 1)
	go func() {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/upload/media", nil)
		done <- q.h.processMediaImage(req, q.user, "synthetic.jpg", "image/jpeg", jpegPatternTestImage(t, 48, 48, 90))
	}()
	testdb.WaitForResult(t, t.Context(), q.fixture, `SELECT EXISTS (SELECT FROM import_log WHERE user_id = $1 AND file_hash IS NOT NULL)`, q.user)
	cancel()
	if result := <-done; result.Status != "error" {
		t.Errorf("upload = %+v, want an error", result)
	}
	if got := q.text(`SELECT status FROM import_log WHERE user_id = $1`, q.user); got != "error" {
		t.Errorf("import log = %s, want error", got)
	}
}
