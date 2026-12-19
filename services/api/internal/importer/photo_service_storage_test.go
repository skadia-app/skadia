package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type photoStorageStub struct {
	shadowfs.ShadowFS
	entries                  []shadowfs.FileEntry
	data                     [][]byte
	putErr                   error
	deleteCtx                context.Context
	deleteErrAtCall          error
	delete                   func(context.Context) error
	deletedUser, deletedFile string
}

func (s *photoStorageStub) Put(_ context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	s.entries = append(s.entries, entry)
	b, err := io.ReadAll(data)
	if err != nil {
		return shadowfs.FileRecord{}, err
	}
	s.data = append(s.data, b)
	return shadowfs.FileRecord{ID: fmt.Sprintf("stored-%d", len(s.entries))}, s.putErr
}

func (s *photoStorageStub) Delete(ctx context.Context, userID, fileID string) error {
	s.deleteCtx, s.deletedUser, s.deletedFile = ctx, userID, fileID
	s.deleteErrAtCall = ctx.Err()
	if s.delete != nil {
		return s.delete(ctx)
	}
	return nil
}

func TestPhotoOriginalStorageMetadata(t *testing.T) {
	fs := &photoStorageStub{}
	s := &Service{ShadowFS: fs}
	id, err := s.storeActivityPhotoOriginal(context.Background(), "user-a", "activity-a", []byte("sample"), PhotoMetadata{OriginalFilename: "sample.jpg"}, "image/jpeg", "hash-a", "credit-a")
	if err != nil || id != "stored-1" {
		t.Fatalf("store = %q, %v", id, err)
	}
	parentType, parentID := "activity", "activity-a"
	want := shadowfs.FileEntry{
		UserID: "user-a", FileType: "media", ContentType: "image/jpeg", FileName: "sample.jpg",
		SizeBytes: 6, FileHash: "hash-a", ParentType: &parentType, ParentID: &parentID, QuotaCreditFileID: "credit-a",
	}
	if !reflect.DeepEqual(fs.entries, []shadowfs.FileEntry{want}) || string(fs.data[0]) != "sample" {
		t.Fatalf("stored entries = %#v, bytes = %q", fs.entries, fs.data)
	}
	fs.putErr = errors.New("storage unavailable")
	id, err = s.storeActivityPhotoOriginal(context.Background(), "user-a", "activity-a", nil, PhotoMetadata{}, "", "", "")
	if !errors.Is(err, fs.putErr) || id != "" {
		t.Fatalf("failed store = %q, %v", id, err)
	}
	if _, err := (&Service{}).storeActivityPhotoOriginal(context.Background(), "user-a", "activity-a", nil, PhotoMetadata{}, "", "", ""); err == nil {
		t.Fatal("missing storage accepted")
	}
}

func TestPhotoOriginalCleanupOutlivesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fs := &photoStorageStub{}
	s := &Service{ShadowFS: fs}
	s.deleteStoredPhotoOriginal(ctx, "user-a", "file-a", "test cleanup")
	if fs.deleteCtx == nil || fs.deleteErrAtCall != nil || fs.deletedUser != "user-a" || fs.deletedFile != "file-a" {
		t.Fatalf("cleanup = %#v", fs)
	}
	s.deleteStoredPhotoOriginal(ctx, "user-a", "", "test cleanup")
	(&Service{}).deleteStoredPhotoOriginal(ctx, "user-a", "file-a", "test cleanup")
}

func TestPhotoDerivativeStorage(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		thumb, preview         []byte
		fail                   bool
		wantThumb, wantPreview string
		puts                   int
	}{
		{"both", []byte("thumb"), []byte("preview"), false, "stored-1", "stored-2", 2},
		{"preview only", nil, []byte("preview"), false, "", "stored-1", 1},
		{"empty but non-nil", []byte{}, nil, false, "stored-1", "", 1},
		{"none", nil, nil, false, "", "", 0},
		{"best effort failures", []byte("thumb"), []byte("preview"), true, "", "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &photoStorageStub{}
			if tc.fail {
				fs.putErr = errors.New("storage unavailable")
			}
			s := &Service{ShadowFS: fs}
			thumb, preview := s.storeActivityPhotoDerivatives(context.Background(), "user-a", "photo-a", "hash-a", tc.thumb, tc.preview)
			if thumb != tc.wantThumb || preview != tc.wantPreview || len(fs.entries) != tc.puts {
				t.Fatalf("derivatives = %q, %q, %d writes", thumb, preview, len(fs.entries))
			}
			for i, entry := range fs.entries {
				if entry.UserID != "user-a" || entry.ParentType == nil || *entry.ParentType != "photo" || entry.ParentID == nil || *entry.ParentID != "photo-a" || entry.ContentType != "image/jpeg" || entry.SizeBytes != int64(len(fs.data[i])) || entry.FileHash != "hash-a_"+entry.FileType || entry.FileName != entry.FileHash+".jpg" {
					t.Fatalf("derivative entry = %#v", entry)
				}
			}
		})
	}
}

type photoEmbedStub struct{ events []event.PhotoEmbedEvent }

func (p *photoEmbedStub) PublishPhotoEmbed(ev event.PhotoEmbedEvent) error {
	p.events = append(p.events, ev)
	return errors.New("publisher unavailable")
}

