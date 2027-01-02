package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func (q *photoTest) deliver(photo []byte, uploaded bool) (*OrphanResult, error) {
	q.Helper()
	tracker := q.svc.DB.NewImportTracker(q.ctx, q.user, "synthetic", "synthetic.jpg", nil, nil, model.ImportTypePhoto)
	return q.svc.ProcessOrphanPhotoWithOptions(q.ctx, q.user, photo, PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg"},
		PhotoProcessOptions{Uploaded: uploaded, EnforceActivityPhotoLimit: uploaded, Tracker: tracker})
}

func (q *photoTest) want(photo []byte, uploaded bool, status string) *OrphanResult {
	q.Helper()
	result, err := q.deliver(photo, uploaded)
	if err != nil || result.Status != status {
		q.Fatalf("photo, uploaded %t = %+v, %v, want %s", uploaded, result, err, status)
	}
	return result
}

// twin adds another question about the photo, as earlier versions did, with an
// entry in the import log that waits for it.
func (q *photoTest) twin(photo []byte) string {
	q.Helper()
	sum := readPhotoFile(photo, PhotoMetadata{ContentType: "image/jpeg"}).hash
	rec, err := q.svc.ShadowFS.Put(q.ctx, shadowfs.FileEntry{
		UserID: q.user, FileType: "media", ContentType: "image/jpeg", FileName: "synthetic.jpg", SizeBytes: int64(len(photo)), FileHash: sum,
	}, bytes.NewReader(photo))
	if err != nil {
		q.Fatal(err)
	}
	id, err := q.svc.DB.CreateImportQueueItem(q.ctx, database.ImportQueueItem{
		UserID: q.user, QueueType: "image_ambiguous", OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg", FileSizeBytes: new(int64(len(photo))),
		Metadata: map[string]any{"file_store_id": rec.ID},
	})
	if err != nil {
		q.Fatal(err)
	}
	q.svc.DB.NewImportTracker(q.ctx, q.user, "synthetic", "synthetic.jpg", nil, nil, model.ImportTypePhoto).Queued(q.ctx, id)
	return id
}

func (q *photoTest) discard(id string) {
	q.Helper()
	if err := q.tryDiscard(id); err != nil {
		q.Error(err)
	}
}

// discardUnlessClosed is for a discard that can come too late.
func (q *photoTest) discardUnlessClosed(id string) error {
	if err := q.tryDiscard(id); !errors.Is(err, database.ErrPhotoImportQueueNotPending) {
		return err
	}
	return nil
}

func (q *photoTest) tryDiscard(id string) error {
	q.Helper()
	files, err := q.svc.DB.DeleteImportQueueItem(q.ctx, id, q.user)
	if err != nil {
		return err
	}
	for _, file := range files {
		if err := q.svc.ShadowFS.Delete(q.ctx, q.user, file); err != nil {
			return err
		}
	}
	return nil
}

const (
	questionFileSQL  = `SELECT metadata->>'file_store_id' FROM import_queue WHERE id = $1`
	questionTypeSQL  = `SELECT queue_type || ' ' || COALESCE(metadata->>'candidate_ids', '-') FROM import_queue WHERE id = $1`
	photoActivitySQL = `SELECT activity_id FROM activity_photos WHERE user_id = $1`
)

func TestDiscardedPhotoIsOnlyAskedAboutAfterAnUpload(t *testing.T) {
	for _, uploaded := range []bool{false, true} {
		for _, first := range []bool{false, true} {
			t.Run(fmt.Sprintf("uploaded %t, then %t", first, uploaded), func(t *testing.T) {
				q := newPhotoTest(t, 0)
				photo := q.photo(60)
				q.discard(q.want(photo, first, "queued").QueueEntryID)
				q.check("discarded", 0, 0, 0, 1, 0)
				if uploaded {
					q.want(photo, true, "queued")
					q.check("uploaded", 1, 1, 0, 1, 1)
				} else {
					q.want(photo, false, "duplicate")
					q.check("imported", 0, 0, 0, 1, 0)
				}
				activity := q.activity(0)
				if result := q.want(photo, uploaded, "matched"); result.ActivityID != activity {
					t.Errorf("photo on %s, want %s", result.ActivityID, activity)
				}
				q.check("activity imported", 0, 0, 1, 0, 1)
			})
		}
	}
}

