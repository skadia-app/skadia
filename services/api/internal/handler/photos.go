package handler

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const photoFeedPageSize = 20

// ListPhotoFeed — GET /api/v1/photos?sort=date|added&page=1
func (h *Handler) ListPhotoFeed(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	sort := r.URL.Query().Get("sort")
	if sort != "added" {
		sort = "date"
	}
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	offset := (page - 1) * photoFeedPageSize

	rows, total, err := h.DB.ListPhotoFeed(r.Context(), userID, sort, photoFeedPageSize+1, offset)
	if err != nil {
		slog.Error("list photo feed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "db error", r.URL.Path)
		return
	}

	hasNext := len(rows) > photoFeedPageSize
	if hasNext {
		rows = rows[:photoFeedPageSize]
	}

	// Batch-fetch thumbnail file_ids from user_files in a single query.
	// photoIDs come from a user_id-scoped DB query above — safe to use as batch parameter.
	photoIDs := make([]string, len(rows))
	for i, row := range rows {
		photoIDs[i] = row.Photo.ID
	}
	thumbs := h.batchFetchThumbs(r.Context(), photoIDs, userID)

	for i := range rows {
		fillFeedPhotoURLs(&rows[i].Photo)
		if thumbs != nil {
			rows[i].Photo.ThumbFileID = thumbs[rows[i].Photo.ID]
		}
	}

	groups := groupPhotoFeedRows(rows, sort)

	var nextPage *int
	if hasNext {
		np := page + 1
		nextPage = &np
	}

	httputil.WriteJSON(w, http.StatusOK, model.PhotoFeedPage{
		Groups:   groups,
		NextPage: nextPage,
		Total:    total,
	})
}

// SearchPhotos — GET /api/v1/photos/search?q=text&limit=20
func (h *Handler) SearchPhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyPhotoEmbeddings) {
		return
	}

	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httputil.WriteJSON(w, http.StatusOK, []model.PhotoSearchResult{})
		return
	}
	limit := 20
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 50 {
		limit = l
	}

	embedding, err := h.ML.EmbedText(r.Context(), q)
	if err != nil {
		slog.Warn("photo search: text embedding failed, falling back to title-only", "error", err)
	}

	results, err := h.DB.SearchPhotos(r.Context(), userID, embedding, q, limit)
	if err != nil {
		slog.Error("search photos", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "db error", r.URL.Path)
		return
	}

	// Batch-fetch thumbnail file_ids from user_files in a single query.
	// photoIDs come from a user_id-scoped DB query above — safe to use as batch parameter.
	photoIDs := make([]string, len(results))
	for i, r := range results {
		photoIDs[i] = r.Photo.ID
	}
	thumbs := h.batchFetchThumbs(r.Context(), photoIDs, userID)

	for i := range results {
		fillFeedPhotoURLs(&results[i].Photo)
		if thumbs != nil {
			results[i].Photo.ThumbFileID = thumbs[results[i].Photo.ID]
		}
	}

	httputil.WriteJSON(w, http.StatusOK, results)
}

// fillFeedPhotoURLs setzt ThumbURL/PreviewURL/FullURL anhand der Photo-ID.
// Kein /api/v1/-Präfix — wird vom Frontend-API-Client hinzugefügt.
func fillFeedPhotoURLs(p *model.ActivityPhoto) {
	base := "/photos/" + p.ID
	p.ThumbURL = base + "/thumb"
	p.FullURL = base + "/full"
	p.PreviewURL = base + "/preview"
}

// groupPhotoFeedRows gruppiert DB-Zeilen in PhotoFeedGroup-Slices.
func groupPhotoFeedRows(rows []database.PhotoFeedRow, sort string) []model.PhotoFeedGroup {
	groups := make([]model.PhotoFeedGroup, 0)
	var current *model.PhotoFeedGroup

	for _, row := range rows {
		var key string
		if sort == "added" {
			key = row.Photo.CreatedAt.Format("2006-01-02")
		} else {
			if row.ActID != nil {
				key = *row.ActID
			} else {
				key = row.Photo.CreatedAt.Format("2006-01-02")
			}
		}

		if current == nil || current.GroupKey != key {
			if current != nil {
				groups = append(groups, *current)
			}
			current = &model.PhotoFeedGroup{
				GroupKey:  key,
				GroupType: "day",
			}
			if sort == "date" && row.ActID != nil {
				current.GroupType = "activity"
				current.Activity = row.ActivitySummary()
			}
		}
		current.Photos = append(current.Photos, row.Photo)
	}
	if current != nil {
		groups = append(groups, *current)
	}
	return groups
}
