package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gearcompat"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) CreateComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")

	// Verify gear exists and belongs to the user
	gear, err := h.DB.GetGear(r.Context(), gearID)
	if err != nil {
		slog.Error("get gear for component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return
	}
	if gear == nil || gear.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	create, ok := httputil.DecodeJSON[model.GearComponentCreate](w, r)
	if !ok {
		return
	}
	if create.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if create.Type == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "type is required", r.URL.Path)
		return
	}

	component, err := h.DB.CreateComponent(r.Context(), gearID, &create)
	if err != nil {
		if errors.Is(err, database.ErrParentComponentNotFound) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "parent component not found", r.URL.Path)
			return
		}
		slog.Error("create component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create component", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, component)
}

func (h *Handler) UpdateComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), id, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	type updateComponentReq struct {
		Name              *string  `json:"name,omitempty"`
		Type              *string  `json:"type,omitempty"`
		Brand             *string  `json:"brand,omitempty"`
		Model             *string  `json:"model,omitempty"`
		Notes             *string  `json:"notes,omitempty"`
		IsRetired         *bool    `json:"is_retired,omitempty"`
		PurchasePrice     *float64 `json:"purchase_price,omitempty"`
		PurchaseDate      *string  `json:"purchase_date,omitempty"`
		SerialNumber      *string  `json:"serial_number,omitempty"`
		WeightG           *int     `json:"weight_g,omitempty"`
		PresetGearTypeKey *string  `json:"preset_gear_type_key,omitempty"`
	}
	req, ok := httputil.DecodeJSON[updateComponentReq](w, r)
	if !ok {
		return
	}

	component, err := h.DB.UpdateComponent(r.Context(), id, req.Name, req.Type, req.Brand, req.Model, req.Notes, req.IsRetired, req.PurchasePrice, req.PurchaseDate, req.SerialNumber, req.WeightG, req.PresetGearTypeKey)
	if err != nil {
		slog.Error("update component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update component", r.URL.Path)
		return
	}
	if component == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, component)
}

