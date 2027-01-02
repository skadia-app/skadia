package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRoutePhotoCopiesHaveTheirSizes(t *testing.T) {
	f := newImageCopyFixture(t)
	route := insertTestRoute(t, &Handler{DB: &database.DB{Pool: f.pool}}, f.user)
	rr := httptest.NewRecorder()
	req := newRoutePhotoUploadRequest(t, f.user, route, "route.jpg", jpegPatternTestImage(t, 2600, 1300, 85))
	f.h.UploadRoutePhoto(rr, req.WithContext(dbaccount.As(req.Context(), f.user)))
	var photo model.RoutePhoto
	if err := json.Unmarshal(rr.Body.Bytes(), &photo); err != nil || rr.Code != http.StatusCreated {
		t.Fatalf("upload: %d, %v; %s", rr.Code, err, rr.Body.String())
	}
	for _, want := range []struct {
		name   string
		handle http.HandlerFunc
		w, h   int
	}{
		{"thumb", f.h.StreamRoutePhotoThumb, 200, 100},
		{"preview", f.h.StreamRoutePhotoPreview, 2560, 1280},
		{"full", f.h.StreamRoutePhotoFull, 2600, 1300},
	} {
		wantImageSize(t, want.name, f.get(t, f.user, want.handle, "id", route, "photoId", photo.ID), want.w, want.h)
	}
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO user_enrichment_settings (user_id, photo_preview_size) VALUES ($1, '1080p')
		ON CONFLICT (user_id) DO UPDATE SET photo_preview_size = EXCLUDED.photo_preview_size`, f.user); err != nil {
		t.Fatal(err)
	}
	wantImageSize(t, "preview in the new size", f.get(t, f.user, f.h.StreamRoutePhotoPreview, "id", route, "photoId", photo.ID), 1920, 960)
}
