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
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

type tagResponse struct {
	model.CountedTag
	DisplayKey     *string `json:"display_key,omitempty"`
	DescriptionKey *string `json:"description_key,omitempty"`
}

func tagResponseFromModel(tag model.CountedTag) tagResponse {
	resp := tagResponse{CountedTag: tag}
	if tag.SystemCode != nil && *tag.SystemCode != "" {
		if dispKey, descKey, ok := automation.SystemTagDisplayKeysByCode(*tag.SystemCode); ok {
			resp.DisplayKey = &dispKey
			resp.DescriptionKey = &descKey
		}
	}
	return resp
}

func tagResponsesFromModels(tags []model.CountedTag) []tagResponse {
	responses := make([]tagResponse, len(tags))
	for i := range tags {
		responses[i] = tagResponseFromModel(tags[i])
	}
	return responses
}

// writeTag answers with a tag that was read or written before, and the number of
// activities that have it.
func (h *Handler) writeTag(w http.ResponseWriter, r *http.Request, userID string, tag model.Tag) {
	counted, err := h.DB.WithActivityCounts(r.Context(), userID, []model.Tag{tag})
	if err != nil {
		slog.Error("count activities of tag failed", "tag_id", tag.ID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to count the activities of the tag", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, tagResponseFromModel(counted[0]))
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

	tag, err := h.DB.CreateTag(r.Context(), userID, req.Name, req.Color, req.TextColor, false, []byte(req.Conditions), []byte(req.ConditionGroups), req.ConditionsLogic, req.Description, req.Lat, req.Lng)
	if err != nil {
		if errors.Is(err, database.ErrTagNameConflict) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "a tag with this name already exists", r.URL.Path)
			return
		}
		slog.Error("create tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create tag", r.URL.Path)
		return
	}

	// No activity has a new tag yet. Without a query, nothing can fail after the
	// tag was saved: a second attempt would run into its own name.
	httputil.WriteJSON(w, http.StatusCreated, tagResponseFromModel(model.CountedTag{Tag: *tag}))
}

// UpdateTag updates an existing tag.
func (h *Handler) UpdateTag(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")

	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawFields); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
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
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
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
	if rawCond, ok := rawFields["conditions"]; ok {
		b := []byte(rawCond)
		condBytes = &b
	}

	var condGroupBytes *[]byte
	if rawCG, ok := rawFields["condition_groups"]; ok {
		b := []byte(rawCG)
		condGroupBytes = &b
	}

	// Legacy tags.conditions is inactive; never promote is_auto to true,
	// but clearing conditions explicitly with null resets is_auto to false
	// on custom tags. System tags remain locked in UpdateTagTx.
	var isAuto *bool
	if condBytes != nil && bytes.Equal(bytes.TrimSpace(*condBytes), []byte("null")) {
		v := false
		isAuto = &v
	}

	// Distinguish absent lat/lng from explicit "null" (clear) or numeric coordinates.
	var lat, lng *float64
	rawLat, hasLat := rawFields["lat"]
	rawLng, hasLng := rawFields["lng"]
	locationPresent := hasLat || hasLng
	if hasLat && !bytes.Equal(bytes.TrimSpace(rawLat), []byte("null")) {
		var f float64
		if err := json.Unmarshal(rawLat, &f); err == nil {
			lat = &f
		}
	}
	if hasLng && !bytes.Equal(bytes.TrimSpace(rawLng), []byte("null")) {
		var f float64
		if err := json.Unmarshal(rawLng, &f); err == nil {
			lng = &f
		}
	}

	// Enforce a strict JSON key allowlist on system tag updates: only
	// presentation fields (color, text_color, description) and an unchanged
	// non-null name are permitted. Any other key (including location, lat, lng,
	// category, conditions, is_system, is_auto, system_code) is rejected with
	// 409 Conflict.
	hasDisallowedSystemKey := false
	for key, rawVal := range rawFields {
		switch key {
		case "color", "text_color", "description":
		case "name":
			if bytes.Equal(bytes.TrimSpace(rawVal), []byte("null")) {
				hasDisallowedSystemKey = true
			}
		default:
			hasDisallowedSystemKey = true
		}
	}
	if hasDisallowedSystemKey {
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
		if existing.IsSystem {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "only color, text_color, and description can be updated on system tags", r.URL.Path)
			return
		}
	}

	tag, err := h.DB.UpdateTag(r.Context(), tagID, userID, req.Name, req.Color, req.TextColor, isAuto, condBytes, condGroupBytes, req.ConditionsLogic, req.Description, lat, lng, locationPresent)
	if err != nil {
		if errors.Is(err, database.ErrSystemTagNameImmutable) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "system tag names cannot be changed", r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrSystemTagFieldImmutable) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "only color, text_color, and description can be updated on system tags", r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrTagNameConflict) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "a tag with this name already exists", r.URL.Path)
			return
		}
		slog.Error("update tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update tag", r.URL.Path)
		return
	}
	if tag == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
		return
	}

	if locationPresent && lat != nil && lng != nil {
		h.startLocationBackfill(userID, tagID, nil, true, nil)
	}

	h.writeTag(w, r, userID, *tag)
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
		if errors.Is(err, database.ErrNotFound) || err.Error() == "tag not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrSystemTagProtected) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "system tags cannot be deleted", r.URL.Path)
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
		h.writeTag(w, r, userID, *updated)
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
				// Another cover can have the same thumbnail.
				DistinctUpload: true,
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

	h.writeTag(w, r, userID, *updated)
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

	h.writeTag(w, r, userID, *updated)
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

