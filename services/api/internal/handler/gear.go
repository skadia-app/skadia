package handler

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	gearpkg "github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) ListGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Lookup-by-name: ?name= returns a single item or 409 on ambiguity.
	if name := r.URL.Query().Get("name"); name != "" {
		candidates, err := h.DB.FindGearByName(r.Context(), userID, name)
		if err != nil {
			slog.Error("find gear by name failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to find gear", r.URL.Path)
			return
		}
		if len(candidates) == 0 {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
			return
		}
		if len(candidates) > 1 {
			httputil.WriteMachineError(w, http.StatusConflict, "gear.name_ambiguous",
				"multiple gear items match the given name",
				map[string]any{"candidates": candidates})
			return
		}
		// Unique match — load full gear item.
		item, err := h.DB.GetGear(r.Context(), candidates[0].ID)
		if err != nil {
			slog.Error("get gear by name failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
			return
		}
		if item == nil || item.UserID != userID {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, item)
		return
	}

	status := r.URL.Query().Get("status")

	items, err := h.DB.ListGear(r.Context(), userID, status)
	if err != nil {
		slog.Error("list gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list gear", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, items)
}

func (h *Handler) CreateGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Idempotency-Key replay check.
	if checkIdempotencyKey(w, r, h, userID, "POST /gear") {
		return
	}

	create, ok := decodeJSONIdempotent[model.GearCreate](w, r, h, userID, "POST /gear")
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

	schema, ok := h.gearRequestSchema(w, r, userID)
	if !ok {
		return
	}
	gt, known := schema.GearTypeByKey(create.Type)
	if !known && !gearTypeLegacyAllowList[create.Type] {
		// Deterministic 4xx: store so replays return 400 without re-validating.
		errBody := httputil.MachineError{Error: "gear.unknown_gear_type", Message: "unknown gear type",
			Details: map[string]any{"type": create.Type}}
		storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusBadRequest, errBody)
		httputil.WriteMachineError(w, http.StatusBadRequest, errBody.Error, errBody.Message, errBody.Details)
		return
	}

	// Default scope from the gear-type schema when the caller omits it.
	// The DB column is free TEXT; API-layer defaulting ensures new rows are
	// pre-populated with a sensible scope without requiring the caller to know it.
	if create.Scope == "" {
		if known {
			create.Scope = gt.Scope
		}
	}

	// Scope validation (API layer only — DB column is free TEXT).
	if create.Scope != "" {
		if verr := gearpkg.ValidateScope(create.Scope); verr != nil {
			// Deterministic 4xx: store so replays return 400 without re-validating.
			errBody := httputil.MachineError{Error: verr.Code, Message: verr.Message,
				Details: map[string]any{"field": "scope", "reason": verr.Message}}
			storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusBadRequest, errBody)
			httputil.WriteMachineError(w, http.StatusBadRequest, errBody.Error, errBody.Message, errBody.Details)
			return
		}
	}

	// Attributes validation against schema.
	if verr := validateGearFields(schema, create.Type, create.Attributes); verr != nil {
		// Deterministic 4xx: store so replays return 400 without re-validating.
		errBody := httputil.MachineError{Error: verr.Code, Message: verr.Message,
			Details: map[string]any{"attribute": verr.Field, "reason": verr.Message}}
		storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusBadRequest, errBody)
		httputil.WriteMachineError(w, http.StatusBadRequest, errBody.Error, errBody.Message, errBody.Details)
		return
	}

	// Modifiers validation.
	if verr := gearpkg.ValidateModifiers(create.Modifiers); verr != nil {
		// Deterministic 4xx: store so replays return 400 without re-validating.
		errBody := httputil.MachineError{Error: verr.Code, Message: verr.Message,
			Details: map[string]any{"modifier": verr.Field, "reason": verr.Message}}
		storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusBadRequest, errBody)
		httputil.WriteMachineError(w, http.StatusBadRequest, errBody.Error, errBody.Message, errBody.Details)
		return
	}

	// Normalize applicable_sport_predicates (validates against sport taxonomy).
	// Three-state pointer semantics: prefer ApplicableSportPredicates, fall back
	// to DefaultSportPredicates. When both are nil (field absent or null — NOT
	// explicit []), compute defaults from the taxonomy projection so new gear
	// items are pre-populated with sensible sport bindings. Explicit [] (non-nil
	// pointer to empty slice) is respected as "user wants no sport filter".
	var rawPredicates []gearpkg.GearDefaultPredicate
	if create.ApplicableSportPredicates != nil {
		rawPredicates = *create.ApplicableSportPredicates
	} else if create.DefaultSportPredicates != nil {
		rawPredicates = *create.DefaultSportPredicates
	} else {
		computed, computeErr := gearpkg.ComputeApplicableSportPredicates(create.Type, create.Modifiers)
		if computeErr != nil {
			slog.Error("compute applicable sport predicates failed", "error", computeErr, "type", create.Type)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to compute sport predicates", r.URL.Path)
			return
		}
		rawPredicates = computed
	}
	predicates, ok := h.normalizeGearApplicablePredicatesIdempotent(w, r, userID, "POST /gear", rawPredicates)
	if !ok {
		return
	}
	create.ApplicableSportPredicates = &predicates
	create.DefaultSportPredicates = &predicates

	gear, err := h.DB.CreateGear(r.Context(), userID, &create)
	if errors.Is(err, database.ErrInvalidPurchaseDate) {
		errBody := invalidPurchaseDateBody()
		storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusUnprocessableEntity, errBody)
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, errBody.Error, errBody.Message, errBody.Details)
		return
	}
	if err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrParentComponentNotFound) {
			writeErrorIdempotent(w, r, h, userID, "POST /gear", http.StatusBadRequest, "Bad Request", "parent component not found")
			return
		}
		slog.Error("create gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create gear", r.URL.Path)
		return
	}

	storeIdempotencyResponse(r, h, userID, "POST /gear", http.StatusCreated, gear)
	httputil.WriteJSON(w, http.StatusCreated, gear)
}

