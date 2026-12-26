package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func assertStoredContent(t *testing.T, fs shadowfs.ShadowFS, userID, fileID string, want []byte) {
	t.Helper()
	file, err := fs.Get(t.Context(), userID, fileID)
	if err != nil {
		t.Fatalf("stored file is gone: %v", err)
	}
	defer file.Close()
	if got, err := io.ReadAll(file); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("stored file has %d bytes, want %d; err = %v", len(got), len(want), err)
	}
}

func TestRoutePhotoUploadedTwiceKeepsTheFirstPhoto(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			pool := fusionTestPool(t)
			user := insertTestUser(t, pool)
			h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newRoutePhotoStorageTestFS(t, pool, target)}
			route := insertTestRoute(t, h, user)
			data := jpegPatternTestImage(t, 300, 300, 90)
			upload := func(name string) *httptest.ResponseRecorder {
				rr := httptest.NewRecorder()
				h.UploadRoutePhoto(rr, newRoutePhotoUploadRequest(t, user, route, name, data))
				return rr
			}
			first := upload("first.jpg")
			var photo model.RoutePhoto
			if err := json.Unmarshal(first.Body.Bytes(), &photo); first.Code != http.StatusCreated || err != nil {
				t.Fatalf("first upload: status = %d, err = %v", first.Code, err)
			}
			if second := upload("second.jpg"); second.Code < http.StatusBadRequest {
				t.Fatalf("the same photo was accepted twice: status = %d", second.Code)
			}
			var fileID string
			if err := pool.QueryRow(t.Context(), `SELECT file_id::text FROM route_photos WHERE id = $1`, photo.ID).Scan(&fileID); err != nil {
				t.Fatal(err)
			}
			assertStoredContent(t, h.ShadowFS, user, fileID, data)
		})
	}
}

func TestTagCoverUploadedTwiceKeepsTheImage(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			pool := fusionTestPool(t)
			user := insertTestUser(t, pool)
			h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newRoutePhotoStorageTestFS(t, pool, target)}
			tag, err := h.DB.CreateTag(t.Context(), user, "Cover", "#112233", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			data := jpegPatternTestImage(t, 900, 900, 90)
			for range 2 {
				uploadTagCover(t, h, user, tag.ID, data)
			}
			current, err := h.DB.GetTagByID(t.Context(), tag.ID, user)
			if err != nil || current == nil || current.CoverFileID == nil {
				t.Fatalf("the second upload lost the cover: %v", err)
			}
			assertStoredContent(t, h.ShadowFS, user, *current.CoverFileID, data)

			var covers, thumbs int
			if err := pool.QueryRow(t.Context(), `
				SELECT COUNT(*) FILTER (WHERE file_type = 'media'), COUNT(*) FILTER (WHERE file_type = 'thumb')
				FROM user_files WHERE user_id = $1 AND parent_type = 'tag' AND parent_id = $2`, user, tag.ID,
			).Scan(&covers, &thumbs); err != nil {
				t.Fatal(err)
			}
			if covers != 1 || thumbs != 1 {
				t.Errorf("stored files of the tag: %d covers and %d thumbnails, want 1 each", covers, thumbs)
			}
		})
	}
}

// Removing a cover leaves its thumbnail, and the tag shows its newest one. That
// must be the right one when an earlier image returns.
func TestTagCoverThumbnailOfAnImageThatReturns(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			pool := fusionTestPool(t)
			user := insertTestUser(t, pool)
			h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newRoutePhotoStorageTestFS(t, pool, target)}
			tag, err := h.DB.CreateTag(t.Context(), user, "Cover", "#112233", "#FFFFFF", false, nil, nil, "", nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			show := func(data []byte) (hash string) {
				t.Helper()
				uploadTagCover(t, h, user, tag.ID, data)
				if err := pool.QueryRow(t.Context(), `
					SELECT file_hash FROM user_files
					WHERE user_id = $1 AND file_type = 'thumb' AND parent_type = 'tag' AND parent_id = $2 AND status = 'active'
					ORDER BY created_at DESC LIMIT 1`, user, tag.ID).Scan(&hash); err != nil {
					t.Fatal(err)
				}
				return hash
			}
			remove := func() {
				t.Helper()
				req := httptest.NewRequestWithContext(context.WithValue(t.Context(), middleware.UserIDKey, user), http.MethodDelete, "/image", nil)
				rr := httptest.NewRecorder()
				h.ClearTagCoverImage(rr, injectChiURLParam(req, "id", tag.ID))
				if rr.Code != http.StatusOK {
					t.Fatalf("remove cover: status = %d", rr.Code)
				}
			}
			image, other := jpegPatternTestImage(t, 900, 900, 90), jpegPatternTestImage(t, 900, 1200, 90)
			want := show(image)
			remove()
			if show(other) == want {
				t.Fatal("the other image has the same thumbnail")
			}
			remove()
			if show(image) != want {
				t.Error("the newest thumbnail does not belong to the current cover")
			}
		})
	}
}

func uploadTagCover(t *testing.T, h *Handler, user, tagID string, data []byte) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("image", "cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(context.WithValue(t.Context(), middleware.UserIDKey, user), http.MethodPost, "/image", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	rr := httptest.NewRecorder()
	h.UploadTagCoverImage(rr, injectChiURLParam(req, "id", tagID))
	if rr.Code != http.StatusOK {
		t.Fatalf("upload cover: status = %d, body = %s", rr.Code, rr.Body.String())
	}
}

func TestDiscardedQueueItemKeepsTheFileOfItsTwin(t *testing.T) {
	for _, target := range []string{"local", "s3"} {
		t.Run(target, func(t *testing.T) {
			pool := fusionTestPool(t)
			user := insertTestUser(t, pool)
			h := &Handler{DB: &database.DB{Pool: pool}, ShadowFS: newUploadMediaQueueStorageFS(t, pool, target)}
			data := []byte("%PDF-1.4\n%%EOF\n")
			ctx := withUserAndAdmin(t.Context(), user, false)
			var queueIDs []string
			for range 2 {
				result := h.queueMediaFile(httptest.NewRequestWithContext(ctx, http.MethodPost, "/upload", nil),
					user, "receipt.pdf", "application/pdf", data, "pdf_untyped", nil)
				if result.QueueID == nil {
					t.Fatalf("file was not queued: %#v", result)
				}
				queueIDs = append(queueIDs, *result.QueueID)
			}

			rr := httptest.NewRecorder()
			h.DeleteImportQueueItem(rr, injectChiURLParam(httptest.NewRequestWithContext(ctx, http.MethodDelete, "/queue", nil), "id", queueIDs[0]))
			if rr.Code != http.StatusNoContent {
				t.Fatalf("discard queue item: status = %d, body = %s", rr.Code, rr.Body.String())
			}

			item, err := h.DB.GetImportQueueItem(t.Context(), queueIDs[1], user)
			if err != nil || item == nil {
				t.Fatalf("load the other queue item: %v", err)
			}
			fileID, _ := item.Metadata["file_store_id"].(string)
			assertStoredContent(t, h.ShadowFS, user, fileID, data)
		})
	}
}
