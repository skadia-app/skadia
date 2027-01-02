package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/routefilter"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// routeETag formats a planned-route version as a strong RFC 7232 ETag.
// Strong validators are correct here because the body is a deterministic
// projection of the row state — equal version implies byte-equal payload.
func routeETag(version int64) string {
	return `"` + strconv.FormatInt(version, 10) + `"`
}

type CreateRouteSnapshotRequest struct {
	SourceRouteVersion int64  `json:"source_route_version"`
	OperationID        string `json:"operation_id"`
	Reason             string `json:"reason,omitempty"`
}

type CreateRouteSnapshotResponse struct {
	SnapshotID    string `json:"snapshot_id"`
	SnapshotHash  string `json:"snapshot_hash"`
	GeometryHash  string `json:"geometry_hash"`
	SourceVersion int64  `json:"source_route_version"`
}

type PublishRouteCourseRequest struct {
	RouteSnapshotID              string         `json:"route_snapshot_id,omitempty"`
	SnapshotID                   string         `json:"snapshot_id"`
	SourceRouteVersion           int64          `json:"source_route_version"`
	PublishPolicy                string         `json:"publish_policy,omitempty"`
	EquivalenceDecision          string         `json:"equivalence_decision,omitempty"`
	Visibility                   string         `json:"visibility,omitempty"`
	AccessScopeID                *string        `json:"access_scope_id,omitempty"`
	CompatibilityPreset          string         `json:"compatibility_preset,omitempty"`
	TargetPublicationID          *string        `json:"target_publication_id,omitempty"`
	TargetCourseSegmentID        *string        `json:"target_course_segment_id,omitempty"`
	TargetCourseSegmentVersionID *string        `json:"target_course_segment_version_id,omitempty"`
	CompatibilityEvidence        map[string]any `json:"compatibility_evidence,omitempty"`
	OperationID                  string         `json:"operation_id"`
	PrivacyZoneConfirmed         bool           `json:"privacy_zone_confirmed,omitempty"`
}

type PublishRouteCourseResponse struct {
	PublicationID          string `json:"publication_id"`
	CourseSegmentID        string `json:"course_segment_id"`
	CourseSegmentVersionID string `json:"course_segment_version_id"`
}

type CreateRoutePublicationPrivacyReviewRequest struct {
	RouteSnapshotID    string `json:"route_snapshot_id,omitempty"`
	SnapshotID         string `json:"snapshot_id,omitempty"`
	SourceRouteVersion int64  `json:"source_route_version"`
	AudienceClass      string `json:"audience_class"`
	OwnerConfirmed     bool   `json:"owner_confirmed"`
}

type CreateRoutePublicationPrivacyReviewResponse struct {
	RouteSnapshotID string `json:"route_snapshot_id"`
	AudienceClass   string `json:"audience_class"`
	ReviewHash      string `json:"review_hash"`
}

type ForkRouteRequest struct {
	Name               string `json:"name"`
	SourceRouteVersion int64  `json:"source_route_version"`
	OperationID        string `json:"operation_id"`
}

type ForkRouteResponse struct {
	RouteID        string `json:"route_id"`
	RelationshipID string `json:"relationship_id"`
}

type CreateRouteRelationshipRequest struct {
	TargetRouteID string `json:"target_route_id"`
	RelationType  string `json:"relation_type"`
	OperationID   string `json:"operation_id"`
}

type CreateRouteRelationshipResponse struct {
	RelationshipID string `json:"relationship_id"`
}

type CreateRouteCourseRelationshipRequest struct {
	TargetPublicationID string `json:"target_publication_id"`
	RelationType        string `json:"relation_type"`
	OperationID         string `json:"operation_id"`
}

type CreateRouteCourseRelationshipResponse struct {
	RelationshipID string `json:"relationship_id"`
}