func (h *Handler) DeleteComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), id, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	// Clean up ShadowFS files for component documents before DB delete.
	docs, docsErr := h.DB.ListComponentDocuments(r.Context(), id)
	if docsErr == nil {
		for _, doc := range docs {
			if doc.FileID != nil && *doc.FileID != "" && h.ShadowFS != nil {
				if delErr := h.ShadowFS.Delete(r.Context(), userID, *doc.FileID); delErr != nil {
					slog.Warn("delete component: shadowfs delete document failed",
						"component_id", id, "doc_id", doc.ID, "file_id", *doc.FileID, "error", delErr)
				}
			}
		}
	}

	if err := h.DB.DeleteComponent(r.Context(), id); err != nil {
		if errors.Is(err, database.ErrComponentNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
			return
		}
		slog.Error("delete component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete component", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) RemoveComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), id, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}
	if err := h.DB.RemoveComponent(r.Context(), id); err != nil {
		if errors.Is(err, database.ErrComponentNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
			return
		}
		slog.Error("remove component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to remove component", r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) UpdateComponentStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), id, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}
	req, ok := httputil.DecodeJSON[struct {
		Status string `json:"status"`
	}](w, r)
	if !ok {
		return
	}
	if err := h.DB.UpdateComponentStatus(r.Context(), id, userID, req.Status); err != nil {
		if errors.Is(err, database.ErrComponentNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) TransferComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	req, ok := httputil.DecodeJSON[struct {
		ToGearID string `json:"to_gear_id"`
	}](w, r)
	if !ok {
		return
	}
	if req.ToGearID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "to_gear_id is required", r.URL.Path)
		return
	}
	if err := h.DB.VerifyGearOwnership(r.Context(), req.ToGearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "target gear not found", r.URL.Path)
		return
	}

	eligibility, err := h.DB.GetComponentTransferEligibilityOwnerVerified(r.Context(), componentID, req.ToGearID)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component or target gear not found", r.URL.Path)
		return
	}
	schema, err := h.DB.GetEffectiveGearSchema(r.Context(), userID)
	if err != nil {
		slog.Error("load gear schema for component transfer failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load gear schema", r.URL.Path)
		return
	}
	// preset_gear_type_key check is implicit via gearcompat.CanTransferComponent:
	// when the component has a preset, the target must match that preset or a
	// descendant of it; otherwise the type/source-type fallback applies.
	if !gearcompat.CanTransferComponent(eligibility.Component, eligibility.TargetGear, schema) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			"component is not compatible with target gear type", r.URL.Path)
		return
	}

	fromGearID := eligibility.FromGearID

	if err := h.DB.TransferComponent(r.Context(), componentID, fromGearID, req.ToGearID); err != nil {
		slog.Error("transfer component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to transfer component", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) GetComponentHistory(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	history, err := h.DB.GetComponentHistoryOwnerVerified(r.Context(), componentID)
	if err != nil {
		slog.Error("get component history failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get component history", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, history)
}

func (h *Handler) ListComponentPresets(w http.ResponseWriter, r *http.Request) {
	_, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	gearType := r.URL.Query().Get("gear_type")

	presets, err := h.DB.ListComponentPresets(r.Context(), "")
	if err != nil {
		slog.Error("list component presets failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list component presets", r.URL.Path)
		return
	}

	presets = filterComponentPresetsForGearType(presets, gearType)
	httputil.WriteJSON(w, http.StatusOK, presets)
}

func filterComponentPresetsForGearType(presets []model.ComponentTypePreset, gearType string) []model.ComponentTypePreset {
	componentLabels := make(map[string]struct{}, len(gearpkg.Schema.ComponentTypes))
	for _, ct := range gearpkg.Schema.ComponentTypes {
		componentLabels[strings.ToLower(ct.LabelDE)] = struct{}{}
	}

	targetScope := ""
	if gearType != "" {
		for _, gt := range gearpkg.Schema.GearTypes {
			if gt.Key == gearType {
				targetScope = gt.Scope
				break
			}
		}
	}

	gearLabels := make(map[string]struct{})
	for _, gt := range gearpkg.Schema.GearTypes {
		if targetScope != "" && gt.Scope != targetScope {
			continue
		}
		gearLabels[strings.ToLower(gt.LabelDE)] = struct{}{}
	}

	out := make([]model.ComponentTypePreset, 0, len(presets))
	for _, preset := range presets {
		if gearType != "" && preset.GearType != nil && *preset.GearType != "" &&
			!gearpkg.Schema.GearTypeAppliesToTarget(*preset.GearType, gearType) {
			continue
		}

		nameKey := strings.ToLower(preset.Name)
		_, isGearTypeLabel := gearLabels[nameKey]
		_, isComponentLabel := componentLabels[nameKey]
		if isGearTypeLabel && !isComponentLabel {
			continue
		}

		out = append(out, preset)
	}
	return out
}

// --- Component swap endpoint ---

// swapComponentRequest is the request body for the component swap endpoint.
type swapComponentRequest struct {
	SlotKey                       string                     `json:"slot_key"`
	NewComponentPayload           *model.GearComponentCreate `json:"new_component_payload,omitempty"`
	ExistingComponentLookupByName string                     `json:"existing_component_lookup_by_name,omitempty"`
	SwapDate                      *string                    `json:"swap_date,omitempty"`
	SwapReason                    *string                    `json:"swap_reason,omitempty"`
}

// SwapComponent atomically retires an existing component and assigns a new one,
// recording a swap event in gear_component_swap_events.
func (h *Handler) SwapComponent(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")

	// Ownership check BEFORE idempotency write to prevent leaking idempotency
	// state when the caller doesn't own the gear.
	existing, err := h.DB.GetGear(r.Context(), gearID)
	if err != nil {
		slog.Error("swap component: get gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return
	}
	if existing == nil || existing.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	// Idempotency-Key check (ownership verified above).
	swapRoute := "POST /gear/" + gearID + "/components/swap"
	if replayed, done := checkIdempotencyKey(w, r, h, userID, swapRoute); done {
		if replayed {
			return
		}
	}

	req, ok := decodeJSONIdempotent[swapComponentRequest](w, r, h, userID, swapRoute)
	if !ok {
		return
	}
	if req.SlotKey == "" {
		writeErrorIdempotent(w, r, h, userID, swapRoute, http.StatusBadRequest, "Bad Request", "slot_key is required")
		return
	}
	if req.NewComponentPayload == nil {
		writeErrorIdempotent(w, r, h, userID, swapRoute, http.StatusBadRequest, "Bad Request", "new_component_payload is required")
		return
	}
	if req.NewComponentPayload.Name == "" {
		writeErrorIdempotent(w, r, h, userID, swapRoute, http.StatusBadRequest, "Bad Request", "new_component_payload.name is required")
		return
	}

	// Look up old component by name if requested.
	var oldComponentID *string
	if req.ExistingComponentLookupByName != "" {
		comps, err := h.DB.FindComponentsByName(r.Context(), gearID, req.ExistingComponentLookupByName)
		if err != nil {
			slog.Error("swap component: find old component failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to find component", r.URL.Path)
			return
		}
		if len(comps) == 0 {
			httputil.WriteMachineError(w, http.StatusNotFound, "gear.component_not_found",
				"no component found with that name",
				map[string]any{"name": req.ExistingComponentLookupByName})
			return
		}
		if len(comps) > 1 {
			httputil.WriteMachineError(w, http.StatusConflict, "gear.name_ambiguous",
				"multiple components match the given name",
				map[string]any{"candidates": comps})
			return
		}
		oldComponentID = &comps[0].ID
	}

	result, err := h.DB.SwapGearComponent(r.Context(), userID, gearID, req.SlotKey,
		oldComponentID, req.NewComponentPayload, req.SwapDate, req.SwapReason)
	if err != nil {
		if errors.Is(err, database.ErrParentComponentNotFound) {
			writeErrorIdempotent(w, r, h, userID, swapRoute, http.StatusBadRequest, "Bad Request", "parent component not found")
			return
		}
		slog.Error("swap component failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to swap component", r.URL.Path)
		return
	}

	storeIdempotencyResponse(r, h, userID, swapRoute, http.StatusCreated, result)
	httputil.WriteJSON(w, http.StatusCreated, result)
}
