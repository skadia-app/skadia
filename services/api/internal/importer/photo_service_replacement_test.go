package importer

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

type replacementCleanupStorage struct {
	shadowfs.ShadowFS
	put func(context.Context, shadowfs.FileEntry) (shadowfs.FileRecord, error)
}

func (s *replacementCleanupStorage) Put(ctx context.Context, entry shadowfs.FileEntry, _ io.Reader) (shadowfs.FileRecord, error) {
	return s.put(ctx, entry)
}
func replacementCleanupRequest(t *testing.T) replaceActivityPhotoOriginalRequest {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2600, 8)), nil); err != nil {
		t.Fatal(err)
	}
	copies := renderPhotoCopies(context.Background(), buf.Bytes(), "image/jpeg", ".jpg", nil, nil)
	if copies.thumb == nil || copies.preview == nil {
		t.Fatal("the photo needs both copies")
	}
	return replaceActivityPhotoOriginalRequest{userID: "user-a", photoID: "photo-a", fileHash: "hash-a", contentType: "image/jpeg", photoBytes: buf.Bytes(), copies: copies}
}

func TestFinishReplacedPhotoStorageSharesCleanupDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requestCtx, cancel := context.WithCancel(context.Background())
		cancel()
		err := runQueuedPhotoCleanup(requestCtx, func(outer context.Context) error {
			deadline, _ := outer.Deadline()
			time.Sleep(10 * time.Second)
			var calls int
			svc := &Service{ShadowFS: &replacementCleanupStorage{put: func(ctx context.Context, entry shadowfs.FileEntry) (shadowfs.FileRecord, error) {
				calls++
				if got, ok := ctx.Deadline(); !ok || !got.Equal(deadline) {
					t.Fatalf("replacement write deadline = %v, want existing %v", got, deadline)
				}
				if entry.UserID != "user-a" || entry.ParentID == nil || *entry.ParentID != "photo-a" {
					t.Fatalf("unexpected write: %+v", entry)
				}
				if calls == 1 {
					time.Sleep(40 * time.Second)
				} else {
					<-ctx.Done()
				}
				return shadowfs.FileRecord{}, errors.New("synthetic derivative write failure")
			}}}
			err := svc.finishReplacedPhotoStorage(outer, replacementCleanupRequest(t), "", "new-a")
			if calls != 2 {
				t.Fatalf("derivative writes = %d, want both attempts", calls)
			}
			return err
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("replacement cleanup error = %v, want deadline exceeded", err)
		}
	})
}

func TestFinishReplacedPhotoStorageDoesNotReviveExpiredBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := runQueuedPhotoCleanup(context.Background(), func(outer context.Context) error {
			<-outer.Done()
			svc := &Service{ShadowFS: &replacementCleanupStorage{put: func(context.Context, shadowfs.FileEntry) (shadowfs.FileRecord, error) {
				t.Fatal("expired finalization started new derivative storage")
				return shadowfs.FileRecord{}, nil
			}}}
			return svc.finishReplacedPhotoStorage(outer, replacementCleanupRequest(t), "", "new-a")
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("replacement cleanup error = %v, want deadline exceeded", err)
		}
	})
}

func TestReplacementCancellationPrecedesMutation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("canceled replacement attempted database access: %v", r)
		}
	}()
	svc := &Service{}
	if _, err := svc.replaceActivityPhotoOriginal(ctx, replacementCleanupRequest(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation before mutation", err)
	}
}

func TestReplacementStoresPreparedDerivativesAfterSlowPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		req := replacementCleanupRequest(t)
		req.copies.thumb, req.copies.preview = []byte("prepared thumbnail"), []byte("prepared preview")
		time.Sleep(90 * time.Second)
		storageStarted := time.Now()
		var stored [][]byte
		svc := &Service{ShadowFS: &preparedDerivativeStorage{put: func(ctx context.Context, data []byte) {
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Before(storageStarted.Add(time.Minute)) {
				t.Fatal("media preparation consumed the storage cleanup budget")
			}
			stored = append(stored, data)
		}}}
		if err := svc.finishReplacedPhotoStorage(ctx, req, "", "new-a"); err != nil {
			t.Fatal(err)
		}
		if len(stored) != 2 || !bytes.Equal(stored[0], req.copies.thumb) || !bytes.Equal(stored[1], req.copies.preview) {
			t.Fatalf("prepared derivatives not retained: %d writes", len(stored))
		}
	})
}

type preparedDerivativeStorage struct {
	shadowfs.ShadowFS
	put func(context.Context, []byte)
}

func (s *preparedDerivativeStorage) Put(ctx context.Context, entry shadowfs.FileEntry, r io.Reader) (shadowfs.FileRecord, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return shadowfs.FileRecord{}, err
	}
	s.put(ctx, data)
	return shadowfs.FileRecord{}, nil
}

func TestReplacementMediaCancellationPrecedesMutation(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexec /bin/sleep 2\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("interrupted media generation reached database mutation: %v", r)
		}
	}()
	req := replacementCleanupRequest(t)
	req.contentType = "video/mp4"
	svc := &Service{}
	if _, err := svc.replaceActivityPhotoOriginal(ctx, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want media cancellation", err)
	}
}