// ListRoutes returns paginated planned routes for the authenticated user.
// GET /api/v1/routes
func (h *Handler) ListRoutes(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	limit, offset := httputil.ParsePagination(r, 50, 200)
	predicates, err := sport.PredicatesFromFilterTokens(r.URL.Query().Get("sport_predicates"))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	filters := database.RouteListFilters{
		SportType:       r.URL.Query().Get("sport_type"),
		SubType:         r.URL.Query().Get("sub_type"),
		Predicates:      predicates,
		ModifierFilters: parseRouteModifierFilters(r),
		Search:          r.URL.Query().Get("search"),
		Sort:            r.URL.Query().Get("sort"),
	}

	routes, total, err := h.DB.ListRoutes(r.Context(), userID, limit, offset, filters)
	if err != nil {
		slog.Error("list routes failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list routes", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"routes": routes,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

func (h *Handler) ListRoutePublications(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	hasLinkToken := objectAccessLinkTokenFromRequest(r) != ""
	scopes := h.resolveVisibleAccessScopesForRequest(w, r, userID)
	if scopes == nil {
		return
	}
	if strings.TrimSpace(userID) == "" {
		if !hasLinkToken {
			httputil.WriteError(w, http.StatusUnauthorized, "Unauthorized", "authentication or link token is required", r.URL.Path)
			return
		}
		if len(scopes) == 0 {
			httputil.WriteError(w, http.StatusUnauthorized, "Unauthorized", "invalid or expired link token", r.URL.Path)
			return
		}
	}
	limit, offset := httputil.ParsePagination(r, 50, 200)
	q := r.URL.Query()
	filter := database.PublishedCourseFilters{
		SportType:             q.Get("sport_type"),
		SubType:               q.Get("sub_type"),
		VisibilityMode:        q.Get("visibility_mode"),
		VisibleAccessScopeIDs: scopes,
		SeesDeleted:           middleware.GetIsAdmin(r.Context()),
	}
	var err error
	if filter.SACMaxRank, err = parseOptionalIntPointer(q.Get("sac_max_rank")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid sac_max_rank", r.URL.Path)
		return
	}
	if filter.MTBMaxRank, err = parseOptionalIntPointer(q.Get("mtb_max_rank")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid mtb_max_rank", r.URL.Path)
		return
	}
	if filter.ViaFerrataMaxRank, err = parseOptionalIntPointer(q.Get("via_ferrata_max_rank")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid via_ferrata_max_rank", r.URL.Path)
		return
	}
	if filter.MinDistanceM, err = parseOptionalFloatPointer(q.Get("min_distance_m")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid min_distance_m", r.URL.Path)
		return
	}
	if filter.MaxDistanceM, err = parseOptionalFloatPointer(q.Get("max_distance_m")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid max_distance_m", r.URL.Path)
		return
	}
	if filter.MinElevationGainM, err = parseOptionalFloatPointer(q.Get("min_elevation_gain_m")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid min_elevation_gain_m", r.URL.Path)
		return
	}
	if filter.MaxElevationGainM, err = parseOptionalFloatPointer(q.Get("max_elevation_gain_m")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid max_elevation_gain_m", r.URL.Path)
		return
	}
	if filter.HasVariants, err = parseOptionalBoolPointer(q.Get("has_variants")); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid has_variants", r.URL.Path)
		return
	}

	courses, err := h.DB.ListPublishedRouteCourses(r.Context(), userID, limit, offset, filter)
	if errors.Is(err, database.ErrRoutePublicationValidation) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("list route publications failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list route publications", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"courses": courses,
		"limit":   limit,
		"offset":  offset,
	})
}

func parseOptionalIntPointer(raw string) (*int, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return nil, err
	}
	if v < 0 {
		return nil, fmt.Errorf("value must be non-negative")
	}
	return &v, nil
}

func parseOptionalFloatPointer(raw string) (*float64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil, fmt.Errorf("value must be a finite non-negative number")
	}
	return &v, nil
}