func (h *Handler) GetGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	gear, err := h.DB.GetGear(r.Context(), id)
	if err != nil {
		slog.Error("get gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return
	}
	if gear == nil {
		primary, err := h.DB.MergedGearID(r.Context(), userID, id)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to resolve equipment", r.URL.Path)
			return
		}
		if primary != "" {
			httpcache.Set(w.Header(), httpcache.PrivateNoStore)
			http.Redirect(w, r, primary, http.StatusTemporaryRedirect)
			return
		}
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}
	if gear.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, gear)
}

func (h *Handler) UpdateGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before updating.
	existing, err := h.DB.GetGear(r.Context(), id)
	if err != nil {
		slog.Error("update gear: get gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return
	}
	if existing == nil || existing.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	update, ok := httputil.DecodeJSON[model.GearUpdate](w, r)
	if !ok {
		return
	}

	// Validate the new type when the caller is changing it.
	schema, ok := h.gearRequestSchema(w, r, userID)
	if !ok {
		return
	}
	if update.Type != nil {
		if _, known := schema.GearTypeByKey(*update.Type); !known && !gearTypeLegacyAllowList[*update.Type] {
			httputil.WriteMachineError(w, http.StatusBadRequest, "gear.unknown_gear_type",
				"unknown gear type",
				map[string]any{"type": *update.Type})
			return
		}
	}

	// Scope validation.
	if update.Scope != nil && *update.Scope != "" {
		if verr := gearpkg.ValidateScope(*update.Scope); verr != nil {
			httputil.WriteMachineError(w, http.StatusBadRequest, verr.Code, verr.Message,
				map[string]any{"field": "scope", "reason": verr.Message})
			return
		}
	}

	// Attributes validation — use updated type if present, else existing type.
	typeKey := existing.Type
	if update.Type != nil {
		typeKey = *update.Type
	}
	if update.Attributes != nil {
		if verr := validateGearFields(schema, typeKey, update.Attributes); verr != nil {
			httputil.WriteMachineError(w, http.StatusBadRequest, verr.Code, verr.Message,
				map[string]any{"attribute": verr.Field, "reason": verr.Message})
			return
		}
	} else if update.Type != nil && *update.Type != existing.Type {
		// Type is changing but no new attributes were provided: re-validate the
		// existing attributes against the new type so stale keys are rejected.
		if verr := validateGearFields(schema, typeKey, existing.Attributes); verr != nil {
			httputil.WriteMachineError(w, http.StatusUnprocessableEntity, verr.Code, verr.Message,
				map[string]any{"attribute": verr.Field, "reason": verr.Message})
			return
		}
	}

	// Modifiers validation.
	if update.Modifiers != nil {
		if verr := gearpkg.ValidateModifiers(update.Modifiers); verr != nil {
			httputil.WriteMachineError(w, http.StatusBadRequest, verr.Code, verr.Message,
				map[string]any{"modifier": verr.Field, "reason": verr.Message})
			return
		}
	}

	// Normalize applicable_sport_predicates.
	// Three-state pointer semantics: prefer ApplicableSportPredicates, fall back
	// to DefaultSportPredicates. A nil pointer means the field was not sent —
	// leave the DB column unchanged. A non-nil pointer to an empty slice
	// explicitly clears sport predicates.
	var rawPredicatesForNorm []gearpkg.GearDefaultPredicate
	updatePredicatesInHandler := false
	if update.ApplicableSportPredicates != nil {
		rawPredicatesForNorm = *update.ApplicableSportPredicates
		updatePredicatesInHandler = true
	} else if update.DefaultSportPredicates != nil {
		rawPredicatesForNorm = *update.DefaultSportPredicates
		updatePredicatesInHandler = true
	}
	if updatePredicatesInHandler {
		predicates, ok := normalizeGearApplicablePredicatesForRequest(w, r, rawPredicatesForNorm)
		if !ok {
			return
		}
		update.ApplicableSportPredicates = &predicates
		update.DefaultSportPredicates = &predicates
	}

	gear, err := h.DB.UpdateGear(r.Context(), id, &update)
	if errors.Is(err, database.ErrInvalidPurchaseDate) {
		writeInvalidPurchaseDate(w)
		return
	}
	if err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrParentComponentNotFound) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "parent component not found", r.URL.Path)
			return
		}
		if errors.Is(err, database.ErrComponentNotFound) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "components must belong to this gear", r.URL.Path)
			return
		}
		slog.Error("update gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update gear", r.URL.Path)
		return
	}
	if gear == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, gear)
}

