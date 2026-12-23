package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetGearDuplicateCandidates godoc
// GET /api/v1/gear/duplicate-candidates
func (h *Handler) GetGearDuplicateCandidates(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	pairs, err := h.DB.FindGearDuplicates(r.Context(), userID)
	if err != nil {
		slog.Error("find gear duplicates", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, pairs)
}

// ListDistinctGear godoc
// GET /api/v1/gear/distinct-pairs
// Lists the pairs of equipment the user keeps apart, latest first.
func (h *Handler) ListDistinctGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	pairs, err := h.DB.ListDistinctGear(r.Context(), userID)
	if err != nil {
		writeGearPairError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, pairs)
}

// KeepGearDistinct godoc
// PUT /api/v1/gear/{id}/distinct-from/{otherId}
// Records that both items are different; the order does not matter.
func (h *Handler) KeepGearDistinct(w http.ResponseWriter, r *http.Request) {
	h.setGearDistinct(w, r, true)
}

// AllowGearDuplicate godoc
// DELETE /api/v1/gear/{id}/distinct-from/{otherId}
// Withdraws that decision, so the pair may be suggested again.
func (h *Handler) AllowGearDuplicate(w http.ResponseWriter, r *http.Request) {
	h.setGearDistinct(w, r, false)
}

func (h *Handler) setGearDistinct(w http.ResponseWriter, r *http.Request, distinct bool) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	a, errA := parseGearID(chi.URLParam(r, "id"))
	b, errB := parseGearID(chi.URLParam(r, "otherId"))
	if errA != nil || errB != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid gear id", r.URL.Path)
		return
	}
	if err := h.DB.SetGearDistinct(r.Context(), userID, a.String(), b.String(), distinct); err != nil {
		writeGearPairError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PreviewGearMerge godoc
// POST /api/v1/gear/{id}/merge/preview
// Body: {"merge_from_id": "uuid"}
// Computes what merging that item into {id} does and changes nothing. The
// digest confirms exactly these consequences; it is missing while conflicts
// (reasons as in database.GearMergeConflict) block the merge.
func (h *Handler) PreviewGearMerge(w http.ResponseWriter, r *http.Request) {
	userID, req, ok := gearMergeRequest(w, r)
	if !ok {
		return
	}
	preview, err := h.DB.PreviewGearMerge(r.Context(), userID, req.primary, req.MergeFromID)
	if err != nil {
		writeGearPairError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, preview)
}

// MergeGear godoc
// POST /api/v1/gear/{id}/merge
// Body: {"merge_from_id": "uuid", "digest": "digest of the preview"}
// Responds 409 with code gear_merge_<reason> when the items cannot be merged
// without a decision (see database.GearMergeConflict); gear_merge_changed
// means the consequences are no longer those of the confirmed preview. For
// gear_merge_rules the problem lists the rules to edit first in
// conflicting_rules. A merge lists the rules whose confirmed delivery it
// revoked in revoked_delivery_rules.
func (h *Handler) MergeGear(w http.ResponseWriter, r *http.Request) {
	userID, req, ok := gearMergeRequest(w, r)
	if !ok {
		return
	}
	if req.Digest == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "digest of the merge preview required", r.URL.Path)
		return
	}
	result, err := h.DB.MergeGear(r.Context(), userID, req.primary, req.MergeFromID, req.Digest)
	if err != nil {
		writeGearPairError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":                 "merged",
		"primary_id":             req.primary,
		"revoked_delivery_rules": result.RevokedDeliveryRules,
	})
}

type gearMergeInput struct {
	primary     string
	MergeFromID string `json:"merge_from_id"`
	Digest      string `json:"digest"`
}

func gearMergeRequest(w http.ResponseWriter, r *http.Request) (userID string, req gearMergeInput, ok bool) {
	if userID, ok = httputil.RequireUserID(w, r); !ok {
		return "", req, false
	}
	reject := func(detail string) (string, gearMergeInput, bool) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", detail, r.URL.Path)
		return "", gearMergeInput{}, false
	}
	primary, err := parseGearID(chi.URLParam(r, "id"))
	if err != nil {
		return reject("invalid gear id")
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return reject("invalid JSON body")
	}
	if req.MergeFromID == "" {
		return reject("merge_from_id required")
	}
	secondary, err := parseGearID(req.MergeFromID)
	if err != nil {
		return reject("invalid merge_from_id")
	}
	req.primary, req.MergeFromID = primary.String(), secondary.String()
	return userID, req, true
}

// writeGearPairError answers a failed request about two pieces of equipment.
func writeGearPairError(w http.ResponseWriter, r *http.Request, err error) {
	if writeWorkshopConflict(w, r, err) {
		return
	}
	if conflict, ok := errors.AsType[*database.GearMergeConflict](err); ok {
		writeGearMergeConflict(w, conflict, r.URL.Path)
		return
	}
	switch {
	case errors.Is(err, database.ErrGearMergeSelf):
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "two different items are required", r.URL.Path)
	case errors.Is(err, database.ErrGearNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
	default:
		slog.Error("compare or merge gear", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "request failed", r.URL.Path)
	}
}

// gearMergeProblem is a problem+json body with the rules that block a merge.
type gearMergeProblem struct {
	model.ProblemDetail
	ConflictingRules []database.GearMergeRuleRef `json:"conflicting_rules,omitempty"`
}

func writeGearMergeConflict(w http.ResponseWriter, conflict *database.GearMergeConflict, instance string) {
	code := "gear_merge_" + conflict.Reason
	problem := gearMergeProblem{
		Type:             "https://skadia.io/errors/" + code,
		Title:            "Conflict",
		Status:           http.StatusConflict,
		Detail:           "the items cannot be merged automatically: " + conflict.Reason,
		Code:             code,
		Instance:         instance,
		ConflictingRules: conflict.Rules,
	}
	httputil.WriteProblemBody(w, http.StatusConflict, problem)
}

// Preserve the accepted UUID formats: Parse alone ignores the outer bytes of
// a 38-byte value, whereas bracketed gear IDs require actual braces.
func parseGearID(id string) (uuid.UUID, error) {
	if len(id) == 38 && (id[0] != '{' || id[37] != '}') {
		return uuid.Nil, errors.New("invalid gear ID")
	}
	return uuid.Parse(id)
}