func parseOptionalBoolPointer(raw string) (*bool, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Keep the raw settings in enrichment so clients with different sets of
// routing options can edit the same route. Validate only fields we know.
func routeSettings(raw json.RawMessage) json.RawMessage {
	var fields struct {
		Settings json.RawMessage `json:"routing_profile"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return nil // Older non-object enrichment has no profile.
	}
	return fields.Settings
}

// Older clients can echo settings that a newer client cannot interpret.
// Compare the whole JSON value, including fields unknown to this server.
func sameRouteJSON(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func validateRouteSettings(route *model.PlannedRoute, previous json.RawMessage) error {
	raw := routeSettings(route.Enrichment)
	if len(raw) == 0 || string(raw) == "null" || sameRouteJSON(raw, routeSettings(previous)) {
		return nil
	}
	var settings struct {
		routing.ProfileConfig
		ProfileID      string          `json:"profile_id,omitempty"`
		IgnorePathBans json.RawMessage `json:"ignore_path_bans"`
		IgnoredMetres  json.RawMessage `json:"ignored_path_bans_m"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return errors.New("invalid routing profile settings")
	}
	if settings.Profile == "" || settings.Profile != route.Profile {
		return errors.New("routing profile settings must match the route profile")
	}
	if flag := string(settings.IgnorePathBans); flag != "" && flag != "true" && flag != "false" {
		return errors.New("invalid path closure setting")
	}
	if settings.IgnoredMetres != nil {
		var lengths []*float64
		if json.Unmarshal(settings.IgnoredMetres, &lengths) != nil || lengths == nil {
			return errors.New("invalid path closure distances")
		}
		for _, m := range lengths {
			if m == nil || *m < 0 {
				return errors.New("invalid path closure distance")
			}
		}
	}
	return routing.ValidateProfileConfig(settings.ProfileConfig)
}

// CreateRoute creates a new planned route for the authenticated user.
// POST /api/v1/routes
func (h *Handler) CreateRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	route, ok := httputil.DecodeJSON[model.PlannedRoute](w, r)
	if !ok {
		return
	}

	if routing.HasGPXOriginal(route.Segments) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "original sections require GPX import", r.URL.Path)
		return
	}
	route.UserID = userID
	if err := validateRouteSettings(&route, nil); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	if err := database.NormalizeNewRouteSport(&route); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	id, err := h.DB.CreateRoute(r.Context(), &route)
	if err != nil {
		slog.Error("create route failed", "error", err, "user_id", userID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create route", r.URL.Path)
		return
	}

	route.ID = id
	w.Header().Set("ETag", routeETag(route.Version))
	httputil.WriteJSON(w, http.StatusCreated, route)
}

// GetRoute fetches a single planned route by ID, enforcing ownership.
// GET /api/v1/routes/{id}
func (h *Handler) GetRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing route id", r.URL.Path)
		return
	}

	// ReadRoute binds the read to the account and enforces ownership.
	route, err := h.DB.ReadRoute(r.Context(), id, userID)
	if httputil.HandleDBErr(w, r, err, "route not found", "id", id, "user_id", userID) {
		return
	}
	setRoutePhotoListURLs(route.ID, route.Photos)

	w.Header().Set("ETag", routeETag(route.Version))
	httputil.WriteJSON(w, http.StatusOK, route)
}

// patchableRouteFields lists the JSON keys the client is allowed to PATCH.
// Keys outside this list (id, user_id, created_at, updated_at, source_*,
// geometry_hash) are silently ignored to prevent privilege-escalation and to
// keep server-controlled fields authoritative.
var patchableRouteFields = map[string]struct{}{
	"name":                 {},
	"description":          {},
	"sport_type":           {},
	"sub_type":             {},
	"is_electric":          {},
	"is_indoor":            {},
	"is_virtual":           {},
	"is_commute":           {},
	"difficulty":           {},
	"profile":              {},
	"geometry_geojson":     {},
	"waypoints":            {},
	"segments":             {},
	"total_distance_m":     {},
	"total_elevation_gain": {},
	"total_elevation_loss": {},
	"estimated_time_min":   {},
	"time_override":        {},
	"auto_tag":             {},
	"elevation_profile":    {},
	"enrichment":           {},
	"routing_engine":       {},
}