// GetTagDeleteImpact returns deletion impact counts (including automation rule
// references) for a user-owned tag.
// GET /api/v1/tags/{id}/delete-impact
func (h *Handler) GetTagDeleteImpact(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	tagID := chi.URLParam(r, "id")
	impact, err := h.DB.GetTagDeleteImpact(r.Context(), userID, tagID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		slog.Error("get tag delete impact failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to inspect tag impact", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, impact)
}

// GetTagMergePreview previews the impact and potential automation rule conflicts
// of merging source_tag_id into {id}.
// GET /api/v1/tags/{id}/merge-preview?source_tag_id=<uuid>
func (h *Handler) GetTagMergePreview(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	targetTagID := chi.URLParam(r, "id")
	sourceTagID := strings.TrimSpace(r.URL.Query().Get("source_tag_id"))
	if sourceTagID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source_tag_id is required", r.URL.Path)
		return
	}
	if sourceTagID == targetTagID {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source and target tag must differ", r.URL.Path)
		return
	}
	preview, err := h.DB.GetTagMergePreview(r.Context(), userID, targetTagID, sourceTagID)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "tag not found", r.URL.Path)
			return
		}
		slog.Error("get tag merge preview failed", "target_tag_id", targetTagID, "source_tag_id", sourceTagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to preview tag merge", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, preview)
}

func isSystemModifierTag(tag *model.Tag) bool {
	if tag == nil || !tag.IsSystem || tag.SystemCode == nil {
		return false
	}
	return database.IsSystemModifierCode(*tag.SystemCode)
}

func tagOwnsHandlerRemovalReconcile(tag *model.Tag) bool {
	return !isSystemModifierTag(tag)
}