func TestPhotoQuestionType(t *testing.T) {
	// Large enough for a thumbnail.
	dated := (&photoTest{T: t}).photo(900)
	undated := encodeJPEGImage(t, photoPatternImage(900, 900), 90)
	for _, uploaded := range []bool{false, true} {
		q := newPhotoTest(t, 0)
		q.activity(100 * time.Hour)
		for want, photo := range map[string][]byte{"image_no_exif": undated, "image_no_match": dated} {
			result := q.want(photo, uploaded, "queued")
			if got := q.text(questionTypeSQL, result.QueueEntryID); got != want+" -" || result.QueueType != want {
				t.Errorf("uploaded %t: %s, answer %s, want %s", uploaded, got, result.QueueType, want)
			}
			if thumb := q.text(`SELECT COALESCE(metadata->>'file_store_id_thumb', '') FROM import_queue WHERE id = $1`, result.QueueEntryID); thumb == "" {
				t.Errorf("uploaded %t: no thumbnail", uploaded)
			}
		}
	}

	q := newPhotoTest(t, 0)
	id := q.want(dated, true, "queued").QueueEntryID
	early, late := q.activity(0), q.activity(10*time.Minute)
	if again := q.want(dated, true, "queued"); again.QueueEntryID != id {
		t.Errorf("question %s, want %s", again.QueueEntryID, id)
	}
	if got, want := q.text(questionTypeSQL, id), fmt.Sprintf(`image_ambiguous ["%s", "%s"]`, late, early); got != want {
		t.Errorf("question = %s, want %s", got, want)
	}
}

func TestSimilarPhotoKeepsItsQuestion(t *testing.T) {
	q := newPhotoTest(t, 0)
	setPhotoPhashThreshold(t, q.fixture, q.user, 64)
	small := q.photo(300)
	id := q.want(small, true, "queued").QueueEntryID
	twin := q.twin(small)
	activity := q.activity(0)
	if result, err := q.attach(q.photo(600), activity); err != nil || result.Status != "created" {
		t.Fatalf("larger photo = %+v, %v", result, err)
	}
	q.check("larger photo", 2, 2, 1, 0, 3)

	// The page of an activity has no suggestions, a search has.
	if result, err := q.attach(small, activity); err != nil || result.Status != "duplicate_phash" {
		t.Fatalf("upload to the activity = %+v, %v", result, err)
	}
	q.check("uploaded to the activity", 1, 2, 1, 0, 2)
	if got := q.text(questionTypeSQL, id); got != "image_no_match -" {
		t.Errorf("question = %s, want it unchanged", got)
	}
	for _, uploaded := range []bool{true, false} {
		q.want(small, uploaded, "duplicate")
		q.check("delivered again", 1, 2, 1, 0, 2)
		if got, want := q.text(questionTypeSQL, id), `image_ambiguous ["`+activity+`"]`; got != want {
			t.Errorf("question = %s, want %s", got, want)
		}
	}
	if got := q.text(`SELECT status || ' ' || (metadata->>'auto_closed') FROM import_queue WHERE id = $1`, twin); got != "resolved true" {
		t.Errorf("surplus question = %s", got)
	}

	if result, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, id, activity); err != nil || result.Status != "duplicate_phash" {
		t.Fatalf("answer = %+v, %v", result, err)
	}
	q.check("answered", 0, 0, 1, 1, 1)
}

// Skadia keeps the photo it has. The answer holds for the same file in other
// questions too, unless the user discards the photo before the answer is final.
func TestAnswerAboutASimilarPhotoClosesTheOtherQuestions(t *testing.T) {
	for _, discarded := range []bool{false, true} {
		t.Run(fmt.Sprintf("discarded %t", discarded), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			setPhotoPhashThreshold(t, q.fixture, q.user, 64)
			activity, small := q.activity(0), q.photo(300)
			if _, err := q.attach(q.photo(600), activity); err != nil {
				t.Fatal(err)
			}
			answered := q.twin(small)
			q.twin(small)
			q.twin(small)
			if discarded {
				q.svc.ShadowFS = &discardDuringCheck{ShadowFS: q.svc.ShadowFS, run: func() { q.discard(answered) }}
			}
			result, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, answered, activity)
			if discarded {
				if !errors.Is(err, database.ErrPhotoImportQueueNotPending) {
					t.Fatalf("answer = %+v, %v, want it to lose against the discard", result, err)
				}
				q.check("discarded", 2, 2, 1, 1, 3)
				return
			}
			if err != nil || result.Status != "duplicate_phash" {
				t.Fatalf("answer = %+v, %v", result, err)
			}
			q.check("answered", 0, 0, 1, 1, 1)
			if got := q.text(`SELECT string_agg(DISTINCT status || ' ' || activity_id, ', ') FROM import_log WHERE user_id = $1 AND metadata ? 'queue_id'`, q.user); got != "completed "+activity {
				t.Errorf("import log = %s", got)
			}
			q.want(small, false, "duplicate")
		})
	}
}