// applyRoutePatch merges JSON-patch fields into an existing route.
// Only keys listed in patchableRouteFields are applied; unknown or immutable
// keys are ignored. Keys present with an explicit null clear nullable fields
// (e.g. description → NULL); keys absent from the body preserve the DB value.
func applyRoutePatch(route *model.PlannedRoute, fields map[string]json.RawMessage) error {
	for key, raw := range fields {
		if _, ok := patchableRouteFields[key]; !ok {
			continue
		}
		var target any
		switch key {
		case "name":
			target = &route.Name
		case "description":
			target = &route.Description
		case "sport_type":
			target = &route.SportType
		case "sub_type":
			target = &route.SubType
		case "is_electric":
			target = &route.IsElectric
		case "is_indoor":
			target = &route.IsIndoor
		case "is_virtual":
			target = &route.IsVirtual
		case "is_commute":
			target = &route.IsCommute
		case "difficulty":
			target = &route.Difficulty
		case "profile":
			target = &route.Profile
		case "geometry_geojson":
			target = &route.GeometryGeoJSON
		// Decoding into the old list would keep fields of its entries that the
		// new entry at the same position does not have, such as a name.
		case "waypoints":
			route.Waypoints = nil
			target = &route.Waypoints
		case "segments":
			route.Segments = nil
			target = &route.Segments
		case "total_distance_m":
			target = &route.TotalDistanceM
		case "total_elevation_gain":
			target = &route.TotalElevationGain
		case "total_elevation_loss":
			target = &route.TotalElevationLoss
		case "estimated_time_min":
			target = &route.EstimatedTimeMin
		case "time_override":
			target = &route.TimeOverride
		case "auto_tag":
			target = &route.AutoTag
		case "elevation_profile":
			// json.RawMessage: explicit null clears (raw == "null"), any value passes through.
			route.ElevationProfile = append(route.ElevationProfile[:0], raw...)
			continue
		case "enrichment":
			route.Enrichment = append(json.RawMessage(nil), raw...)
			continue
		case "routing_engine":
			target = &route.RoutingEngine
		default:
			continue
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return fmt.Errorf("patch field %q: %w", key, err)
		}
	}
	return nil
}

// UpdateRoute applies a partial update to a planned route, enforcing ownership.
// PATCH /api/v1/routes/{id}
//
// Semantics: fields present in the JSON body overwrite the DB value (including
// explicit null for nullable columns). Fields absent from the body are
// preserved. See patchableRouteFields for the allow-list.
func (h *Handler) UpdateRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing route id", r.URL.Path)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<20)) // 16 MiB cap
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Content Too Large", "route body too large", r.URL.Path)
		return
	}
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "failed to read body", r.URL.Path)
		return
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}

	expectedVersion, ifMatchState := parseIfMatchVersion(r.Header.Get("If-Match"))
	switch ifMatchState {
	case ifMatchAbsent:
		slog.Warn("PATCH /routes without If-Match header — silent overwrite path",
			"route_id", id, "user_id", userID)
	case ifMatchMalformed:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid If-Match header", r.URL.Path)
		return
	}

	var invalid error
	existing, err := h.DB.EditRoute(r.Context(), id, userID, expectedVersion, func(current *model.PlannedRoute) error {
		invalid = patchPlannedRoute(current, fields)
		return invalid
	})
	switch {
	case errors.Is(err, database.ErrVersionMismatch):
		w.Header().Set("ETag", routeETag(existing.Version))
		httputil.WriteJSON(w, http.StatusPreconditionFailed, existing)
		return
	case errors.Is(err, database.ErrRouteVersionRequired):
		httputil.WriteError(w, http.StatusPreconditionRequired, "Precondition Required", err.Error(), r.URL.Path)
		return
	case errors.Is(err, errGPXEditVersion), errors.Is(err, routing.ErrGPXOriginal), errors.Is(err, routing.ErrGPXReplacement):
		httputil.WriteError(w, http.StatusConflict, "Conflict", err.Error(), r.URL.Path)
		return
	case errors.Is(err, routing.ErrGPXSize):
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Content Too Large", err.Error(), r.URL.Path)
		return
	case invalid != nil:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", invalid.Error(), r.URL.Path)
		return
	}
	if httputil.HandleDBErr(w, r, err, "route not found", "id", id) {
		return
	}

	w.Header().Set("ETag", routeETag(existing.Version))
	httputil.WriteJSON(w, http.StatusOK, existing)
}

