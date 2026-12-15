package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

type tagResponse struct {
	model.Tag
	DisplayKey     *string `json:"display_key,omitempty"`
	DescriptionKey *string `json:"description_key,omitempty"`
}

func tagResponseFromModel(tag model.Tag) tagResponse {
	return tagResponse{Tag: tag}
}

func tagResponsesFromModels(tags []model.Tag) []tagResponse {
	responses := make([]tagResponse, len(tags))
	for i := range tags {
		responses[i] = tagResponseFromModel(tags[i])
	}
	return responses
}

// ListTags returns all tags for the authenticated user.
func (h *Handler) ListTags(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	tags, err := h.DB.ListTags(r.Context(), userID)
	if err != nil {
		slog.Error("list tags failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list tags", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponsesFromModels(tags))
}

// CreateTag creates a new tag for the authenticated user.
func (h *Handler) CreateTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Name            string          `json:"name"`
		Color           string          `json:"color"`
		TextColor       string          `json:"text_color"`
		Conditions      json.RawMessage `json:"conditions,omitempty"`
		ConditionGroups json.RawMessage `json:"condition_groups,omitempty"`
		ConditionsLogic string          `json:"conditions_logic,omitempty"`
		Description     *string         `json:"description,omitempty"`
		Lat             *float64        `json:"lat"`
		Lng             *float64        `json:"lng"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}

	// Colors: empty → default, otherwise a hex color.
	var colorOK bool
	if req.Color, colorOK = requestColor(w, r, "color", req.Color, model.DefaultTagColor); !colorOK {
		return
	}
	if req.TextColor, colorOK = requestColor(w, r, "text_color", req.TextColor, model.DefaultTagTextColor); !colorOK {
		return
	}

	// Derive is_auto from presence of conditions — never trust client-supplied flag
	isAuto := len(req.ConditionGroups) > 2 || len(req.Conditions) > 2

	tag, err := h.DB.CreateTag(r.Context(), userID, req.Name, req.Color, req.TextColor, isAuto, []byte(req.Conditions), []byte(req.ConditionGroups), req.ConditionsLogic, req.Description, req.Lat, req.Lng)
	if err != nil {
		slog.Error("create tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create tag", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, tagResponseFromModel(*tag))
}

// UpdateTag updates an existing tag.
func (h *Handler) UpdateTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	// Use json.RawMessage for lat/lng so we can distinguish "absent" from "null".
	var req struct {
		Name            string           `json:"name"`
		Color           string           `json:"color"`
		TextColor       string           `json:"text_color"`
		Conditions      *json.RawMessage `json:"conditions,omitempty"`
		ConditionGroups *json.RawMessage `json:"condition_groups,omitempty"`
		ConditionsLogic *string          `json:"conditions_logic,omitempty"`
		Description     *string          `json:"description,omitempty"`
		Lat             *json.RawMessage `json:"lat"`
		Lng             *json.RawMessage `json:"lng"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	// Colors: empty leaves the stored color unchanged, otherwise a hex color.
	var colorOK bool
	if req.Color, colorOK = requestColor(w, r, "color", req.Color, ""); !colorOK {
		return
	}
	if req.TextColor, colorOK = requestColor(w, r, "text_color", req.TextColor, ""); !colorOK {
		return
	}

	var condBytes *[]byte
	if req.Conditions != nil {
		b := []byte(*req.Conditions)
		condBytes = &b
	}

	var condGroupBytes *[]byte
	if req.ConditionGroups != nil {
		b := []byte(*req.ConditionGroups)
		condGroupBytes = &b
	}

	// Derive is_auto from updated conditions — never trust client-supplied flag.
	// Only recompute when at least one conditions field is being updated.
	var isAuto *bool
	if req.Conditions != nil || req.ConditionGroups != nil {
		var condGroupLen, condLen int
		if req.ConditionGroups != nil {
			condGroupLen = len(*req.ConditionGroups)
		}
		if req.Conditions != nil {
			condLen = len(*req.Conditions)
		}
		v := condGroupLen > 2 || condLen > 2
		isAuto = &v
	}

	// Parse lat/lng from raw JSON — nil raw = field absent = don't update.
	// "null" raw = clear location. A number = set location.
	var lat, lng *float64
	locationPresent := req.Lat != nil || req.Lng != nil
	if req.Lat != nil && string(*req.Lat) != "null" {
		var f float64
		if err := json.Unmarshal(*req.Lat, &f); err == nil {
			lat = &f
		}
	}
	if req.Lng != nil && string(*req.Lng) != "null" {
		var f float64
		if err := json.Unmarshal(*req.Lng, &f); err == nil {
			lng = &f
		}
	}

	// Guard: renaming a system modifier tag to another reserved name would reach
	// the DB as a UNIQUE-violation with no useful error message. Detect and reject
	// early with a 409 so the frontend shows a clear explanation.
	// Only fires when (a) the request changes the name, (b) the existing tag is a
	// promoted system modifier tag (IsSystem=true AND IsSystemModifierTagName), and
	// (c) the new name is also reserved. Non-system rows with a reserved name (not
	// yet promoted) are not blocked here; regular renames of system tags to
	// non-reserved names pass through to the m.2 trigger for propagation.
	if req.Name != "" {
		existing, loadErr := h.DB.GetTagByID(r.Context(), tagID, userID)
		if loadErr != nil {
			slog.Error("update tag: load existing tag failed", "error", loadErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
			return
		}
		if existing == nil {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		if existing.IsSystem && database.IsSystemModifierTagName(existing.Name) &&
			req.Name != existing.Name && database.IsSystemModifierTagName(req.Name) {
			httputil.WriteError(w, http.StatusConflict, "Conflict",
				fmt.Sprintf("cannot rename system modifier tag %q to another reserved name %q; reserved names (Indoor, Pendeln, virtuell, E-Bike) are bound to specific modifier columns and cannot be aliased",
					existing.Name, req.Name),
				r.URL.Path)
			return
		}
	}

	tag, err := h.DB.UpdateTag(r.Context(), tagID, userID, req.Name, req.Color, req.TextColor, isAuto, condBytes, condGroupBytes, req.ConditionsLogic, req.Description, lat, lng, locationPresent)
	if err != nil {
		slog.Error("update tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	if locationPresent && lat != nil && lng != nil {
		tagIDForBackfill := tagID
		userIDForBackfill := userID
		// recompute=true: coordinates changed, re-calculate for all linked activities.
		// Both backfills run in parallel with a 5-minute timeout.
		go func() {
			ctx2, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			g, gCtx := errgroup.WithContext(ctx2)
			g.Go(func() error {
				if err := h.backfillSunTimesForLocationTag(gCtx, userIDForBackfill, tagIDForBackfill, nil, true); err != nil {
					slog.Warn("update tag: sun times backfill failed", "tag_id", tagIDForBackfill, "error", err)
				}
				return nil
			})
			g.Go(func() error {
				if err := h.backfillWeatherForLocationTag(gCtx, userIDForBackfill, tagIDForBackfill, nil, true); err != nil {
					slog.Warn("update tag: weather backfill failed", "tag_id", tagIDForBackfill, "error", err)
				}
				return nil
			})
			_ = g.Wait()
		}()
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(*tag))
}

// DeleteTag deletes a tag.
func (h *Handler) DeleteTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	// Resolve cover file references before deletion so we can clean up storage.
	var coverFileID string
	_ = h.DB.Pool.QueryRow(r.Context(),
		`SELECT COALESCE(cover_file_id::text, '')
		 FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&coverFileID)

	if err := h.DB.DeleteTag(r.Context(), tagID, userID); err != nil {
		if err.Error() == "tag not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		slog.Error("delete tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete tag", r.URL.Path)
		return
	}

	// Best-effort ShadowFS cleanup (cover image).
	if coverFileID != "" && h.ShadowFS != nil {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, coverFileID); delErr != nil {
			slog.Warn("delete tag: ShadowFS.Delete cover failed", "tag_id", tagID, "file_id", coverFileID, "error", delErr)
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// UploadTagCoverImage uploads a cover image for a tag (location pin).
// Supports multipart file upload (field "file") or JSON body with { "activity_photo_url": "..." }.
// POST /api/v1/tags/{id}/cover-image
func (h *Handler) UploadTagCoverImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	// Ownership check
	tag, err := h.DB.GetTagByID(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("upload tag cover: get tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	ct := r.Header.Get("Content-Type")

	// JSON body path: legacy — now a no-op.
	// Now a no-op: just return the current tag state.
	if strings.HasPrefix(ct, "application/json") {
		updated, err := h.DB.UpdateTag(r.Context(), tagID, userID, "", "", "", nil, nil, nil, nil, nil, nil, nil, false)
		if err != nil {
			slog.Error("update tag cover failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update tag", r.URL.Path)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(*updated))
		return
	}

	// Multipart file upload path
	const maxCoverSize = 10 << 20 // 10 MB
	r.Body = http.MaxBytesReader(w, r.Body, maxCoverSize)
	if err := r.ParseMultipartForm(maxCoverSize); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file too large (max 10 MB)", r.URL.Path)
		return
	}

	file, header, err := r.FormFile("image")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "no file in request (field: image)", r.URL.Path)
		return
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		slog.Error("read cover image data failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read file", r.URL.Path)
		return
	}

	// Validate image type by inspecting the actual file bytes (magic bytes),
	// not the client-supplied Content-Type header which can be spoofed.
	detectedCT, errMsg := validateImageBytes(data)
	if errMsg != "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", errMsg, r.URL.Path)
		return
	}
	fileCT := detectedCT

	// Resolve old cover_file_id so we can delete it after successful DB update.
	oldCoverFileID := ""
	if tag.CoverFileID != nil {
		oldCoverFileID = *tag.CoverFileID
	}

	// Upload cover image to ShadowFS.
	var coverFileID string
	if h.ShadowFS != nil {
		rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "media",
			ContentType: fileCT,
			FileName:    header.Filename,
			SizeBytes:   int64(len(data)),
			ParentType:  func() *string { s := "tag"; return &s }(),
			ParentID:    &tagID,
			Tags:        map[string]string{"role": "cover"},
		}, bytes.NewReader(data))
		if putErr != nil {
			slog.Error("shadowfs upload tag cover failed", "error", putErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store cover image", r.URL.Path)
			return
		}
		coverFileID = rec.ID
	} else {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "no storage configured", r.URL.Path)
		return
	}

	// Link ShadowFS record to domain row BEFORE reading back the tag,
	// so the response includes the correct cover_file_id.
	if coverFileID != "" {
		if _, dbErr := h.DB.Pool.Exec(r.Context(),
			`UPDATE tags SET cover_file_id = $1 WHERE id = $2 AND user_id = $3`,
			coverFileID, tagID, userID,
		); dbErr != nil {
			slog.Error("tags: set cover_file_id failed", "tag_id", tagID, "error", dbErr)
			if h.ShadowFS != nil {
				if delErr := h.ShadowFS.Delete(r.Context(), userID, coverFileID); delErr != nil {
					slog.Warn("upload tag cover: ShadowFS.Delete new cover rollback failed", "tag_id", tagID, "file_id", coverFileID, "error", delErr)
				}
			}
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update tag", r.URL.Path)
			return
		}
	}

	// Generate and store thumbnail (best-effort, non-fatal).
	if coverFileID != "" {
		if thumbData, thumbErr := imageutil.Resize(data, 800, 800, 85); thumbErr == nil && thumbData != nil {
			_, _ = h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "thumb",
				ContentType: "image/jpeg",
				FileName:    "cover_thumb.jpg",
				SizeBytes:   int64(len(thumbData)),
				ParentType:  func() *string { s := "tag"; return &s }(),
				ParentID:    &tagID,
			}, bytes.NewReader(thumbData))
		}
	}

	// Read back the tag with the updated cover_file_id.
	updated, err := h.DB.GetTagByID(r.Context(), tagID, userID)
	if err != nil || updated == nil {
		slog.Error("upload tag cover: reload tag failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to reload tag", r.URL.Path)
		return
	}

	// Delete old cover AFTER successful DB update to avoid orphaning new file on error.
	if oldCoverFileID != "" && h.ShadowFS != nil {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, oldCoverFileID); delErr != nil {
			slog.Warn("upload tag cover: ShadowFS.Delete old cover failed", "tag_id", tagID, "file_id", oldCoverFileID, "error", delErr)
		}
		// Also delete old thumbnail (best-effort).
		var oldThumbID string
		_ = h.DB.Pool.QueryRow(r.Context(),
			`SELECT id::text FROM user_files
			 WHERE user_id = $1 AND file_type = 'thumb'
			   AND parent_type = 'tag' AND parent_id = $2
			   AND id != (SELECT id FROM user_files WHERE user_id = $1 AND file_type = 'thumb' AND parent_type = 'tag' AND parent_id = $2 ORDER BY created_at DESC LIMIT 1)
			   AND status = 'active'
			 LIMIT 1`,
			userID, tagID,
		).Scan(&oldThumbID)
		if oldThumbID != "" {
			_ = h.ShadowFS.Delete(r.Context(), userID, oldThumbID)
		}
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(*updated))
}

// ClearTagCoverImage löscht das Cover-Bild und den Thumbnail eines Tags.
// Das verknüpfte Activity-Photo bleibt unangetastet.
// DELETE /api/v1/tags/{id}/cover-image
func (h *Handler) ClearTagCoverImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	tag, err := h.DB.GetTagByID(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("clear tag cover: get tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	// Resolve ShadowFS file_id for deletion (best-effort).
	coverFileID := ""
	if tag.CoverFileID != nil {
		coverFileID = *tag.CoverFileID
	}

	// ShadowFS delete.
	if coverFileID != "" && h.ShadowFS != nil {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, coverFileID); delErr != nil {
			slog.Warn("clear tag cover: ShadowFS.Delete failed", "tag_id", tagID, "file_id", coverFileID, "error", delErr)
		}
	}

	updated, err := h.DB.ClearTagCoverFile(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("clear tag cover: DB update failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to clear cover image", r.URL.Path)
		return
	}
	if updated == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(*updated))
}

// ServeTagCover serves the tag cover image (thumbnail preferred, original fallback).
// GET /api/v1/tags/{id}/cover
func (h *Handler) ServeTagCover(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	tag, err := h.DB.GetTagByID(r.Context(), tagID, userID)
	if err != nil || tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}
	if tag.CoverFileID == nil || *tag.CoverFileID == "" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no cover image", r.URL.Path)
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "storage not configured", r.URL.Path)
		return
	}

	// Prefer thumbnail if available.
	var thumbFileID string
	_ = h.DB.Pool.QueryRow(r.Context(),
		`SELECT id::text FROM user_files
		 WHERE user_id = $1 AND file_type = 'thumb'
		   AND parent_type = 'tag' AND parent_id = $2
		   AND status = 'active'
		 ORDER BY created_at DESC LIMIT 1`,
		userID, tagID,
	).Scan(&thumbFileID)
	if thumbFileID != "" {
		resolved, resolveErr := h.ShadowFS.Resolve(r.Context(), userID, thumbFileID)
		if resolveErr == nil {
			serveResolvedFile(w, r, resolved)
			return
		}
	}

	// Fallback: serve original cover image.
	resolved, resolveErr := h.ShadowFS.Resolve(r.Context(), userID, *tag.CoverFileID)
	if resolveErr != nil {
		slog.Error("serve tag cover: resolve failed", "tag_id", tagID, "file_id", *tag.CoverFileID, "error", resolveErr)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "cover image not found", r.URL.Path)
		return
	}
	serveResolvedFile(w, r, resolved)
}

// tagOwnsHandlerRemovalReconcile reports whether the handler is responsible
// for clearing this tag's activity_tag_removals row on assign. The resync
// function skadia_resync_system_modifier_tags owns that row for
// registry-backed system modifier tags (Indoor, Pendeln, virtuell, E-Bike);
// the handler must skip those. All other tags — regular user tags AND
// non-modifier system tags such as Wettkampf, Wetter, Frost — keep the
// handler-level path. Both IsSystem AND IsSystemModifierTagName must be true
// to skip: a non-promoted row with IsSystem=false and a reserved name still
// belongs to the handler.
func tagOwnsHandlerRemovalReconcile(tag *model.Tag) bool {
	return !tag.IsSystem || !database.IsSystemModifierTagName(tag.Name)
}

// isSystemNonModifierTag reports whether a tag is a system tag that is NOT
// a registry-backed modifier tag. The unassign path calls RecordTagRemoval
// only for these tags (system modifier tags have their own resync path;
// regular user tags are never auto-assigned by enrichment so they need no
// removal record). Both IsSystem AND NOT IsSystemModifierTagName must hold.
func isSystemNonModifierTag(tag *model.Tag) bool {
	return tag.IsSystem && !database.IsSystemModifierTagName(tag.Name)
}

// AssignActivitiesToTag manually assigns a list of activities to a tag.
// POST /api/v1/tags/{id}/assign-activities
// Body: {"activity_ids": ["id1", "id2"]}
func (h *Handler) AssignActivitiesToTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	var req struct {
		ActivityIDs []string `json:"activity_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "activity_ids must not be empty", r.URL.Path)
		return
	}

	tag, tagErr := h.DB.GetTagByID(r.Context(), tagID, userID)
	if tagErr != nil {
		slog.Error("assign activities: get tag failed", "tag_id", tagID, "error", tagErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	isModifier := !tagOwnsHandlerRemovalReconcile(tag)
	var beforeByID map[string]*model.Activity
	if isModifier {
		var snapErr error
		beforeByID, snapErr = h.snapshotActivities(r.Context(), userID, req.ActivityIDs)
		if snapErr != nil {
			slog.Error("assign activities: snapshot activities failed", "tag_id", tagID, "error", snapErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activities", r.URL.Path)
			return
		}
	}

	accepted, err := h.DB.AssignActivitiesToTag(r.Context(), tagID, userID, req.ActivityIDs)
	if err != nil {
		slog.Error("assign activities to tag failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to assign activities", r.URL.Path)
		return
	}

	// Clear removal records only for IDs the DB layer actually accepted.
	// Cross-user IDs and (for cycling-only E-Bike) non-cycling IDs are silently
	// dropped upstream — no removal record, file refresh, or backfill should run
	// for them.
	// For system modifier tags, activity_tag_removals reconcile is handled by
	// skadia_resync_system_modifier_tags inside the helper tx; a second
	// ClearTagRemoval call from the handler would be a redundant double-write.
	var postCommitErr error
	if !isModifier {
		for _, actID := range accepted {
			if err := h.DB.ClearTagRemoval(r.Context(), actID, tagID); err != nil {
				slog.Warn("clear tag removal", "err", err, "activity", actID, "tag", tagID)
			}
		}
		if !deferActivityFileRefresh(r) {
			var refreshErrs []error
			for _, actID := range accepted {
				if err := h.refreshActivityFilePath(r.Context(), userID, actID, ""); err != nil {
					slog.Warn("assign activities: refresh activity file path failed", "activity_id", actID, "error", err)
					refreshErrs = append(refreshErrs, fmt.Errorf("refresh file path for activity %s: %w", actID, err))
				}
			}
			postCommitErr = errors.Join(refreshErrs...)
		}
	} else {
		postCommitErr = h.reconcileActivitySnapshots(r.Context(), userID, accepted, beforeByID, deferActivityFileRefresh(r))
	}

	// Location-Pin-Trigger: fetch weather/sun-times for indoor activities that
	// now have a location via this tag. recompute=false: only fill activities
	// that have no data yet (newly assigned). Skip when nothing was accepted —
	// the goroutine would do empty-set queries and burn a goroutine for no work.
	if len(accepted) > 0 {
		activityIDs := accepted
		go func() {
			ctx2, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := h.backfillWeatherForLocationTag(ctx2, userID, tagID, activityIDs, false); err != nil {
				slog.Warn("location tag weather backfill failed", "tag_id", tagID, "error", err)
			}
			if err := h.backfillSunTimesForLocationTag(ctx2, userID, tagID, activityIDs, false); err != nil {
				slog.Warn("location tag sun times backfill failed", "tag_id", tagID, "error", err)
			}
		}()
	}

	if postCommitErr != nil {
		slog.Error("assign activities: reconcile side effects failed", "tag_id", tagID, "error", postCommitErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "activities assigned, but side-effect reconciliation failed", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// A location edit refreshes every linked indoor activity. Newly assigned
// tags fill missing or previously failed weather only.
func (h *Handler) backfillWeatherForLocationTag(ctx context.Context, userID, tagID string, activityIDs []string, recompute bool) error {
	rows, err := h.DB.Pool.Query(ctx, "SELECT a.id"+locationWeatherFrom+
		" AND ($3 OR a.id=ANY($4::uuid[])) ORDER BY a.id", userID, tagID, recompute, activityIDs)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var firstErr error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := h.refreshLocationWeather(ctx, userID, tagID, id, recompute); err != nil {
			slog.Warn("location weather update failed", "activity_id", id, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Repeat the candidate predicate under the activity lock. An activity may
// have changed recordings or lost its location while the job was queued.
const locationWeatherFrom = `
 FROM activities a
 JOIN activity_tags link ON link.activity_id=a.id
 JOIN tags t ON t.id=link.tag_id AND t.user_id=a.user_id
 LEFT JOIN activities p ON p.id=a.parent_id AND p.user_id=a.user_id
 WHERE a.user_id=$1 AND t.id=$2 AND NOT a.has_gps AND NOT a.is_virtual
   AND a.import_pending_hash IS NULL AND p.import_pending_hash IS NULL
   AND t.lat BETWEEN -90 AND 90 AND t.lng BETWEEN -180 AND 180
   AND (t.lat<>0 OR t.lng<>0)
   AND ($3 OR 'weather'=ANY(a.rule_unavailable_sources) OR
        NOT EXISTS (SELECT FROM activity_weather aw WHERE aw.activity_id=a.id))`

func (h *Handler) refreshLocationWeather(ctx context.Context, userID, tagID, id string, recompute bool) error {
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	var data model.ActivityData
	err = h.DB.Pool.QueryRow(ctx, "SELECT a.started_at, t.lat, t.lng"+locationWeatherFrom+" AND a.id=$4",
		userID, tagID, recompute, id).Scan(&data.StartedAt, &data.StartLat, &data.StartLng)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, "weather"); err != nil {
		return err
	}
	if err := enrichment.RefreshBackfillWeather(ctx, h.DB, userID, id, &data, h.Stage1Deps); err != nil {
		return err
	}
	return h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, "weather")
}

// backfillSunTimesForLocationTag fills sunrise_at, sunset_at and time_of_day for
// indoor activities linked to the given location tag.
// When recompute=true, all linked activities are re-processed (sunrise_at IS NULL filter dropped);
// activityIDs is ignored in that case.
// When recompute=false and activityIDs is non-empty, only those specific activities are processed
// (restricted to ones that still have no sun data). When recompute=false and activityIDs is empty,
// all linked activities without sun data are filled.
func (h *Handler) backfillSunTimesForLocationTag(ctx context.Context, userID, tagID string, activityIDs []string, recompute bool) error {
	// Read tag coordinates
	var lat, lng *float64
	err := h.DB.Pool.QueryRow(ctx,
		`SELECT lat, lng FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&lat, &lng)
	if err != nil || lat == nil || lng == nil {
		return nil // not a location tag
	}

	// Find indoor activities linked to this tag
	var rows pgx.Rows
	if recompute {
		rows, err = h.DB.Pool.Query(ctx, `
		SELECT a.id, a.started_at, a.ended_at
		FROM activities a
		JOIN activity_tags at ON at.activity_id = a.id
		WHERE at.tag_id = $1
		  AND a.user_id = $2
		  AND a.has_gps = false
		  AND a.is_virtual = false
		  AND a.started_at IS NOT NULL
		  AND a.ended_at IS NOT NULL`,
			tagID, userID)
	} else if len(activityIDs) > 0 {
		rows, err = h.DB.Pool.Query(ctx, `
		SELECT a.id, a.started_at, a.ended_at
		FROM activities a
		JOIN activity_tags at ON at.activity_id = a.id
		WHERE at.tag_id = $1
		  AND a.user_id = $2
		  AND a.has_gps = false
		  AND a.is_virtual = false
		  AND a.sunrise_at IS NULL
		  AND a.started_at IS NOT NULL
		  AND a.ended_at IS NOT NULL
		  AND a.id = ANY($3)`,
			tagID, userID, activityIDs)
	} else {
		rows, err = h.DB.Pool.Query(ctx, `
		SELECT a.id, a.started_at, a.ended_at
		FROM activities a
		JOIN activity_tags at ON at.activity_id = a.id
		WHERE at.tag_id = $1
		  AND a.user_id = $2
		  AND a.has_gps = false
		  AND a.is_virtual = false
		  AND a.sunrise_at IS NULL
		  AND a.started_at IS NOT NULL
		  AND a.ended_at IS NOT NULL`,
			tagID, userID)
	}
	if err != nil {
		return err
	}
	defer rows.Close()

	type candidate struct {
		id        string
		startedAt time.Time
		endedAt   time.Time
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.startedAt, &c.endedAt); err == nil {
			candidates = append(candidates, c)
		}
	}
	rows.Close()

	// Determine timezone once for this location tag (same for all linked activities)
	tz := enrichment.DetermineTimezone(*lat, *lng)

	for _, c := range candidates {
		sun := enrichment.CalculateSunTimes(*lat, *lng, *lat, *lng, c.startedAt, c.endedAt, nil)
		periods := enrichment.TimeOfDayPeriods(*lat, *lng, c.startedAt, c.endedAt)

		fields := map[string]any{}
		if sun.SunriseAt != nil {
			fields["sunrise_at"] = *sun.SunriseAt
		}
		if sun.SunsetAt != nil {
			fields["sunset_at"] = *sun.SunsetAt
		}
		if len(periods) > 0 {
			fields["time_of_day"] = periods
		}
		if tz != "" {
			fields["timezone"] = tz
		}
		if len(fields) > 0 {
			if err := h.DB.UpdateEnrichmentFields(ctx, c.id, fields); err != nil {
				slog.Warn("location pin sun times update failed", "activity_id", c.id, "error", err)
			}
		}
	}
	return nil
}

// UnassignActivitiesFromTag removes a list of activities from a tag.
// DELETE /api/v1/tags/{id}/activities
// Body: {"activity_ids": ["id1", "id2"]}
func (h *Handler) UnassignActivitiesFromTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	var req struct {
		ActivityIDs []string `json:"activity_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid body", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Load tag to check if it's a system tag (for recording removal decision).
	tag, tagErr := h.DB.GetTagByID(r.Context(), tagID, userID)
	if tagErr != nil {
		slog.Error("unassign activities: get tag failed", "tag_id", tagID, "error", tagErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	isModifier := !tagOwnsHandlerRemovalReconcile(tag)
	var beforeByID map[string]*model.Activity
	if isModifier {
		var snapErr error
		beforeByID, snapErr = h.snapshotActivities(r.Context(), userID, req.ActivityIDs)
		if snapErr != nil {
			slog.Error("unassign activities: snapshot activities failed", "tag_id", tagID, "error", snapErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activities", r.URL.Path)
			return
		}
	}

	accepted, err := h.DB.UnassignActivitiesFromTag(r.Context(), tagID, userID, req.ActivityIDs)
	if err != nil {
		slog.Error("unassign activities from tag failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to unassign activities", r.URL.Path)
		return
	}

	// Record removals only for IDs the DB layer actually accepted. Cross-user
	// IDs are dropped upstream and must never produce a removal record.
	// For system modifier tags, activity_tag_removals reconcile is handled by
	// skadia_resync_system_modifier_tags inside the helper tx; recording a
	// removal from the handler would be a redundant double-write.
	if isSystemNonModifierTag(tag) {
		for _, actID := range accepted {
			if err := h.DB.RecordTagRemoval(r.Context(), actID, tagID); err != nil {
				slog.Warn("record tag removal", "err", err, "activity", actID, "tag", tagID)
			}
		}
	}
	var postCommitErr error
	if isModifier {
		postCommitErr = h.reconcileActivitySnapshots(r.Context(), userID, accepted, beforeByID, deferActivityFileRefresh(r))
	} else if !deferActivityFileRefresh(r) {
		var refreshErrs []error
		for _, actID := range accepted {
			if err := h.refreshActivityFilePath(r.Context(), userID, actID, ""); err != nil {
				slog.Warn("unassign activities: refresh activity file path failed", "activity_id", actID, "error", err)
				refreshErrs = append(refreshErrs, fmt.Errorf("refresh file path for activity %s: %w", actID, err))
			}
		}
		postCommitErr = errors.Join(refreshErrs...)
	}
	if postCommitErr != nil {
		slog.Error("unassign activities: reconcile side effects failed", "tag_id", tagID, "error", postCommitErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "activities unassigned, but side-effect reconciliation failed", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func deferActivityFileRefresh(r *http.Request) bool {
	return strings.EqualFold(r.URL.Query().Get("defer_activity_file_refresh"), "true")
}

// GetTagActivities returns a list of activities that have the given tag.
func (h *Handler) GetTagActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	activities, err := h.DB.GetTagActivities(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("get tag activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get tag activities", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, activities)
}

// MergeTag merges a source tag into a target tag.
// POST /api/v1/tags/{id}/merge   body: { "source_tag_id": "uuid" }
// The tag identified by {id} survives; source_tag_id is deleted.
func (h *Handler) MergeTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	targetTagID := chi.URLParam(r, "id")

	var req struct {
		SourceTagID string `json:"source_tag_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.SourceTagID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source_tag_id is required", r.URL.Path)
		return
	}
	if req.SourceTagID == targetTagID {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source and target tag must differ", r.URL.Path)
		return
	}

	var (
		beforeByID  map[string]*model.Activity
		affectedIDs []string
	)
	targetTag, targetErr := h.DB.GetTagByID(r.Context(), targetTagID, userID)
	if targetErr != nil {
		slog.Error("merge tag: get target tag failed", "tag_id", targetTagID, "error", targetErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load target tag", r.URL.Path)
		return
	}
	if targetTag != nil && !tagOwnsHandlerRemovalReconcile(targetTag) {
		ids, listErr := h.DB.ListTagAffectedActivityIDs(r.Context(), userID, req.SourceTagID)
		if listErr != nil {
			slog.Error("merge tag: list affected activities failed", "source_tag_id", req.SourceTagID, "error", listErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load affected activities", r.URL.Path)
			return
		}
		if len(ids) > 0 {
			var snapErr error
			beforeByID, snapErr = h.snapshotActivities(r.Context(), userID, ids)
			if snapErr != nil {
				slog.Error("merge tag: snapshot affected activities failed", "source_tag_id", req.SourceTagID, "error", snapErr)
				httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load affected activities", r.URL.Path)
				return
			}
			for _, id := range ids {
				if beforeByID[id] != nil {
					affectedIDs = append(affectedIDs, id)
				}
			}
		}
	}

	tag, err := h.DB.MergeTag(r.Context(), targetTagID, req.SourceTagID, userID)
	if err != nil {
		errMsg := err.Error()
		if errMsg == "target tag not found" || errMsg == "source tag not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", errMsg, r.URL.Path)
			return
		}
		if errMsg == "source_is_system" || errMsg == "source_has_rule" {
			httputil.WriteJSON(w, http.StatusOK, map[string]any{
				"status": "conflict",
				"reason": errMsg,
			})
			return
		}
		slog.Error("merge tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to merge tags", r.URL.Path)
		return
	}
	if len(affectedIDs) > 0 {
		if recErr := h.reconcileActivitySnapshots(r.Context(), userID, affectedIDs, beforeByID, deferActivityFileRefresh(r)); recErr != nil {
			slog.Error("merge tag: reconcile affected activities failed", "tag_id", targetTagID, "error", recErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "tags merged, but side-effect reconciliation failed", r.URL.Path)
			return
		}
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(*tag))
}

func (h *Handler) snapshotActivities(ctx context.Context, userID string, ids []string) (map[string]*model.Activity, error) {
	snaps := make(map[string]*model.Activity, len(ids))
	for _, id := range ids {
		if _, seen := snaps[id]; seen {
			continue
		}
		a, err := h.DB.GetActivity(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("load activity %s before tag mutation: %w", id, err)
		}
		if a != nil && a.UserID == userID {
			snaps[id] = a
		}
	}
	return snaps, nil
}

func (h *Handler) reconcileActivitySnapshots(ctx context.Context, userID string, ids []string, beforeByID map[string]*model.Activity, skipFilePath bool) error {
	if len(ids) == 0 {
		return nil
	}
	syncBestEfforts := len(ids) > 1
	reconciler := h.activitySync()
	var errs []error
	for _, id := range ids {
		before := beforeByID[id]
		if before == nil {
			err := fmt.Errorf("missing before-snapshot for activity %s", id)
			slog.Warn("tag mutation: missing before-snapshot for accepted activity", "activity_id", id)
			errs = append(errs, err)
			continue
		}
		after, err := h.DB.GetActivity(ctx, id)
		if err != nil {
			slog.Warn("tag mutation: reload activity after tag change failed", "activity_id", id, "error", err)
			errs = append(errs, fmt.Errorf("reload activity %s after tag change: %w", id, err))
			continue
		}
		if after == nil || after.UserID != userID {
			slog.Warn("tag mutation: activity missing after tag change", "activity_id", id)
			errs = append(errs, fmt.Errorf("reload activity %s after tag change: %w", id, database.ErrNotFound))
			continue
		}
		if _, recErr := reconciler.ReconcileAfterChange(ctx, before, after, activitysync.ReconcileOptions{
			// Until modifier writes return locked snapshots, the same state on
			// both sides may conceal an intervening update by another writer.
			ForceGroupingRefresh: true,
			ForceSidecarRefresh:  true,
			ForceFilePathRefresh: true,
			SyncBestEfforts:      syncBestEfforts,
			SkipFilePath:         skipFilePath,
		}); recErr != nil {
			slog.Warn("tag mutation: reconcile activity side effects failed", "activity_id", id, "error", recErr)
			errs = append(errs, fmt.Errorf("reconcile activity %s: %w", id, recErr))
		}
	}
	return errors.Join(errs...)
}

// SyncTagLocation sets location_lat/location_lng on all activities linked to this tag,
// using the tag's own lat/lng coordinates. Only acts when the tag has a location set.
// POST /api/v1/tags/{id}/sync-location
func (h *Handler) SyncTagLocation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	// Load the tag to get its coordinates.
	tag, err := h.DB.GetTagByID(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("sync tag location: get tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}
	if tag.Lat == nil || tag.Lng == nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "tag has no location coordinates", r.URL.Path)
		return
	}

	// Fetch all activity IDs linked to this tag.
	activityIDs, err := h.DB.GetTagActivityIDs(r.Context(), tagID)
	if err != nil {
		slog.Error("sync tag location: get activity ids failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get tag activities", r.URL.Path)
		return
	}

	// Update location_lat/location_lng for each linked activity.
	lat := *tag.Lat
	lng := *tag.Lng
	updated := 0
	for _, actID := range activityIDs {
		_, err := h.DB.UpdateActivity(r.Context(), actID, userID, &model.ActivityUpdate{
			LocationLat: &lat,
			LocationLng: &lng,
		})
		if err != nil {
			slog.Warn("sync tag location: update activity failed", "activity_id", actID, "error", err)
			continue
		}
		updated++
	}

	tagIDForBackfill := tagID
	userIDForBackfill := userID
	activityIDsForMeta := activityIDs
	// recompute=true: location coordinates set/changed, re-calculate for all linked activities.
	// Both backfills and .meta refresh run in parallel with a 5-minute timeout.
	go func() {
		ctx2, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		g, gCtx := errgroup.WithContext(ctx2)
		g.Go(func() error {
			if err := h.backfillSunTimesForLocationTag(gCtx, userIDForBackfill, tagIDForBackfill, nil, true); err != nil {
				slog.Warn("sync tag location: sun times backfill failed", "tag_id", tagIDForBackfill, "error", err)
			}
			return nil
		})
		g.Go(func() error {
			if err := h.backfillWeatherForLocationTag(gCtx, userIDForBackfill, tagIDForBackfill, nil, true); err != nil {
				slog.Warn("sync tag location: weather backfill failed", "tag_id", tagIDForBackfill, "error", err)
			}
			return nil
		})
		g.Go(func() error {
			// Refresh .meta companions — location_lat/lng changed.
			for _, actID := range activityIDsForMeta {
				act, _ := h.DB.GetActivity(gCtx, actID)
				if act != nil && act.FileID != nil && *act.FileID != "" {
					sidecar.WriteMetaCompanion(gCtx, h.ShadowFS, h.DB, userIDForBackfill, actID, *act.FileID, nil, act)
				}
			}
			return nil
		})
		_ = g.Wait()
	}()

	httputil.WriteJSON(w, http.StatusOK, map[string]int{"updated_count": updated})
}

// GetTagZone returns the zone for a tag.
// GET /api/v1/tag-zones/{tagId}
func (h *Handler) GetTagZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "tagId")

	zone, err := h.DB.GetTagZone(r.Context(), tagID, userID)
	if err != nil {
		slog.Error("get tag zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get tag zone", r.URL.Path)
		return
	}
	if zone == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "no zone for tag", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, zone)
}

// UpsertTagZone creates or replaces the zone for a tag.
// PUT /api/v1/tag-zones/{tagId}
func (h *Handler) UpsertTagZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "tagId")

	req, ok := httputil.DecodeJSON[model.TagZone](w, r)
	if !ok {
		return
	}
	if req.ZoneType != "circle" && req.ZoneType != "polygon" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "zone_type must be 'circle' or 'polygon'", r.URL.Path)
		return
	}

	zone, err := h.DB.UpsertTagZone(r.Context(), tagID, userID, req)
	if err != nil {
		if err.Error() == "tag not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		if err.Error() == "circle zone requires center and radius_m" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		slog.Error("upsert tag zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to upsert tag zone", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, zone)
}

// DeleteTagZone removes the zone from a tag.
// DELETE /api/v1/tag-zones/{tagId}
func (h *Handler) DeleteTagZone(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "tagId")

	if err := h.DB.DeleteTagZone(r.Context(), tagID, userID); err != nil {
		if err.Error() == "tag zone not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag zone not found", r.URL.Path)
			return
		}
		slog.Error("delete tag zone failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete tag zone", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// DeleteOrphanTag removes an orphan tag name (not in tags table) from all activities.tags TEXT[].
// DELETE /api/v1/tags/orphan   body: {"name": "tagname"}
func (h *Handler) DeleteOrphanTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	if req.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}

	affected, err := h.DB.DeleteOrphanTag(r.Context(), userID, req.Name)
	if err != nil {
		slog.Error("delete orphan tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete orphan tag", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]int64{"affected": affected})
}

// SeedDefaultTags creates the default autotag definitions if they don't exist.
//
// Phase 4b.A.3: the system tags + automation rules (Rundtour, E-Bike, Pendeln,
// Indoor, virtuell, Frost, Nacht) are seeded by automation.EnsureSystemArtifacts
// — call ordered FIRST so the rule INSERTs can resolve their tag IDs.
// SeedSystemDefaults still handles weather tags + recommended rules + the
// migrate-existing step.
func (h *Handler) SeedDefaultTags(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	if err := automation.EnsureSystemArtifacts(r.Context(), h.DB, userID); err != nil {
		slog.Error("ensure system artifacts failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to seed system tags", r.URL.Path)
		return
	}

	if err := h.DB.SeedSystemDefaults(r.Context(), userID); err != nil {
		slog.Error("seed default tags failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to seed default tags", r.URL.Path)
		return
	}

	tags, err := h.DB.ListTags(r.Context(), userID)
	if err != nil {
		slog.Error("list tags after seed failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list tags", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, tagResponsesFromModels(tags))
}