// discardDuringCheck runs once, when the importer looks for a stored file.
type discardDuringCheck struct {
	shadowfs.ShadowFS
	run func()
}

func (d *discardDuringCheck) CheckFile(ctx context.Context, userID, fileID string, size int64) (shadowfs.FileState, error) {
	if run := d.run; run != nil {
		d.run = nil
		run()
	}
	return d.ShadowFS.CheckFile(ctx, userID, fileID, size)
}

func TestSurplusQuestionsAreClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		deliver func(q *photoTest, photo []byte)
		check   func(q *photoTest, first string)
	}{
		"uploaded again": {
			func(q *photoTest, photo []byte) { q.want(photo, true, "queued") },
			func(q *photoTest, first string) {
				q.check("uploaded again", 1, 3, 0, 0, 1)
				if got := q.text(`SELECT string_agg(DISTINCT metadata->>'queue_id', ' ') FROM import_log WHERE user_id = $1`, q.user); got != first {
					q.Errorf("the import log waits for %s, want %s", got, first)
				}
			},
		},
		"imported again": {
			func(q *photoTest, photo []byte) { q.want(photo, false, "duplicate") },
			func(q *photoTest, _ string) { q.check("imported again", 1, 2, 0, 0, 1) },
		},
		"attached": {
			func(q *photoTest, photo []byte) {
				if _, err := q.attach(photo, q.activity(0)); err != nil {
					q.Fatal(err)
				}
			},
			func(q *photoTest, _ string) { q.check("attached", 0, 0, 1, 0, 1) },
		},
		"answered": {
			func(q *photoTest, photo []byte) {
				id := q.text(`SELECT id FROM import_queue WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, q.user)
				if _, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, id, q.activity(0)); err != nil {
					q.Fatal(err)
				}
			},
			func(q *photoTest, first string) {
				q.check("answered", 0, 0, 1, 0, 1)
				if got := q.text(`SELECT string_agg(COALESCE(metadata->>'auto_closed', 'answered'), ' ' ORDER BY created_at) FROM import_queue WHERE user_id = $1`, q.user); got != "true answered" {
					q.Errorf("questions closed: %s", got)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo := q.photo(60)
			first := q.twin(photo)
			q.twin(photo)
			tc.deliver(q, photo)
			tc.check(q, first)
		})
	}
}

// An answer that loses against a discard changes nothing else.
func TestDiscardWinsAgainstTheAnswerOnly(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo := q.photo(60)
	activity := q.activity(0)
	answered, other := q.twin(photo), q.twin(photo)
	q.afterPut("media", func() { q.discard(answered) })
	if _, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, answered, activity); !errors.Is(err, database.ErrPhotoImportQueueNotPending) {
		t.Fatalf("answer = %v, want it to lose against the discard", err)
	}
	q.check("discarded", 1, 1, 0, 1, 1)
	if got := q.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending'`, q.user); got != other {
		t.Errorf("open question %s, want %s", got, other)
	}
}

func TestDiscardDuringAnImportToTheActivity(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo := q.photo(60)
	id := q.want(photo, true, "queued").QueueEntryID
	q.afterPut("media", func() { q.discard(id) })
	if _, err := q.attach(photo, q.activity(0)); err != nil {
		t.Fatal(err)
	}
	q.check("photo stays", 0, 0, 1, 0, 1)
}

// The question disappears between the look at it and its update.
func TestDiscardDuringARefresh(t *testing.T) {
	for _, uploaded := range []bool{true, false} {
		t.Run(fmt.Sprintf("uploaded %t", uploaded), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo := q.photo(60)
			id := q.twin(photo)
			q.lose(q.text(questionFileSQL, id))
			q.afterPut("media", func() { q.discard(id) })
			if !uploaded {
				q.want(photo, false, "duplicate")
				q.check("import", 0, 0, 0, 1, 0)
				return
			}
			if got := q.want(photo, true, "queued").QueueEntryID; got == id {
				t.Error("the discarded question came back")
			}
			q.check("upload", 1, 1, 0, 1, 1)
		})
	}
}

// Real races: whatever comes first, nothing is left half done.
func TestPhotoQuestionRaces(t *testing.T) {
	const rounds = 6
	race := func(t *testing.T, runs ...func() error) {
		t.Helper()
		start, done := make(chan struct{}), make(chan error, len(runs))
		for _, run := range runs {
			go func() {
				<-start
				done <- run()
			}()
		}
		close(start)
		for range runs {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	for round := range rounds {
		t.Run(fmt.Sprintf("discard and activity %d", round), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo, activity := q.photo(60), q.activity(0)
			ids := []string{q.twin(photo), q.twin(photo)}
			race(t,
				func() error { _, err := q.attach(photo, activity); return err },
				func() error { return q.discardUnlessClosed(ids[round%2]) },
				func() error { return q.discardUnlessClosed(ids[1-round%2]) },
			)
			q.check("photo stays", 0, 0, 1, 0, 1)
		})
		t.Run(fmt.Sprintf("discard and upload %d", round), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo := q.photo(60)
			id := q.twin(photo)
			race(t,
				func() error { _, err := q.deliver(photo, true); return err },
				func() error { q.discard(id); return nil },
			)
			open := q.text(`SELECT count(*)::text FROM import_queue WHERE user_id = $1 AND status = 'pending'`, q.user)
			if open == "1" { // The upload came last.
				q.check("new question", 1, 1, 0, 1, 1)
			} else {
				q.check("discarded", 0, 0, 0, 1, 0)
			}
		})
		t.Run(fmt.Sprintf("answer and discard %d", round), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo, activity := q.photo(60), q.activity(0)
			answered := q.twin(photo)
			q.twin(photo)
			won := false
			race(t,
				func() error {
					_, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, answered, activity)
					if won = err == nil; errors.Is(err, database.ErrPhotoImportQueueNotPending) {
						return nil
					}
					return err
				},
				func() error { return q.discardUnlessClosed(answered) },
			)
			if won {
				q.check("answered", 0, 0, 1, 0, 1)
			} else {
				q.check("discarded", 1, 1, 0, 1, 1)
			}
		})
		t.Run(fmt.Sprintf("upload and activity %d", round), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo, activity := q.photo(60), q.activity(100*time.Hour)
			race(t,
				func() error { _, err := q.deliver(photo, true); return err },
				func() error { _, err := q.attach(photo, activity); return err },
			)
			q.check("nothing waits", 0, 0, 1, 0, 1)
		})
		t.Run(fmt.Sprintf("two uploads %d", round), func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo := q.photo(60)
			upload := func() error { _, err := q.deliver(photo, true); return err }
			race(t, upload, upload)
			q.check("one question", 1, 2, 0, 0, 1)
		})
	}
}

