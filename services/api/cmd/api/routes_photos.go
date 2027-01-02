package main

import (
	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/handler"
)

// mountPhotoRoutes registers the photo, media and file routes. It expects the
// authenticated /api/v1 router.
func mountPhotoRoutes(r chi.Router, h *handler.Handler) {
	// Activity Photos
	r.Post("/activities/{id}/photos", h.UploadActivityPhoto)
	r.Get("/activities/{id}/photos", h.ListActivityPhotos)
	r.Patch("/activities/{id}/photos/{photoID}", h.PatchActivityPhotoLocation)
	r.Delete("/activities/{id}/photos/{photoID}", h.DeleteActivityPhoto)
	r.Get("/photos/{photoID}/thumb", h.StreamActivityPhotoThumb)
	r.Get("/photos/{photoID}/card", h.StreamActivityPhotoCard)
	r.Get("/photos/{photoID}/full", h.StreamActivityPhotoFull)
	r.Get("/photos/{photoID}/preview", h.StreamActivityPhotoPreview)
	r.Get("/map/photos", h.ListMapPhotos)
	r.Get("/photos", h.ListPhotoFeed)
	r.Get("/photos/search", h.SearchPhotos)
	r.Get("/media/{bucket}/*", h.ServeMedia)
	r.Get("/files/{fileID}", h.ServeFile)

	// Media Upload (multi-file, EXIF auto-assignment)
	r.Post("/upload/media", h.UploadMedia)
}