func isSystemNonModifierTag(tag *model.Tag) bool {
	return tag != nil && tag.IsSystem && !isSystemModifierTag(tag)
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
	accepted, beforeByID, err := h.DB.ChangeTagAssignmentsWithSnapshots(r.Context(), tagID, userID, req.ActivityIDs, true)
	if err != nil {
		slog.Error("assign activities to tag failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to assign activities", r.URL.Path)
		return
	}

	var postCommitErr error
	if !isModifier {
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

	// Newly assigned locations only fill missing or unavailable sources.
	if len(accepted) > 0 {
		h.startLocationBackfill(userID, tagID, accepted, false, nil)
	}

	if postCommitErr != nil {
		slog.Error("assign activities: reconcile side effects failed", "tag_id", tagID, "error", postCommitErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "activities assigned, but side-effect reconciliation failed", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) startLocationBackfill(userID, tagID string, ids []string, recompute bool, metadata map[string]bool) {
	shutdown.Go("location-backfill:"+userID+":"+tagID+":"+uuid.NewString(), func(parent context.Context) {
		ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
		defer cancel()
		if err := h.runLocationBackfill(ctx, userID, tagID, ids, recompute, metadata); err != nil {
			slog.Warn("location backfill failed", "tag_id", tagID, "error", err)
		}
	})
}

// Query the union of light and weather candidates once. Repeat the predicate
// under the activity lock in case the recording or its linked tag changed.
const locationFrom = `
 FROM activities a
 JOIN activity_tags link ON link.activity_id=a.id
 JOIN tags t ON t.id=link.tag_id AND t.user_id=a.user_id
 LEFT JOIN activities p ON p.id=a.parent_id AND p.user_id=a.user_id
 WHERE a.user_id=$1 AND t.id=$2 AND NOT a.has_gps AND NOT a.is_virtual
   AND a.import_pending_hash IS NULL AND p.import_pending_hash IS NULL
   AND t.lat BETWEEN -90 AND 90 AND t.lng BETWEEN -180 AND 180
   AND (t.lat<>0 OR t.lng<>0) AND a.started_at IS NOT NULL`

const needsLocationLight = `(a.ended_at>=a.started_at AND
    ($3 OR a.sunrise_at IS NULL OR 'light'=ANY(a.rule_unavailable_sources)))`
const needsLocationWeather = `($3 OR 'weather'=ANY(a.rule_unavailable_sources) OR
    NOT EXISTS (SELECT FROM activity_weather aw WHERE aw.activity_id=a.id))`

func (h *Handler) runLocationBackfill(ctx context.Context, userID, tagID string, ids []string, recompute bool, metadata map[string]bool) error {
	rows, err := h.DB.Pool.Query(ctx, "SELECT a.id"+locationFrom+
		" AND ($3 OR a.id=ANY($4::uuid[])) AND ("+needsLocationLight+" OR "+needsLocationWeather+") ORDER BY a.id",
		userID, tagID, recompute, ids)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	// Sync-location also changes metadata on activities with their own GPS.
	pending := make(map[string]bool, len(candidates)+len(metadata))
	for _, id := range candidates {
		pending[id] = true
	}
	for id := range metadata {
		if !pending[id] {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	allRules, firstErr := h.DB.ListRules(ctx, userID)
	for _, id := range candidates {
		if err := ctx.Err(); err != nil {
			return errors.Join(firstErr, err)
		}
		if err := h.refreshLocationActivity(ctx, userID, tagID, id, recompute, metadata[id], allRules); err != nil {
			slog.Warn("location activity update failed", "activity_id", id, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (h *Handler) refreshLocationActivity(ctx context.Context, userID, tagID, id string, recompute, refreshMeta bool, allRules []model.AutomationRule) error {
	unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	var data model.ActivityData
	var light, weather bool
	var end *time.Time
	err = h.DB.Pool.QueryRow(ctx, "SELECT a.started_at, a.ended_at, t.lat, t.lng, COALESCE("+needsLocationLight+",false), "+needsLocationWeather+locationFrom+" AND a.id=$4",
		userID, tagID, recompute, id).Scan(&data.StartedAt, &end, &data.StartLat, &data.StartLng, &light, &weather)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var failures error
	updated := false
	refresh := func(source string, run func() error) {
		err := h.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, source)
		if err == nil {
			err = run()
		}
		if err == nil {
			err = h.DB.SetRuleSourcesUnavailable(ctx, userID, id, false, source)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", source, err))
			return
		}
		updated = true
	}
	if light && end != nil {
		data.EndedAt = *end
		data.EndLat, data.EndLng = data.StartLat, data.StartLng
		refresh("light", func() error {
			if err := enrichment.RefreshImportLight(ctx, h.DB, id, &data); err != nil {
				return err
			}
			if tz := enrichment.DetermineTimezone(data.StartLat, data.StartLng); tz != "" {
				return h.DB.SetActivityTimezone(ctx, userID, id, tz)
			}
			return nil
		})
	}
	if weather {
		refresh("weather", func() error {
			return enrichment.RefreshBackfillWeather(ctx, h.DB, userID, id, &data, h.Stage1Deps)
		})
	}
	if !updated {
		if !refreshMeta {
			return failures
		}
		allRules = nil
	}
	_, err = h.applyRulesAndReconcile(ctx, id, userID, allRules, automation.Backfill,
		automation.ApplyOptions{}, activitysync.ReconcileOptions{SyncBestEfforts: true, ForceSidecarRefresh: true})
	return errors.Join(failures, err)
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
	accepted, beforeByID, err := h.DB.ChangeTagAssignmentsWithSnapshots(r.Context(), tagID, userID, req.ActivityIDs, false)
	if err != nil {
		slog.Error("unassign activities from tag failed", "tag_id", tagID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to unassign activities", r.URL.Path)
		return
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

	res, err := h.DB.MergeTagWithResult(r.Context(), targetTagID, req.SourceTagID, userID)
	if err != nil {
		errMsg := err.Error()
		if errMsg == "target tag not found" || errMsg == "source tag not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", errMsg, r.URL.Path)
			return
		}
		if conflictErr, ok := errors.AsType[*database.TagMergeConflictError](err); ok {
			payload := map[string]any{
				"status": "conflict",
				"reason": conflictErr.Reason,
			}
			if len(conflictErr.ConflictingRules) > 0 {
				payload["conflicting_rules"] = conflictErr.ConflictingRules
			}
			httputil.WriteJSON(w, http.StatusOK, payload)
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
	if len(res.AffectedIDs) > 0 {
		if recErr := h.reconcileActivitySnapshots(r.Context(), userID, res.AffectedIDs, res.BeforeSnapshots, deferActivityFileRefresh(r)); recErr != nil {
			slog.Error("merge tag: reconcile affected activities failed", "tag_id", targetTagID, "error", recErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "tags merged, but side-effect reconciliation failed", r.URL.Path)
			return
		}
	}

	h.writeTag(w, r, userID, *res.Tag)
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
			before = beforeByID[strings.ToLower(id)]
		}
		if before == nil {
			err := fmt.Errorf("missing before-snapshot for activity %s", id)
			slog.Warn("reconcile activities: missing before-snapshot for accepted activity", "activity_id", id)
			errs = append(errs, err)
			continue
		}
		after, err := h.DB.GetActivity(ctx, id)
		if err != nil {
			slog.Warn("reconcile activities: reload activity after the change failed", "activity_id", id, "error", err)
			errs = append(errs, fmt.Errorf("reload activity %s after the change: %w", id, err))
			continue
		}
		if after == nil {
			// Deleted since the change: nothing left to bring in line.
			slog.Info("reconcile activities: activity deleted after the change", "activity_id", id)
			continue
		}
		if after.UserID != userID {
			slog.Warn("reconcile activities: activity missing after the change", "activity_id", id)
			errs = append(errs, fmt.Errorf("reload activity %s after the change: %w", id, database.ErrNotFound))
			continue
		}
		if _, recErr := reconciler.ReconcileAfterChange(ctx, before, after, activitysync.ReconcileOptions{
			SyncBestEfforts: syncBestEfforts,
			SkipFilePath:    skipFilePath,
		}); recErr != nil {
			slog.Warn("reconcile activities: reconcile activity side effects failed", "activity_id", id, "error", recErr)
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
	updated := make(map[string]bool, len(activityIDs))
	for _, actID := range activityIDs {
		_, err := h.DB.UpdateActivity(r.Context(), actID, userID, &model.ActivityUpdate{
			LocationLat: &lat,
			LocationLng: &lng,
		})
		if err != nil {
			slog.Warn("sync tag location: update activity failed", "activity_id", actID, "error", err)
			continue
		}
		updated[actID] = true
	}

	h.startLocationBackfill(userID, tagID, nil, true, updated)

	httputil.WriteJSON(w, http.StatusOK, map[string]int{"updated_count": len(updated)})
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
	if errors.Is(err, database.ErrTagNameConflict) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "tag is no longer orphaned", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("delete orphan tag failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete orphan tag", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]int64{"affected": affected})
}

// SeedDefaultTags creates the default autotag definitions if they don't exist.
// It answers like ListTags, so a client can tell by the list whether anything changed.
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