// unreachableStorage reads and writes files but cannot say what it has.
type unreachableStorage struct{ shadowfs.ShadowFS }

var errUnreachable = errors.New("storage unreachable")

func (unreachableStorage) CheckFile(context.Context, string, string, int64) (shadowfs.FileState, error) {
	return shadowfs.FileMissing, errUnreachable
}

func TestUnreachableStorageLosesNothing(t *testing.T) {
	q := newPhotoTest(t, 0)
	setPhotoPhashThreshold(t, q.fixture, q.user, 64)
	activity := q.activity(0)
	known, similar := q.photo(300), q.photo(200)
	waiting := encodeJPEGImage(t, photoPatternImage(90, 30), 90)
	if _, err := q.attach(known, activity); err != nil {
		t.Fatal(err)
	}
	question := q.twin(known)
	q.want(waiting, true, "queued")
	const snapshotSQL = `SELECT concat_ws('|',
		(SELECT string_agg(concat_ws(' ', id, status, queue_type, metadata), ',' ORDER BY id) FROM import_queue WHERE user_id = $1),
		(SELECT string_agg(concat_ws(' ', id, file_id, activity_id), ',' ORDER BY id) FROM activity_photos WHERE user_id = $1),
		(SELECT string_agg(concat_ws(' ', id, status), ',' ORDER BY id) FROM user_files WHERE user_id = $1))`
	before := q.text(snapshotSQL, q.user)

	attempts := map[string]func() error{
		"answer":         func() error { _, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, question, activity); return err },
		"known photo":    func() error { _, err := q.deliver(known, true); return err },
		"similar photo":  func() error { _, err := q.attach(similar, activity); return err },
		"waiting photo":  func() error { _, err := q.deliver(waiting, true); return err },
		"waiting import": func() error { _, err := q.deliver(waiting, false); return err },
	}
	reachable := q.svc.ShadowFS
	q.svc.ShadowFS = unreachableStorage{reachable}
	for name, attempt := range attempts {
		if err := attempt(); !errors.Is(err, errUnreachable) {
			t.Errorf("%s: %v, want an error", name, err)
		}
	}
	q.svc.ShadowFS = reachable

	moved := q.dir + "-moved"
	if err := os.Rename(q.dir, moved); err != nil {
		t.Fatal(err)
	}
	for name, attempt := range attempts {
		if err := attempt(); err == nil {
			t.Errorf("%s: no error without the library", name)
		}
	}
	if err := os.RemoveAll(q.dir); err != nil { // Only what the attempts may have created.
		t.Fatal(err)
	}
	if err := os.Rename(moved, q.dir); err != nil {
		t.Fatal(err)
	}
	if after := q.text(snapshotSQL, q.user); after != before {
		t.Errorf("state changed\nfrom %s\nto   %s", before, after)
	}
	q.checkFiles("reachable again")
	if err := attempts["answer"](); err != nil {
		t.Errorf("answer once the storage is back: %v", err)
	}
}