func parseRouteModifierFilters(r *http.Request) sport.ModifierFilters {
	query := r.URL.Query()
	parse := func(key string) *bool {
		raw := query.Get(key)
		if raw == "" {
			return nil
		}
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return nil
		}
		return &value
	}
	filters := sport.ModifierFilters{}
	for _, key := range routefilter.RoutingApplicableModifierKeys {
		sport.SetModifierFilter(&filters, key, parse(key))
	}
	return filters
}

// DeleteRoute removes a planned route, enforcing ownership.
// DELETE /api/v1/routes/{id}
func (h *Handler) DeleteRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing route id", r.URL.Path)
		return
	}

	// Capture route photo file IDs before the CASCADE removes route_photos, but
	// delete storage only after the route row is gone.
	routePhotoFileIDs := h.collectRoutePhotoFileIDs(r.Context(), id, userID)

	// DeleteRoute enforces ownership via WHERE id = $1 AND user_id = $2
	if err := h.DB.DeleteRoute(r.Context(), id, userID); httputil.HandleDBErr(w, r, err, "route not found", "id", id) {
		return
	}
	h.cleanupRoutePhotoFiles(r.Context(), id, userID, routePhotoFileIDs)

	w.WriteHeader(http.StatusNoContent)
}

// DuplicateRoute creates a copy of a planned route owned by the authenticated user.
// POST /api/v1/routes/{id}/duplicate
func (h *Handler) DuplicateRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	id := chi.URLParam(r, "id")
	if id == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing route id", r.URL.Path)
		return
	}

	// DuplicateRoute enforces ownership via WHERE id = $1 AND user_id = $2
	newID, err := h.DB.DuplicateRoute(r.Context(), id, userID)
	if httputil.HandleDBErr(w, r, err, "route not found", "id", id, "user_id", userID) {
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, map[string]string{"id": newID})
}

func (h *Handler) CreateRouteSnapshot(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[CreateRouteSnapshotRequest](w, r)
	if !ok {
		return
	}
	if v, state := parseIfMatchVersion(r.Header.Get("If-Match")); state == ifMatchValid {
		if req.SourceRouteVersion != 0 && req.SourceRouteVersion != v {
			httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route version changed", r.URL.Path)
			return
		}
		req.SourceRouteVersion = v
	} else if state == ifMatchMalformed {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid If-Match header", r.URL.Path)
		return
	}
	if req.SourceRouteVersion == 0 || req.OperationID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "source_route_version and operation_id are required", r.URL.Path)
		return
	}
	snapshot, err := h.DB.CreatePlannedRouteSnapshot(r.Context(), model.CreatePlannedRouteSnapshotInput{
		RouteID:            routeID,
		UserID:             userID,
		SourceRouteVersion: req.SourceRouteVersion,
		OperationID:        req.OperationID,
		Reason:             req.Reason,
	})
	if errors.Is(err, database.ErrVersionMismatch) {
		httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route version changed", r.URL.Path)
		return
	}
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, CreateRouteSnapshotResponse{
		SnapshotID:    snapshot.ID,
		SnapshotHash:  snapshot.SnapshotHash,
		GeometryHash:  snapshot.GeometryHash,
		SourceVersion: snapshot.SourceRouteVersion,
	})
}