func TestPhotoEmbedPublicationSettings(t *testing.T) {
	(&Service{}).publishPhotoEmbed("user-a", "photo-a", "file-a", "image/jpeg", nil)
	for _, tc := range []struct {
		settings *model.EnrichmentSettings
		frames   int
	}{
		{nil, 4}, {&model.EnrichmentSettings{}, 4}, {&model.EnrichmentSettings{VideoClipFrames: -1}, 4}, {&model.EnrichmentSettings{VideoClipFrames: 8}, 8},
	} {
		publisher := &photoEmbedStub{}
		(&Service{PhotoEmbedPublisher: publisher}).publishPhotoEmbed("user-a", "photo-a", "file-a", "image/jpeg", tc.settings)
		want := event.PhotoEmbedEvent{PhotoID: "photo-a", UserID: "user-a", FileID: "file-a", ContentType: "image/jpeg", VideoClipFrames: tc.frames}
		if !reflect.DeepEqual(publisher.events, []event.PhotoEmbedEvent{want}) {
			t.Fatalf("published = %#v", publisher.events)
		}
	}
}

func TestPhotoOriginalCleanupBoundsDetachedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)
		fs := &photoStorageStub{delete: func(cleanupCtx context.Context) error {
			deadline, ok := cleanupCtx.Deadline()
			if cleanupCtx.Err() != nil || !ok || time.Until(deadline) > time.Minute {
				t.Fatal("original cleanup must detach cancellation but retain a finite budget")
			}
			<-cleanupCtx.Done()
			return nil // Some storage paths commit before physical cleanup fails.
		}}
		(&Service{ShadowFS: fs}).deleteStoredPhotoOriginal(ctx, "user-a", "file-a", "rollback")
		if !strings.Contains(logs.String(), context.DeadlineExceeded.Error()) {
			t.Fatalf("expired original cleanup was not reported: %s", logs.String())
		}
	})
}

// Only the row stream is faked; the production archive loop owns its lifetime.
type photoDerivativeRows struct {
	pgx.Rows
	ids              []string
	next             int
	closed           bool
	scanErr, rowsErr error
}

func (r *photoDerivativeRows) Next() bool {
	if r.next == len(r.ids) {
		r.Close()
		return false
	}
	r.next++
	return true
}
func (r *photoDerivativeRows) Close()     { r.closed = true }
func (r *photoDerivativeRows) Err() error { return r.rowsErr }
func (r *photoDerivativeRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	*(dest[0].(*string)) = r.ids[r.next-1]
	return nil
}

type photoDerivativeArchiveStub struct {
	shadowfs.ShadowFS
	archive func(context.Context, string, string, string) error
}

func (s *photoDerivativeArchiveStub) Archive(ctx context.Context, userID, fileID, replacementID string) error {
	return s.archive(ctx, userID, fileID, replacementID)
}

func TestArchivePhotoDerivativeRowsReleasesQueryBeforeArchive(t *testing.T) {
	rows := &photoDerivativeRows{ids: []string{"old-a", "old-b"}}
	var archived []string
	svc := &Service{ShadowFS: &photoDerivativeArchiveStub{archive: func(ctx context.Context, userID, fileID, replacementID string) error {
		if !rows.closed {
			t.Fatal("archive needs its own pool connection while query rows are still open")
		}
		if userID != "user-a" || replacementID != "new-a" {
			t.Fatalf("archive target = %q, %q", userID, replacementID)
		}
		archived = append(archived, fileID)
		return nil
	}}}
	if err := svc.archivePhotoDerivativeRows(context.Background(), rows, "user-a", "new-a"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(archived, []string{"old-a", "old-b"}) {
		t.Fatalf("archives = %v", archived)
	}
}

func TestArchivePhotoDerivativeRowsReportsReadFailures(t *testing.T) {
	failure := errors.New("synthetic derivative query failure")
	for _, tc := range []struct {
		name             string
		scanErr, rowsErr error
	}{
		{"scan", failure, nil}, {"iteration", nil, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := &photoDerivativeRows{ids: []string{"old-a"}, scanErr: tc.scanErr, rowsErr: tc.rowsErr}
			svc := &Service{ShadowFS: &photoDerivativeArchiveStub{archive: func(context.Context, string, string, string) error {
				t.Fatal("incomplete derivative list must not be archived")
				return nil
			}}}
			err := svc.archivePhotoDerivativeRows(context.Background(), rows, "user-a", "new-a")
			if !errors.Is(err, failure) || !rows.closed {
				t.Fatalf("error = %v, closed = %v", err, rows.closed)
			}
		})
	}
}

func TestArchivePhotoDerivativeRowsRetainsFailuresAndTriesRemaining(t *testing.T) {
	failure := errors.New("synthetic archive failure")
	var attempts []string
	svc := &Service{ShadowFS: &photoDerivativeArchiveStub{archive: func(_ context.Context, _, id, _ string) error {
		attempts = append(attempts, id)
		if id == "old-a" {
			return failure
		}
		return nil
	}}}
	err := svc.archivePhotoDerivativeRows(context.Background(), &photoDerivativeRows{ids: []string{"old-a", "old-b"}}, "user-a", "new-a")
	if !errors.Is(err, failure) || !reflect.DeepEqual(attempts, []string{"old-a", "old-b"}) {
		t.Fatalf("error = %v, attempts = %v", err, attempts)
	}
}

func TestPhotoOriginalCleanupSharesExistingBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := runQueuedPhotoCleanup(context.Background(), func(outer context.Context) error {
			deadline, _ := outer.Deadline()
			time.Sleep(40 * time.Second)
			fs := &photoStorageStub{delete: func(ctx context.Context) error {
				if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
					t.Fatalf("original cleanup renewed deadline: got %v, want %v", got, deadline)
				}
				<-ctx.Done()
				return ctx.Err()
			}}
			(&Service{ShadowFS: fs}).deleteStoredPhotoOriginal(outer, "user-a", "file-a", "rollback")
			if fs.deletedFile != "file-a" {
				t.Fatal("original cleanup did not run")
			}
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cleanup error = %v", err)
		}
	})
}
