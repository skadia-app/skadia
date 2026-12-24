package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetMapLayers — public (any authenticated user).
// Returns only enabled layers so users never see disabled URLs.
// Returns { layers: [...], system_visibility: { key: {...}, ... } }.
func (h *Handler) GetMapLayers(w http.ResponseWriter, r *http.Request) {
	h.getMapLayersInternal(w, r, false)
}

// GetAdminMapLayers — admin only.
// Returns ALL layers including disabled ones for management purposes.
// Returns { layers: [...], system_visibility: { key: {...}, ... } }.
func (h *Handler) GetAdminMapLayers(w http.ResponseWriter, r *http.Request) {
	h.getMapLayersInternal(w, r, true)
}

func (h *Handler) getMapLayersInternal(w http.ResponseWriter, r *http.Request, includeDisabled bool) {
	layers, err := h.DB.ListMapLayers(r.Context(), includeDisabled)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	for i := range layers {
		if includeDisabled {
			h.prepareMapLayerForAdmin(&layers[i])
		} else {
			h.prepareMapLayerForUsers(&layers[i])
		}
	}
	vis, err := h.DB.ListSystemLayerVisibility(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
		return
	}
	visMap := make(map[string]model.SystemLayerVisibility, len(vis))
	for _, v := range vis {
		visMap[v.LayerKey] = v
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"layers":            layers,
		"system_visibility": visMap,
	})
}

// CreateMapLayer — admin only.
// Sets the layer from the request body, checks it and inserts it. The server
// controls all fields the body does not set here.
func (h *Handler) CreateMapLayer(w http.ResponseWriter, r *http.Request) {
	body, ok := h.decodeMapLayerBody(w, r, model.InstanceMapLayer, "")
	if !ok {
		return
	}
	// Not is_system: that marks the layers Skadia ships, which keep their address
	// and cannot be deleted.
	var m model.MapLayer
	if raw, present := body["key"]; present && raw != nil {
		if m.Key, ok = raw.(string); !ok {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
			return
		}
		if reservedMapLayerKey(m.Key) {
			httputil.WriteJSON(w, http.StatusUnprocessableEntity,
				mapLayerErrBody("reserved_key", "keys starting with 'user-' are reserved for the layers of users"))
			return
		}
	}
	err := applyRequiredCapability(&m, body)
	if err == nil {
		m.MapLayerFields, err = model.NewMapLayerFields(model.InstanceMapLayer, body, h.newLayerAddress(r.Context(), model.InstanceMapLayer))
	}
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	// Auto-generate a key from the name when the client omits it. Slugify to
	// lowercase ASCII tokens joined by hyphens, capped at 32 runes. On a
	// unique-key collision retry with "-2" … "-10" before giving up.
	if m.Key == "" {
		m.Key = slugifyName(m.Name)
	}
	base := m.Key
	err = h.DB.InsertMapLayer(r.Context(), &m)
	for suffix := 2; suffix <= 10 && errors.Is(err, database.ErrDuplicateName); suffix++ {
		m.Key = fmt.Sprintf("%s-%d", base, suffix)
		err = h.DB.InsertMapLayer(r.Context(), &m)
	}
	switch {
	case errors.Is(err, database.ErrDuplicateName):
		httputil.WriteJSON(w, http.StatusConflict, mapLayerErrBody("key_collision", "could not generate a unique key; supply an explicit key"))
	case err != nil:
		writeMapLayerSaveError(w, r, err)
	default:
		h.prepareMapLayerForAdmin(&m)
		httputil.WriteJSON(w, http.StatusCreated, m)
	}
}