func normalizeGearApplicablePredicatesForRequest(w http.ResponseWriter, r *http.Request, values []gearpkg.GearDefaultPredicate) ([]gearpkg.GearDefaultPredicate, bool) {
	predicates, err := gearpkg.NormalizeGearDefaultPredicates(values)
	if err != nil {
		httputil.WriteMachineError(w, http.StatusBadRequest, "gear.unknown_sport_predicate", err.Error(),
			map[string]any{"reason": err.Error()})
		return nil, false
	}
	return predicates, true
}

func (h *Handler) DeleteGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	h.deleteOwnedGear(w, r, userID, chi.URLParam(r, "id"))
}

// deleteOwnedGear also answers the rejection of proposed gear.
func (h *Handler) deleteOwnedGear(w http.ResponseWriter, r *http.Request, userID, id string) {
	files, err := h.DB.DeleteGear(r.Context(), userID, id)
	if err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrGearNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
			return
		}
		slog.Error("delete gear failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete gear", r.URL.Path)
		return
	}

	h.cleanupUnreferencedFiles(r.Context(), userID, files)
	w.WriteHeader(http.StatusNoContent)
}

// requireOwnedGear answers the request and returns false unless the gear
// exists and belongs to the user.
func (h *Handler) requireOwnedGear(w http.ResponseWriter, r *http.Request, userID, gearID string) bool {
	owned, err := h.DB.GearOwnedBy(r.Context(), gearID, userID)
	if err != nil {
		slog.Error("check gear owner failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return false
	}
	if !owned {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
	}
	return owned
}

func (h *Handler) UpdateGearStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership before updating status.
	if !h.requireOwnedGear(w, r, userID, id) {
		return
	}

	req, ok := httputil.DecodeJSON[struct {
		Status string `json:"status"`
	}](w, r)
	if !ok {
		return
	}
	if req.Status != "active" && req.Status != "stored" && req.Status != "retired" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "status must be active, stored, or retired", r.URL.Path)
		return
	}

	if err := h.DB.UpdateGearStatus(r.Context(), id, userID, req.Status); err != nil {
		if writeWorkshopConflict(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrGearNotFound) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
			return
		}
		slog.Error("update gear status failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update gear status", r.URL.Path)
		return
	}

	gear, err := h.DB.GetGear(r.Context(), id)
	if err != nil {
		slog.Error("get gear after status update failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get gear", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, gear)
}

// gearTypeLegacyAllowList contains gear type keys that are not in the current
// schema but exist in production data from before the schema was formalized.
// Legacy allow-list per Plan 2026-05-08 §10 (gear-rebuild on taxonomy) — backfill migration removes it.
var gearTypeLegacyAllowList = map[string]bool{
	"e_bike": true, // legacy electric bike type; maps to scope='bike' via migration backfill
}

func (h *Handler) gearRequestSchema(w http.ResponseWriter, r *http.Request, userID string) (gearpkg.GearSchema, bool) {
	schema, err := h.DB.GetEffectiveGearSchema(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load gear schema", r.URL.Path)
		return gearpkg.GearSchema{}, false
	}
	return schema, true
}

func validateGearFields(schema gearpkg.GearSchema, key string, fields map[string]any) *gearpkg.ValidationError {
	if gearTypeLegacyAllowList[key] {
		return gearpkg.ValidateAttributes(key, fields)
	}
	return (gearpkg.AccountCatalog{GearSchema: schema}).ValidateGearAttributes(key, fields)
}

func invalidPurchaseDateBody() httputil.MachineError {
	return httputil.MachineError{Error: "gear.invalid_purchase_date",
		Message: database.ErrInvalidPurchaseDate.Error(),
		Details: map[string]any{"field": "purchase_date"}}
}

func writeInvalidPurchaseDate(w http.ResponseWriter) {
	b := invalidPurchaseDateBody()
	httputil.WriteMachineError(w, http.StatusUnprocessableEntity, b.Error, b.Message, b.Details)
}
