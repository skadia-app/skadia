package importer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func TestRefreshPhotoRenditionFollowsSetting(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			ctx, svc, pool, userID, activityID := newStrictPhotoService(t, target)
			created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(2600, 1300), 90),
				PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
			if err != nil {
				t.Fatal(err)
			}
			photo := created.PhotoID
			width := func() int {
				t.Helper()
				data, err := svc.readStoredPhoto(ctx, userID, activePhotoDerivedFileID(t, pool, userID, photo, "preview"))
				if err != nil {
					t.Fatal(err)
				}
				w, _ := decodePhotoDimensions(ctx, data, ".jpg")
				return w
			}
			refresh := func(kind PhotoRendition) {
				t.Helper()
				if err := svc.RefreshPhotoRendition(ctx, userID, photo, kind); err != nil {
					t.Fatal(err)
				}
			}
			if got := width(); got != 2560 {
				t.Fatalf("imported preview = %d wide, want 2560", got)
			}
			// A second active copy, as older versions could leave behind.
			stale := []byte("stale")
			if _, err := svc.ShadowFS.Put(ctx, shadowfs.PhotoDerivative(userID, photo, "stale", "preview", stale), bytes.NewReader(stale)); err != nil {
				t.Fatal(err)
			}
			before := activePhotoCopies(t, pool, photo, PhotoPreview)
			thumbs := activePhotoCopies(t, pool, photo, PhotoThumb)

			setPhotoPreviewSize(t, pool, userID, "1080p")
			refresh(PhotoPreview)
			after := activePhotoCopies(t, pool, photo, PhotoPreview)
			if len(before) != 2 || len(after) != 1 || slices.Contains(before, after[0]) {
				t.Fatalf("previews %v became %v, want one new", before, after)
			}
			if got := width(); got != 1920 {
				t.Fatalf("renewed preview = %d wide, want 1920", got)
			}
			// Again with the same content.
			refresh(PhotoPreview)
			if got := width(); got != 1920 {
				t.Fatalf("preview renewed twice = %d wide, want 1920", got)
			}

			setPhotoPreviewSize(t, pool, userID, "original")
			refresh(PhotoPreview)
			if left := activePhotoCopies(t, pool, photo, PhotoPreview); len(left) != 0 {
				t.Fatalf("previews %v hide the original", left)
			}
			if now := activePhotoCopies(t, pool, photo, PhotoThumb); !slices.Equal(now, thumbs) {
				t.Fatalf("thumbnails %v became %v", thumbs, now)
			}
		})
	}
}

// duringRefresh runs a step while a renewal reads the original or right after
// it stored the new copy.
type duringRefresh struct {
	shadowfs.ShadowFS
	onGet, afterPut func()
}

func (s *duringRefresh) Get(ctx context.Context, userID, fileID string) (io.ReadCloser, error) {
	file, err := s.ShadowFS.Get(ctx, userID, fileID)
	if s.onGet != nil {
		s.onGet()
	}
	return file, err
}

func (s *duringRefresh) Put(ctx context.Context, entry shadowfs.FileEntry, data io.Reader) (shadowfs.FileRecord, error) {
	rec, err := s.ShadowFS.Put(ctx, entry, data)
	if s.afterPut != nil {
		s.afterPut()
	}
	return rec, err
}

func TestRefreshPhotoRenditionLeavesChangedPhotosAlone(t *testing.T) {
	for name, change := range map[string]string{
		"replaced": `UPDATE activity_photos SET file_id = NULL WHERE id = $1`,
		"deleted":  `DELETE FROM activity_photos WHERE id = $1`,
	} {
		for _, late := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				ctx, svc, pool, userID, activityID := newStrictPhotoService(t, "local")
				created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(400, 200), 90),
					PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
				if err != nil {
					t.Fatal(err)
				}
				before := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb)
				step := func() {
					if _, err := pool.Exec(t.Context(), change, created.PhotoID); err != nil {
						t.Error(err)
					}
				}
				store := &duringRefresh{ShadowFS: svc.ShadowFS}
				if late {
					store.afterPut = step
				} else {
					store.onGet = step
				}
				svc.ShadowFS = store
				if err := svc.RefreshPhotoRendition(ctx, userID, created.PhotoID, PhotoThumb); err != nil {
					t.Fatal(err)
				}
				if after := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb); len(before) != 1 || !slices.Equal(before, after) {
					t.Fatalf("late=%t: thumbnails %v became %v", late, before, after)
				}
			})
		}
	}
}

func TestRefreshPhotoRenditionKeepsOldCopyOnFailure(t *testing.T) {
	ctx, svc, pool, userID, activityID := newStrictPhotoService(t, "local")
	created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(400, 200), 90),
		PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	before := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb)
	svc.ShadowFS = &replacementCleanupStorage{ShadowFS: svc.ShadowFS, put: func(context.Context, shadowfs.FileEntry) (shadowfs.FileRecord, error) {
		return shadowfs.FileRecord{}, errors.New("storage unavailable")
	}}
	if err := svc.RefreshPhotoRendition(ctx, userID, created.PhotoID, PhotoThumb); err == nil {
		t.Fatal("failure not reported")
	}
	if after := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb); !slices.Equal(before, after) {
		t.Fatalf("thumbnails %v became %v", before, after)
	}
}

func TestRefreshPhotoRenditionWaitsForImports(t *testing.T) {
	ctx, svc, pool, userID, activityID := newStrictPhotoService(t, "local")
	created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(400, 200), 90),
		PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	before := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb)
	unlock, err := svc.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	waiting, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	err = svc.RefreshPhotoRendition(waiting, userID, created.PhotoID, PhotoThumb)
	unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want to wait for the lock until the deadline", err)
	}
	if after := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb); !slices.Equal(before, after) {
		t.Fatalf("thumbnails %v became %v during an import", before, after)
	}
}

// Object storage names a copy by its content. An archived copy with the same
// content must not take the place of the new one.
func TestRefreshPhotoRenditionIgnoresArchivedCopies(t *testing.T) {
	ctx, svc, pool, userID, activityID := newStrictPhotoService(t, "s3")
	created, err := svc.ProcessPhoto(ctx, userID, activityID, encodeJPEGImage(t, photoPatternImage(400, 200), 90),
		PhotoMetadata{OriginalFilename: "photo.jpg", ContentType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `UPDATE user_files SET status = 'archived' WHERE parent_type = 'photo' AND parent_id = $1`, created.PhotoID); err != nil {
		t.Fatal(err)
	}
	if err := svc.RefreshPhotoRendition(ctx, userID, created.PhotoID, PhotoThumb); err != nil {
		t.Fatal(err)
	}
	if got := activePhotoCopies(t, pool, created.PhotoID, PhotoThumb); len(got) != 1 {
		t.Fatalf("active thumbnails = %v, want the new one", got)
	}
}