func (h *Handler) PublishRouteCourse(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[PublishRouteCourseRequest](w, r)
	if !ok {
		return
	}
	snapshotID := req.RouteSnapshotID
	if snapshotID == "" {
		snapshotID = req.SnapshotID
	}
	if v, state := parseIfMatchVersion(r.Header.Get("If-Match")); state == ifMatchValid {
		if req.SourceRouteVersion != 0 && req.SourceRouteVersion != v {
			httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route version changed", r.URL.Path)
			return
		}
		req.SourceRouteVersion = v
	} else if state == ifMatchMalformed {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid If-Match header", r.URL.Path)
		return
	}
	if snapshotID == "" || req.SourceRouteVersion == 0 || req.OperationID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "route_snapshot_id, source_route_version, and operation_id are required", r.URL.Path)
		return
	}
	var snapshotRouteID string
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT route_id::text
		FROM planned_route_snapshots
		WHERE id = $1
		  AND user_id = $2
	`, snapshotID, userID).Scan(&snapshotRouteID)
	if httputil.HandleDBErr(w, r, err, "snapshot not found", "snapshot_id", snapshotID, "user_id", userID) {
		return
	}
	if snapshotRouteID != routeID {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "snapshot does not belong to route", r.URL.Path)
		return
	}
	publication, err := h.DB.PublishRouteSnapshotAsCourse(r.Context(), model.PublishRouteSnapshotInput{
		RouteSnapshotID:              snapshotID,
		ActorUserID:                  userID,
		SourceRouteVersion:           req.SourceRouteVersion,
		PublishPolicy:                req.PublishPolicy,
		EquivalenceDecision:          req.EquivalenceDecision,
		Visibility:                   req.Visibility,
		AccessScopeID:                req.AccessScopeID,
		CompatibilityPreset:          req.CompatibilityPreset,
		TargetPublicationID:          req.TargetPublicationID,
		TargetCourseSegmentID:        req.TargetCourseSegmentID,
		TargetCourseSegmentVersionID: req.TargetCourseSegmentVersionID,
		CompatibilityEvidence:        req.CompatibilityEvidence,
		OperationID:                  req.OperationID,
		PrivacyZoneConfirmed:         req.PrivacyZoneConfirmed,
	})
	if writeSegmentExposureError(w, r, err) || writeSegmentTypeChangeError(w, r, err) {
		return
	}
	if errors.Is(err, database.ErrVersionMismatch) {
		httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route snapshot version changed", r.URL.Path)
		return
	}
	if errors.Is(err, database.ErrRoutePublicationConflict) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "operation_id was already used with different input", r.URL.Path)
		return
	}
	if errors.Is(err, database.ErrRoutePublicationValidation) || errors.Is(err, database.ErrSegmentValidation) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	if httputil.HandleDBErr(w, r, err, "snapshot not found", "snapshot_id", snapshotID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, PublishRouteCourseResponse{
		PublicationID:          publication.ID,
		CourseSegmentID:        publication.CourseSegmentID,
		CourseSegmentVersionID: publication.CourseSegmentVersionID,
	})
}

func (h *Handler) CreateRoutePublicationPrivacyReview(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[CreateRoutePublicationPrivacyReviewRequest](w, r)
	if !ok {
		return
	}
	snapshotID := req.RouteSnapshotID
	if snapshotID == "" {
		snapshotID = req.SnapshotID
	}
	if snapshotID == "" || req.SourceRouteVersion == 0 || strings.TrimSpace(req.AudienceClass) == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "route_snapshot_id, source_route_version, and audience_class are required", r.URL.Path)
		return
	}
	reviewHash, err := h.DB.CreateRoutePublicationPrivacyReview(
		r.Context(),
		routeID,
		snapshotID,
		userID,
		req.SourceRouteVersion,
		req.AudienceClass,
		req.OwnerConfirmed,
	)
	if errors.Is(err, database.ErrVersionMismatch) {
		httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route snapshot version changed", r.URL.Path)
		return
	}
	if errors.Is(err, database.ErrRoutePublicationValidation) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	if httputil.HandleDBErr(w, r, err, "snapshot not found", "snapshot_id", snapshotID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, CreateRoutePublicationPrivacyReviewResponse{
		RouteSnapshotID: snapshotID,
		AudienceClass:   strings.TrimSpace(req.AudienceClass),
		ReviewHash:      reviewHash,
	})
}

func (h *Handler) ForkRoute(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[ForkRouteRequest](w, r)
	if !ok {
		return
	}
	if req.Name == "" || req.OperationID == "" || req.SourceRouteVersion == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name, source_route_version, and operation_id are required", r.URL.Path)
		return
	}
	route, relationshipID, err := h.DB.ForkRoute(r.Context(), routeID, userID, req.Name, req.OperationID, routeHandlerOperationHash(routeScopedOperationHashInput{
		RouteID: routeID,
		Request: req,
	}), req.SourceRouteVersion)
	if errors.Is(err, database.ErrVersionMismatch) {
		httputil.WriteError(w, http.StatusPreconditionFailed, "Precondition Failed", "route version changed", r.URL.Path)
		return
	}
	if writeRelationshipError(w, r, err) {
		return
	}
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, ForkRouteResponse{RouteID: route.ID, RelationshipID: relationshipID})
}

func (h *Handler) CreateRouteRelationship(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[CreateRouteRelationshipRequest](w, r)
	if !ok {
		return
	}
	relationshipID, err := h.DB.CreateRouteRelationship(r.Context(), routeID, req.TargetRouteID, userID, req.RelationType, req.OperationID, routeHandlerOperationHash(routeScopedOperationHashInput{
		RouteID: routeID,
		Request: req,
	}))
	if writeRelationshipError(w, r, err) {
		return
	}
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, CreateRouteRelationshipResponse{RelationshipID: relationshipID})
}

func (h *Handler) CreateRouteCourseRelationship(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	publicationID := chi.URLParam(r, "id")
	req, ok := httputil.DecodeJSON[CreateRouteCourseRelationshipRequest](w, r)
	if !ok {
		return
	}
	relationshipID, err := h.DB.CreateRouteCourseRelationship(r.Context(), publicationID, req.TargetPublicationID, userID, req.RelationType, req.OperationID, routeHandlerOperationHash(routePublicationScopedOperationHashInput{
		PublicationID: publicationID,
		Request:       req,
	}))
	if writeRelationshipError(w, r, err) {
		return
	}
	if httputil.HandleDBErr(w, r, err, "publication not found", "id", publicationID, "user_id", userID) {
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, CreateRouteCourseRelationshipResponse{RelationshipID: relationshipID})
}

func writeRelationshipError(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, database.ErrRoutePublicationConflict) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "operation_id was already used with different input", r.URL.Path)
		return true
	}
	if errors.Is(err, database.ErrRoutePublicationValidation) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return true
	}
	return false
}

func routeHandlerOperationHash(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type routeScopedOperationHashInput struct {
	RouteID string `json:"route_id"`
	Request any    `json:"request"`
}

type routePublicationScopedOperationHashInput struct {
	PublicationID string `json:"publication_id"`
	Request       any    `json:"request"`
}

// collectRoutePhotoFileIDs captures ShadowFS (or legacy S3) file IDs for all
// route photos before the route delete cascades route_photos away.
func (h *Handler) collectRoutePhotoFileIDs(ctx context.Context, routeID, userID string) []string {
	if h.ShadowFS == nil {
		return nil
	}
	rows, err := h.DB.Pool.Query(ctx,
		`SELECT file_id
			 FROM (
			     SELECT file_id::text AS file_id
			     FROM route_photos
			     WHERE route_id = $1 AND user_id = $2 AND file_id IS NOT NULL
			     UNION
			     SELECT uf.id::text AS file_id
			     FROM route_photos rp
			     JOIN user_files uf
			       ON uf.user_id = rp.user_id
			      AND uf.parent_type = 'route_photo'
			      AND uf.parent_id = rp.id
			     WHERE rp.route_id = $1 AND rp.user_id = $2
			 ) files`,
		routeID, userID,
	)
	if err != nil {
		slog.Warn("route delete: query route_photos file_ids failed", "route_id", routeID, "error", err)
		return nil
	}
	defer rows.Close()

	var fileIDs []string
	for rows.Next() {
		var fileID string
		if err := rows.Scan(&fileID); err != nil || fileID == "" {
			continue
		}
		fileIDs = append(fileIDs, fileID)
	}
	return fileIDs
}

func (h *Handler) cleanupRoutePhotoFiles(ctx context.Context, routeID, userID string, fileIDs []string) {
	if h.ShadowFS == nil {
		return
	}
	for _, fileID := range fileIDs {
		if delErr := h.ShadowFS.Delete(ctx, userID, fileID); delErr != nil {
			slog.Warn("route delete: ShadowFS.Delete route photo failed", "route_id", routeID, "file_id", fileID, "error", delErr)
		}
	}
}