// PatchMapLayer — admin only. Honors X-If-Match-Updated-At for concurrent-edit detection.
// For url_template / style_url / proxy_through_backend / auth_header /
// auth_secret changes the header is REQUIRED (428 otherwise).
func (h *Handler) PatchMapLayer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid id", r.URL.Path)
		return
	}
	body, ok := h.decodeMapLayerBody(w, r, model.InstanceMapLayer, "")
	if !ok {
		return
	}
	// Silently drop identity fields that must never change. The frontend replays
	// the full object on edit, so these may arrive in the payload without intent.
	// Dropping them (rather than 422-ing) prevents spurious "field_immutable"
	// errors when an admin edits only min_zoom on an existing system layer.
	delete(body, "key")
	delete(body, "source_kind")
	if !requireKnownMapLayerFields(w, body, func(field string) bool {
		return field == "requires_capability" || field != "role" && model.IsMapLayerField(field)
	}) {
		return
	}

	// Custom header — see plan §Concurrent Edit. RFC 7232 If-Match requires ETag semantics
	// that intermediaries can reformat; an unquoted RFC3339Nano timestamp is unambiguous here.
	var ifMatch *time.Time
	if hv := r.Header.Get("X-If-Match-Updated-At"); hv != "" {
		t, err := time.Parse(time.RFC3339Nano, hv)
		if err != nil {
			httputil.WriteJSON(w, http.StatusBadRequest,
				mapLayerErrBody("bad_if_match", "X-If-Match-Updated-At must be RFC3339Nano"))
			return
		}
		ifMatch = &t
	}

	patch, err := model.PrepareMapLayerPatch(model.InstanceMapLayer, body, func() (model.MapLayerFields, error) {
		stored, err := h.DB.GetMapLayer(r.Context(), id)
		return stored.MapLayerFields, err
	}, h.newLayerAddress(r.Context(), model.InstanceMapLayer))
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	// Changes of the server a layer loads from and of its key require the header so two admins
	// don't clobber each other.
	if patch.ChangesAddress() && ifMatch == nil {
		httputil.WriteJSON(w, http.StatusPreconditionRequired,
			mapLayerErrBody("if_match_required", "PATCH on url_template, style_url, proxy_through_backend, auth_header or auth_secret requires X-If-Match-Updated-At header"))
		return
	}
	err = h.DB.UpdateMapLayer(r.Context(), id, ifMatch, func(m *model.MapLayer) error {
		if err := applyRequiredCapability(m, body); err != nil {
			return err
		}
		return patch.Apply(&m.MapLayerFields)
	})
	if err != nil {
		writeMapLayerSaveError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteMapLayer — admin only.
func (h *Handler) DeleteMapLayer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid id", r.URL.Path)
		return
	}
	delErr := h.DB.DeleteMapLayer(r.Context(), id)
	switch {
	case errors.Is(delErr, database.ErrNotFound):
		httputil.WriteJSON(w, http.StatusNotFound, mapLayerErrBody("not_found", "map layer not found"))
	case errors.Is(delErr, database.ErrSystemLayerImmutable):
		httputil.WriteJSON(w, http.StatusConflict,
			mapLayerErrBody("system_layer_immutable", "layers shipped with Skadia cannot be deleted; toggle 'enabled' instead"))
	case delErr != nil:
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "database error", r.URL.Path)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// BulkSortMapLayers — admin only. Body: [{id, sort_order}, ...].
func (h *Handler) BulkSortMapLayers(w http.ResponseWriter, r *http.Request) {
	bulkSortLayers(w, r, "one or more layer IDs not found", h.DB.BulkSortMapLayers)
}

// ─── helpers ─────────────────────────────────────────────────────────────────

// prepareMapLayerForAdmin completes a layer of the instance for an answer to an
// administrator.
func (h *Handler) prepareMapLayerForAdmin(layer *model.MapLayer) {
	layer.TileVersion = h.mapLayerTileVersion(model.InstanceMapLayer, layer.ID, &layer.MapLayerFields)
}

// prepareMapLayerForUsers completes a layer of the instance for an answer to any
// user. One that is loaded through the Skadia server loses its address, which may
// name an internal server, and the name of its header.
func (h *Handler) prepareMapLayerForUsers(layer *model.MapLayer) {
	h.prepareMapLayerForAdmin(layer) // first: the version depends on the address
	if layer.ProxyThroughBackend {
		layer.URLTemplate, layer.AuthHeader = nil, nil
	}
}

// bulkSortLayers answers a request to reorder layers of the instance or of a
// user. sort runs in a SERIALIZABLE transaction, so it is tried up to 3 times
// when it fails because of a concurrent one (SQLSTATE 40001).
func bulkSortLayers(w http.ResponseWriter, r *http.Request, notFoundMsg string, sort func(context.Context, []database.SortItem) error) {
	items, ok := httputil.DecodeJSON[[]database.SortItem](w, r)
	if !ok {
		return
	}
	if len(items) == 0 {
		httputil.WriteJSON(w, http.StatusUnprocessableEntity,
			mapLayerErrBody("items_required", "at least one item is required"))
		return
	}
	var lastErr error
	for range 3 {
		// Honor client cancellation: if the context is already done, stop
		// retrying so we don't return serialization_retry_exhausted on a
		// request the caller has abandoned.
		if r.Context().Err() != nil {
			return
		}
		err := sort(r.Context(), items)
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if errors.Is(err, database.ErrBulkSortItemNotFound) {
			httputil.WriteJSON(w, http.StatusUnprocessableEntity, mapLayerErrBody("item_not_found", notFoundMsg))
			return
		}
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != "40001" {
			httputil.HandleDBErr(w, r, err, "map layer not found")
			return
		}
		lastErr = err
		// Jittered backoff: 0–19 ms between retries to spread concurrent conflicts.
		time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
	}
	slog.Warn("sorting map layers failed after retries", "error", lastErr, "path", r.URL.Path)
	httputil.WriteJSON(w, http.StatusConflict,
		mapLayerErrBody("serialization_retry_exhausted", "the layers are being changed by other requests; try again"))
}

// newLayerAddress returns the check for a new or changed address of a layer.
func (h *Handler) newLayerAddress(ctx context.Context, scope model.MapLayerScope) model.NewLayerAddress {
	address := model.NewLayerAddress{Context: ctx}
	if h.MapProxy != nil {
		address.ProxyTarget = h.MapProxy.TargetCheck(scope)
	}
	return address
}

func mapLayerErrBody(code, msg string) map[string]any {
	return map[string]any{"error": code, "message": msg}
}

// mapLayerBodyLimit caps create and PATCH bodies (a layer is a few hundred
// bytes of JSON).
const mapLayerBodyLimit = 1 << 20