func TestPhotoQuestionsOfTwoAccounts(t *testing.T) {
	q := newPhotoTest(t, 0)
	other := q.as(insertImporterPhotoTestUser(t, q.fixture))
	photo := q.photo(60)
	mine, theirs := q.want(photo, true, "queued").QueueEntryID, other.want(photo, true, "queued").QueueEntryID
	if mine == theirs {
		t.Fatal("both accounts have the same question")
	}
	myActivity, theirActivity := q.activity(100*time.Hour), other.activity(100*time.Hour)
	if _, err := other.svc.ResolveQueuedPhoto(other.ctx, other.user, mine, theirActivity); !errors.Is(err, database.ErrPhotoImportQueueNotPending) {
		t.Errorf("answer to the question of another account = %v", err)
	}
	if _, err := other.svc.ResolveQueuedPhoto(other.ctx, other.user, theirs, myActivity); !errors.Is(err, database.ErrActivityNotFound) {
		t.Errorf("answer with the activity of another account = %v", err)
	}
	other.discard(mine)
	q.check("mine", 1, 1, 0, 0, 1)
	if _, err := other.attach(photo, theirActivity); err != nil {
		t.Fatal(err)
	}
	other.check("theirs", 0, 0, 1, 0, 1)
	q.check("mine", 1, 1, 0, 0, 1)
	q.discard(mine)
	other.want(photo, false, "duplicate")
	other.check("theirs", 0, 0, 1, 0, 1)
}

func TestAnswerNamesTheActivityThatHasThePhoto(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo := q.photo(60)
	holder, answer := q.activity(0), q.activity(100*time.Hour)
	if _, err := q.attach(photo, holder); err != nil {
		t.Fatal(err)
	}
	id := q.twin(photo)
	if _, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, id, answer); err != nil {
		t.Fatal(err)
	}
	q.check("answered", 0, 0, 1, 0, 1)
	if got := q.text(photoActivitySQL, q.user); got != holder {
		t.Errorf("photo on %s, want it to stay on %s", got, holder)
	}
	if got := q.text(`SELECT activity_id FROM import_log WHERE user_id = $1 AND metadata->>'queue_id' = $2`, q.user, id); got != holder {
		t.Errorf("import log names %s, want %s", got, holder)
	}
}

