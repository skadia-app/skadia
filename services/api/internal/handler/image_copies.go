package handler

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// imageCopyTimeout limits the work on one copy.
const imageCopyTimeout = time.Minute

// maxCopyPixels keeps huge images out of memory. They are sent themselves.
const maxCopyPixels = 100_000_000

// imageCopySlots limits how many copies are made at once. A page full of new
// photos asks for all of its tiles together.
var imageCopySlots = make(chan struct{}, min(4, max(1, runtime.GOMAXPROCS(0)/2)))

// storedImage is a file of the user that smaller copies are made from.
type storedImage struct {
	fileID, contentType, fileName string
}

// serveImageCopy answers with a copy of img in the given size. The copy is made
// when it is first asked for and stays as long as img. An image that is small
// enough, or that no copy can be made of, is sent itself.
func (h *Handler) serveImageCopy(w http.ResponseWriter, r *http.Request, userID string, img storedImage, size imageutil.Rendition) {
	resolved, err := h.resolveImageCopy(r.Context(), userID, img, size)
	if err != nil {
		slog.Warn("serve image copy failed", "file_id", img.fileID, "error", err)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "image not available", r.URL.Path)
		return
	}
	serveResolvedFile(w, r, resolved)
}

func (h *Handler) resolveImageCopy(ctx context.Context, userID string, img storedImage, size imageutil.Rendition) (shadowfs.ResolvedFile, error) {
	copyID, err := h.imageCopy(ctx, userID, img, size)
	if err == nil && copyID != "" {
		var resolved shadowfs.ResolvedFile
		if resolved, err = h.ShadowFS.Resolve(ctx, userID, copyID); err == nil {
			return resolved, nil
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("image copy failed, sending the image itself", "file_id", img.fileID, "edge", size.MaxEdge, "error", err)
	}
	return h.ShadowFS.Resolve(ctx, userID, img.fileID)
}

// imageCopy returns the file ID of the copy of img in the given size and makes
// it if there is none yet. It returns "" if img serves as its own copy.
func (h *Handler) imageCopy(ctx context.Context, userID string, img storedImage, size imageutil.Rendition) (string, error) {
	if size.MaxEdge <= 0 || !strings.HasPrefix(img.contentType, "image/") {
		return "", nil
	}
	if id, err := shadowfs.FindImageCopy(ctx, h.DB.Pool, userID, img.fileID, size.MaxEdge); id != "" || err != nil {
		return id, err
	}
	select {
	case imageCopySlots <- struct{}{}:
		defer func() { <-imageCopySlots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	// Someone who scrolls on gives up the request, but the work begun is kept.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageCopyTimeout)
	defer cancel()
	// Another request may have made the copy while this one waited.
	if id, err := shadowfs.FindImageCopy(ctx, h.DB.Pool, userID, img.fileID, size.MaxEdge); id != "" || err != nil {
		return id, err
	}
	return h.makeImageCopy(ctx, userID, img, size)
}

func (h *Handler) makeImageCopy(ctx context.Context, userID string, img storedImage, size imageutil.Rendition) (string, error) {
	data, err := h.readStoredFile(ctx, userID, img.fileID)
	if err != nil {
		return "", err
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width*cfg.Height > maxCopyPixels {
		return "", nil
	}
	src := imageutil.Source{Data: data, ContentType: img.contentType, Ext: fileExtForContentType(img.contentType, img.fileName)}
	rendered, err := imageutil.Render(ctx, src, size)
	if err != nil || rendered == nil {
		return "", err
	}
	rec, err := h.ShadowFS.Put(ctx, shadowfs.ImageCopy(userID, img.fileID, size.MaxEdge, rendered), bytes.NewReader(rendered))
	if err != nil {
		return "", fmt.Errorf("store copy: %w", err)
	}
	// Deleting the image removes the copies it finds. It may have looked for
	// them before this one was stored.
	var exists bool
	err = h.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM user_files WHERE id = $1 AND user_id = $2)`, img.fileID, userID).Scan(&exists)
	if err != nil || exists {
		return rec.ID, err
	}
	return "", h.ShadowFS.Delete(ctx, userID, rec.ID)
}

func (h *Handler) readStoredFile(ctx context.Context, userID, fileID string) ([]byte, error) {
	rc, err := h.ShadowFS.Get(ctx, userID, fileID)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}