// decodeMapLayerBody decodes the JSON object of a create or PATCH request and
// prepares the key in it for a layer in the scope, for OwnMapLayer of the user.
// The values are set and checked by model.MapLayerFields. Writes the error
// response and returns false on failure.
func (h *Handler) decodeMapLayerBody(w http.ResponseWriter, r *http.Request, scope model.MapLayerScope, userID string) (map[string]any, bool) {
	var body map[string]any
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mapLayerBodyLimit)).Decode(&body)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Request Entity Too Large", "request body too large", r.URL.Path)
		return nil, false
	}
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return nil, false
	}
	if err := model.SealMapLayerSecret(body, h.secrets(), scope, userID); err != nil {
		writeMapLayerSaveError(w, r, err)
		return nil, false
	}
	return body, true
}

func requireKnownMapLayerFields(w http.ResponseWriter, body map[string]any, allowed func(string) bool) bool {
	for field := range body {
		if !allowed(field) {
			httputil.WriteJSON(w, http.StatusBadRequest, mapLayerErrBody("unknown_field", "unknown patch field: "+field))
			return false
		}
	}
	return true
}

// applyRequiredCapability sets requires_capability from a create or PATCH body.
// The key must be a known one, so a typo cannot hide a layer for good. An empty
// string and null both mean "no requirement".
func applyRequiredCapability(m *model.MapLayer, body map[string]any) error {
	const field = "requires_capability"
	raw, present := body[field]
	if !present {
		return nil
	}
	key, isString := raw.(string)
	switch {
	case raw == nil, isString && key == "":
		m.RequiresCapability = nil
	case !isString:
		return &model.MapLayerFieldError{Field: field, Code: "invalid_capability_type",
			Err: errors.New("requires_capability must be a string or null")}
	case !capabilities.ValidKey(key):
		return &model.MapLayerFieldError{Field: field, Code: "invalid_capability",
			Err: errors.New("requires_capability must be one of: " + strings.Join(capabilities.ValidKeysSorted(), ", "))}
	default:
		m.RequiresCapability = &key
	}
	return nil
}

// writeMapLayerSaveError answers a create or PATCH request, for layers of the
// instance and of a user, that failed with err.
func writeMapLayerSaveError(w http.ResponseWriter, r *http.Request, err error) {
	if invalid, ok := errors.AsType[*model.MapLayerFieldError](err); ok {
		httputil.WriteJSON(w, http.StatusUnprocessableEntity, mapLayerErrBody(invalid.Code, invalid.Error()))
		return
	}
	if immutable, ok := errors.AsType[*database.SystemLayerImmutableError](err); ok {
		httputil.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":   "system_layer_field_immutable",
			"message": "Cannot modify protected fields on a system layer",
			"fields":  immutable.Fields,
		})
		return
	}
	switch {
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteJSON(w, http.StatusNotFound, mapLayerErrBody("not_found", "map layer not found"))
	case errors.Is(err, database.ErrDuplicateName):
		httputil.WriteJSON(w, http.StatusConflict,
			mapLayerErrBody("duplicate_name", "you already have a layer with this name"))
	case errors.Is(err, database.ErrStaleUpdate), errors.Is(err, model.ErrMapLayerChanged):
		httputil.WriteJSON(w, http.StatusPreconditionFailed,
			mapLayerErrBody("stale", "row updated by another session; refetch and retry"))
	default:
		httputil.HandleDBErr(w, r, err, "map layer not found")
	}
}

// reservedMapLayerKey reports whether the key, or the key with the suffix that
// resolves a collision, starts like the ones the web interface gives the layers
// of users ("user-base-5"). It keeps both in one namespace.
func reservedMapLayerKey(key string) bool { return key == "user" || strings.HasPrefix(key, "user-") }

// slugifyName converts a display name to a URL-safe key. Rules: fold to
// ASCII-only lowercase, collect [a-z0-9] token runs, join with hyphens, cap at
// 32 runes. An empty input (or one that has no ASCII alphanumeric chars)
// returns "layer".
func slugifyName(name string) string {
	const maxRunes = 32
	// Decompose Unicode and fold to ASCII-range equivalents. We iterate rune by
	// rune: keep [a-z0-9], convert [A-Z] to lowercase, treat everything else as
	// a word boundary.
	var tokens []string
	var cur strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			cur.WriteRune(r)
		} else if r >= 'A' && r <= 'Z' {
			cur.WriteRune(unicode.ToLower(r))
		} else {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return "layer"
	}
	slug := strings.Join(tokens, "-")
	if reservedMapLayerKey(slug) {
		slug = "map-" + slug
	}
	// Truncate to maxRunes. Cut at a hyphen boundary if possible so the result
	// doesn't end in a partial token.
	if utf8.RuneCountInString(slug) > maxRunes {
		runes := []rune(slug)[:maxRunes]
		slug = string(runes)
		// Trim a trailing partial token (anything after the last hyphen).
		if idx := strings.LastIndexByte(slug, '-'); idx > 0 {
			slug = slug[:idx]
		}
	}
	return slug
}