func TestPhotoLimitKeepsTheQuestion(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo := q.photo(60)
	id := q.want(photo, true, "queued").QueueEntryID
	activity := q.activity(0)
	q.svc.ActivityPhotoCreateGuard = func(_ context.Context, _, activityID string) (func(), error) {
		return nil, &ActivityPhotoLimitError{ActivityID: activityID, Limit: 1, Current: 1}
	}
	if _, err := q.deliver(photo, true); !errors.Is(err, ErrActivityPhotoLimitExceeded) {
		t.Errorf("upload = %v, want the limit", err)
	}
	if _, err := q.svc.ResolveQueuedPhotoWithOptions(q.ctx, q.user, id, activity, PhotoProcessOptions{EnforceActivityPhotoLimit: true}); !errors.Is(err, ErrActivityPhotoLimitExceeded) {
		t.Errorf("answer = %v, want the limit", err)
	}
	q.check("limit reached", 1, 1, 0, 0, 1)
}

// The waiting file makes room for the photo, and a lost file for its
// replacement.
func TestWaitingPhotoCountsOnceTowardsTheQuota(t *testing.T) {
	photo := (&photoTest{T: t}).photo(60)
	q := newPhotoTest(t, int64(len(photo))*3/2)
	id := q.want(photo, true, "queued").QueueEntryID
	q.lose(q.text(questionFileSQL, id))
	q.want(photo, true, "queued")
	q.check("question restored", 1, 2, 0, 0, 1)
	activity := q.activity(0)
	result, err := q.attach(photo, activity)
	if err != nil {
		t.Fatal(err)
	}
	q.check("attached", 0, 0, 1, 0, 1)
	q.lose(q.text(`SELECT file_id FROM activity_photos WHERE id = $1`, result.PhotoID))
	q.want(photo, false, "duplicate")
	q.check("photo restored", 0, 0, 1, 0, 1)
}

func TestPhotoOfAVanishedActivityLeavesNothing(t *testing.T) {
	// The database refuses the photo of an activity that is gone.
	pool, accounts := strict.OpenProbe(t, dbaccount.Strict, map[string]uint64{"permission denied": 1})
	q := newPhotoTestOn(t, 0, pool, accounts)
	photo, activity := q.photo(60), q.activity(0)
	q.afterPut("media", func() {
		if _, err := q.fixture.Exec(q.Context(), `DELETE FROM activities WHERE id = $1`, activity); err != nil {
			t.Error(err)
		}
	})
	if _, err := q.deliver(photo, false); err == nil {
		t.Error("photo of a deleted activity imported")
	}
	q.check("activity gone", 0, 0, 0, 0, 0)
	q.want(photo, false, "queued")
}

func TestPhotoSearchErrorIsNoQuestion(t *testing.T) {
	q := newPhotoTest(t, 0)
	for _, uploaded := range []bool{true, false} {
		ctx, cancel := context.WithCancel(q.ctx)
		cancel()
		if search, err := q.svc.searchPhotoActivity(ctx, q.user, readPhotoFile(q.photo(60), PhotoMetadata{ContentType: "image/jpeg"}), uploaded); err == nil {
			t.Errorf("uploaded %t: %+v, want an error", uploaded, search)
		}
	}
}

// A file whose question cannot be stored does not stay behind.
func TestFailedQuestionLeavesNoFile(t *testing.T) {
	q := newPhotoTest(t, 0)
	ctx, cancel := context.WithCancel(q.ctx)
	defer cancel()
	q.afterPut("media", cancel)
	_, err := q.svc.ProcessOrphanPhotoWithOptions(ctx, q.user, q.photo(900), PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg"}, PhotoProcessOptions{Uploaded: true})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want the cancellation", err)
	}
	q.check("canceled", 0, 0, 0, 0, 0)
}

