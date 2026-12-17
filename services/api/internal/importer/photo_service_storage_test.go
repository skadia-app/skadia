package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"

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
	if fs.deleteCtx == nil || fs.deleteCtx.Err() != nil || fs.deletedUser != "user-a" || fs.deletedFile != "file-a" {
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
