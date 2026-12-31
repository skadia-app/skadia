package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const (
	maxTrackPreviewBodyBytes   = 64 << 10 // 64 KiB
	maxTrackPreviewActivityIDs = 500
	defaultTrackPreviewLimit   = 50
	maxTrackPreviewLimit       = 100
)

// GetTrackPreviews handles POST /api/v1/activities/track-previews.
// It returns paginated activity metadata, tags, lead photo, and the
// bounding boxes for a batch of activity IDs owned by the authenticated user. A
// recording group is one entry: its primary recording with the requested
// activities it stands for in track_ids.
func (h *Handler) GetTrackPreviews(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxTrackPreviewBodyBytes)

	var req *model.TrackPreviewsRequest
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Request Entity Too Large", "request body exceeds 64 KiB limit", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Request Entity Too Large", "request body exceeds 64 KiB limit", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}

	if len(req.ActivityIDs) == 0 {
		httputil.WriteJSON(w, http.StatusOK, model.TrackPreviewsResponse{
			Items: make([]model.TrackPreviewItem, 0),
			Total: 0,
		})
		return
	}

	seen := make(map[string]struct{}, min(len(req.ActivityIDs), maxTrackPreviewActivityIDs))
	deduped := make([]string, 0, min(len(req.ActivityIDs), maxTrackPreviewActivityIDs))
	for _, raw := range req.ActivityIDs {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_ids must contain valid UUIDs", r.URL.Path)
			return
		}
		canon := parsed.String()
		if _, exists := seen[canon]; exists {
			continue
		}
		seen[canon] = struct{}{}
		deduped = append(deduped, canon)
		if len(deduped) > maxTrackPreviewActivityIDs {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_ids exceeds maximum of 500 unique IDs", r.URL.Path)
			return
		}
	}

	limit := req.Limit
	if limit <= 0 {
		limit = defaultTrackPreviewLimit
	} else if limit > maxTrackPreviewLimit {
		limit = maxTrackPreviewLimit
	}
	offset := max(req.Offset, 0)

	resp, err := h.DB.GetTrackPreviews(r.Context(), userID, model.TrackPreviewsRequest{
		ActivityIDs: deduped, Limit: limit, Offset: offset, IncludeLine: req.IncludeLine, IncludeNet: req.IncludeNet,
	})
	if httputil.HandleDBErr(w, r, err, "activities not found", "op", "get_track_previews") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, resp)
}