// A question and the entry of the import log that waits for it exist together
// or not at all.
func TestQuestionNeedsItsImportLogEntry(t *testing.T) {
	q := newPhotoTest(t, 0)
	name := "fail_waiting_entry_" + strings.ReplaceAll(q.user, "-", "_")
	if _, err := q.fixture.Exec(t.Context(), `
		CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.user_id = '`+q.user+`'::uuid AND NEW.status = 'queued' THEN
				RAISE EXCEPTION 'synthetic failure';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER `+name+` BEFORE UPDATE ON import_log FOR EACH ROW EXECUTE FUNCTION `+name+`()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := q.fixture.Exec(context.Background(), `DROP TRIGGER `+name+` ON import_log; DROP FUNCTION `+name+`()`); err != nil {
			t.Error(err)
		}
	})
	stored := 0
	q.svc.ShadowFS = &photoReplacementStorageObserver{ShadowFS: q.svc.ShadowFS, afterPut: func(shadowfs.FileEntry, shadowfs.FileRecord) { stored++ }}
	if result, err := q.deliver(q.photo(900), true); err == nil || !strings.Contains(err.Error(), "synthetic failure") {
		t.Fatalf("upload = %+v, %v, want the failure", result, err)
	}
	if stored != 2 {
		t.Errorf("%d files were stored before, want the photo and its thumbnail", stored)
	}
	q.check("entry refused", 0, 0, 0, 0, 0)
	if got := q.text(`SELECT (SELECT count(*) FROM import_queue WHERE user_id = $1) || ' questions, ' || (SELECT count(*) FROM user_files WHERE user_id = $1) || ' files'`, q.user); got != "0 questions, 0 files" {
		t.Errorf("left behind: %s", got)
	}
}

// failingDelete keeps every file.
type failingDelete struct {
	shadowfs.ShadowFS
	deleted *[]string
}

func (f failingDelete) Delete(_ context.Context, _, id string) error {
	*f.deleted = append(*f.deleted, id)
	return errors.New("synthetic failure")
}

func TestQuestionClosesWhenItsFileCannotBeDeleted(t *testing.T) {
	q := newPhotoTest(t, 0)
	photo := q.photo(60)
	id := q.want(photo, true, "queued").QueueEntryID
	fileID := q.text(questionFileSQL, id)
	var deleted []string
	q.svc.ShadowFS = failingDelete{q.svc.ShadowFS, &deleted}
	if _, err := q.attach(photo, q.activity(0)); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(deleted, fileID) {
		t.Errorf("deleted %v, want also %s", deleted, fileID)
	}
	q.check("file stays", 0, 0, 1, 0, 2)
}

func TestReplacedPhotoClosesItsQuestion(t *testing.T) {
	q := newPhotoTest(t, 0)
	setPhotoPhashThreshold(t, q.fixture, q.user, 64)
	large := q.photo(600)
	q.want(large, true, "queued")
	if _, err := q.attach(q.photo(300), q.activity(0)); err != nil {
		t.Fatal(err)
	}
	if result := q.want(large, true, "matched"); !result.Replaced {
		t.Errorf("result = %+v, want the smaller photo replaced", result)
	}
	q.check("replaced", 0, 0, 1, 1, 1)
	rc, err := q.svc.ShadowFS.Get(q.ctx, q.user, q.text(`SELECT file_id FROM activity_photos WHERE user_id = $1`, q.user))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, err := io.ReadAll(rc); err != nil || !bytes.Equal(got, large) {
		t.Errorf("original of %d bytes, %v, want the larger photo", len(got), err)
	}
}

// Questions of earlier versions name their photo in different places.
func TestQuestionsOfEarlierVersionsAreRecognised(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"record of the file", ``},
		{"import log", `WITH gone AS (DELETE FROM user_files WHERE user_id = $1)
			UPDATE import_log SET file_hash = $2 WHERE user_id = $1`},
		{"thumbnail", `WITH thumb AS (
				INSERT INTO user_files (user_id, file_type, content_type, file_name, storage_backend, storage_path, size_bytes)
				VALUES ($1::uuid, 'thumb', 'image/jpeg', $2 || '_thumb.jpg', 'local', $1::uuid || '/synthetic-thumb.jpg', 1) RETURNING id)
			UPDATE import_queue SET metadata = jsonb_build_object('file_store_id_thumb', (SELECT id FROM thumb)) WHERE user_id = $1::uuid`},
		{"no size", `UPDATE import_queue SET file_size_bytes = NULL WHERE user_id = $1 AND $2 <> ''`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newPhotoTest(t, 0)
			photo := q.photo(60)
			id := q.twin(photo)
			if tc.change != "" {
				if _, err := q.fixture.Exec(t.Context(), tc.change, q.user, readPhotoFile(photo, PhotoMetadata{}).hash); err != nil {
					t.Fatal(err)
				}
			}
			if got := q.want(photo, true, "queued").QueueEntryID; got != id {
				t.Errorf("question %s, want %s", got, id)
			}
			q.checkFiles(tc.name)
			if got := q.text(`SELECT metadata->>'file_hash' FROM import_queue WHERE id = $1`, id); len(got) != 64 || strings.Trim(got, "0123456789abcdef") != "" {
				t.Errorf("fingerprint of the question = %q", got)
			}
		})
	}
}
