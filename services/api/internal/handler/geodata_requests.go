package handler

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// Error codes of the area request API.
const (
	geodataErrRequestsDisabled  = "requests_disabled"
	geodataErrRequestNotFound   = "request_not_found"
	geodataErrRequestNotPending = "request_not_pending"
	geodataErrRequestLimit      = "request_limit"
	geodataErrRequestRate       = "request_rate"
	geodataErrRequestDuplicate  = "request_duplicate"
	geodataErrAreaNotFound      = "area_not_found"
)

// requestsEnabled reports whether users may create area requests (the
// setting geodata.requests_enabled; off without settings).
func (g *GeodataHandler) requestsEnabled() bool {
	if g.Settings == nil {
		return false
	}
	return g.Settings.Get(settings.GeodataRequestsEnabledKey).Value == "true"
}

// GeodataRequestNaming names the catalogue region of a catalogue request:
// its id, ISO codes and default label; empty for a rectangle.
type GeodataRequestNaming struct {
	RegionID *string  `json:"region_id"`
	ISO      []string `json:"iso"`
	// RegionLabel is the catalogue's label of the region ("" for a
	// rectangle or a region the catalogue no longer lists).
	RegionLabel string `json:"region_label"`
}

func requestNaming(r geodata.AreaRequest) GeodataRequestNaming {
	out := GeodataRequestNaming{ISO: []string{}}
	if r.Kind != geodata.AreaKindCatalog {
		return out
	}
	id := r.RegionID
	out.RegionID = &id
	if reg, ok := osm.RegionByID(r.RegionID); ok {
		out.RegionLabel = reg.Label
		if reg.ISO != nil {
			out.ISO = slices.Clone(reg.ISO)
		}
	}
	return out
}

// GeodataOwnRequest is a request as its requester sees it: no deciding
// admin and no area id.
type GeodataOwnRequest struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	GeodataRequestNaming
	BBox         *geodata.BBox `json:"bbox"`
	Features     []string      `json:"features"`
	Note         string        `json:"note"`
	Status       string        `json:"status"`
	CreatedAt    time.Time     `json:"created_at"`
	DecidedAt    *time.Time    `json:"decided_at"`
	DecisionNote *string       `json:"decision_note"`
	// AreaLabel is the label of the area an approval created or linked;
	// nil before an approval or once the area was removed.
	AreaLabel *string `json:"area_label"`
	// AreaState is how that area stands now, derived on read: preparing,
	// ready or failed; nil without a linked area.
	AreaState *string `json:"area_state"`
}

func ownRequestView(r geodata.AreaRequest) GeodataOwnRequest {
	v := GeodataOwnRequest{
		ID: r.ID, Kind: r.Kind, GeodataRequestNaming: requestNaming(r), BBox: r.BBox,
		Features: geodata.FeatureStrings(r.Features), Note: r.Note, Status: r.Status, CreatedAt: r.CreatedAt,
		DecidedAt: r.DecidedAt, DecisionNote: r.DecisionNote, AreaLabel: r.AreaLabel,
	}
	if r.AreaState != "" {
		state := r.AreaState
		v.AreaState = &state
	}
	return v
}

// GeodataOwnRequests is the body of GET /geodata/requests.
type GeodataOwnRequests struct {
	// Enabled reports whether new requests are accepted
	// (geodata.requests_enabled).
	Enabled bool `json:"enabled"`
	// MaxPending is the most pending requests a user may have.
	MaxPending int `json:"max_pending"`
	// MaxPerDay is the most requests a user may create within 24 hours.
	MaxPerDay int `json:"max_per_day"`
	// MaxBBoxSqDeg is the largest rectangle a request may name, in square
	// degrees (geodata.max_bbox_sq_deg).
	MaxBBoxSqDeg float64             `json:"max_bbox_sq_deg"`
	Requests     []GeodataOwnRequest `json:"requests"`
}

// GeodataRequester names the user of a request in the admin list.
type GeodataRequester struct {
	ID          string  `json:"id"`
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
}

// GeodataAdminRequest is a request as the admins see it.
type GeodataAdminRequest struct {
	GeodataOwnRequest
	Requester GeodataRequester `json:"requester"`
	// RequesterDeleted marks a requester whose account is in its deletion
	// period (it can still be restored).
	RequesterDeleted bool    `json:"requester_deleted"`
	DecidedBy        *string `json:"decided_by"`
	AreaID           *string `json:"area_id"`
}

func adminRequestView(r geodata.AdminAreaRequest) GeodataAdminRequest {
	return GeodataAdminRequest{
		GeodataOwnRequest: ownRequestView(r.AreaRequest),
		Requester: GeodataRequester{ID: r.Requester.ID, Username: r.Requester.Username,
			DisplayName: r.Requester.DisplayName},
		RequesterDeleted: r.Requester.Deleted,
		DecidedBy:        r.DecidedBy, AreaID: r.AreaID,
	}
}

// GeodataAdminRequests is the body of GET /admin/geodata/requests: a page
// of the list and the cursor of the next one (nil on the last page).
type GeodataAdminRequests struct {
	Requests   []GeodataAdminRequest `json:"requests"`
	NextCursor *string               `json:"next_cursor"`
}

// ---------------------------------------------------------------------------
// User API (session only)
// ---------------------------------------------------------------------------

// ListOwnRequests returns whether requests are accepted, the limits (pending
// requests, requests per 24 hours, rectangle size) and the caller's requests
// (newest first, withdrawn ones left out) with the state of their area. The
// list is served also while requests are switched off.
// GET /api/v1/geodata/requests
func (g *GeodataHandler) ListOwnRequests(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !g.ready(w) {
		return
	}
	rs, err := geodata.ListOwnAreaRequests(r.Context(), g.DB, userID, g.FirstRunChecks...)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	out := GeodataOwnRequests{Enabled: g.requestsEnabled(), MaxPending: geodata.MaxPendingAreaRequests,
		MaxPerDay: geodata.MaxAreaRequestsPerDay, MaxBBoxSqDeg: g.maxBBoxSqDeg(),
		Requests: make([]GeodataOwnRequest, 0, len(rs))}
	for _, x := range rs {
		out.Requests = append(out.Requests, ownRequestView(x))
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// createRequestBody is the body of POST /geodata/requests: a catalogue
// region (kind catalog, region_id) or a rectangle (kind bbox, bbox).
type createRequestBody struct {
	Kind     string        `json:"kind"`
	RegionID string        `json:"region_id"`
	BBox     *geodata.BBox `json:"bbox"`
	Features []string      `json:"features"`
	Note     string        `json:"note"`
}

// CreateOwnRequest asks the admins for an area.
// POST /api/v1/geodata/requests → 201 GeodataOwnRequest; 403
// requests_disabled; 409 request_limit (5 pending), request_duplicate (a
// pending request for the same region or rectangle); 429 request_rate (10
// within 24 h); 422 bbox_invalid, unknown_region, request_kind_invalid,
// note_too_long, features_already_available (the region is an area with
// every requested feature; details.features) and the feature codes.
func (g *GeodataHandler) CreateOwnRequest(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !g.ready(w) {
		return
	}
	if !g.requestsEnabled() {
		httputil.WriteMachineError(w, http.StatusForbidden, geodataErrRequestsDisabled,
			"area requests are switched off on this server", nil)
		return
	}
	var body createRequestBody
	if !decodeGeodataBody(w, r, &body, false) {
		return
	}
	req, err := geodata.CreateAreaRequest(r.Context(), g.DB, geodata.NewAreaRequest{
		UserID: userID, Kind: body.Kind, RegionID: body.RegionID, BBox: body.BBox,
		Features: body.Features, Note: body.Note,
	}, g.maxBBoxSqDeg(), g.Configured)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, ownRequestView(req))
}

// WithdrawOwnRequest withdraws one of the caller's pending requests.
// DELETE /api/v1/geodata/requests/{id} → 204; 404 request_not_found (also
// for another user's request); 409 request_not_pending.
func (g *GeodataHandler) WithdrawOwnRequest(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok || !g.ready(w) {
		return
	}
	if err := geodata.WithdrawAreaRequest(r.Context(), g.DB, userID, chi.URLParam(r, "id")); err != nil {
		writeGeodataError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// Admin API
// ---------------------------------------------------------------------------

// ListRequests returns a page of the requests of every user, pending first
// (oldest first), then the decided ones (newest decision first).
// ?status= filters by pending, approved or declined; ?limit= is the page
// size (default 50, at most 200); ?cursor= is next_cursor of the previous
// page.
// GET /api/v1/admin/geodata/requests → 200 GeodataAdminRequests; 400 an
// unknown status, a bad limit or cursor.
func (g *GeodataHandler) ListRequests(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	query := r.URL.Query()
	status := query.Get("status")
	if status != "" && !slices.Contains([]string{geodata.RequestPending, geodata.RequestApproved, geodata.RequestDeclined}, status) {
		writeGeodataInvalid(w, "status must be pending, approved or declined")
		return
	}
	limit := geodata.DefaultAreaRequestPage
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > geodata.MaxAreaRequestPage {
			writeGeodataInvalid(w, fmt.Sprintf("limit must be 1 to %d", geodata.MaxAreaRequestPage))
			return
		}
		limit = n
	}
	rs, next, err := geodata.ListAreaRequests(r.Context(), g.DB, geodata.AreaRequestListOptions{
		Status: status, Limit: limit, Cursor: query.Get("cursor"),
	}, g.FirstRunChecks...)
	if errors.Is(err, geodata.ErrRequestCursor) {
		writeGeodataInvalid(w, "cursor is invalid")
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	out := GeodataAdminRequests{Requests: make([]GeodataAdminRequest, 0, len(rs))}
	for _, x := range rs {
		out.Requests = append(out.Requests, adminRequestView(x))
	}
	if next != "" {
		out.NextCursor = &next
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// writeAdminRequest answers with the admin view of request id.
func (g *GeodataHandler) writeAdminRequest(w http.ResponseWriter, r *http.Request, id string) {
	x, err := geodata.GetAdminAreaRequest(r.Context(), g.DB, id)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, adminRequestView(x))
}

// approveRequestBody is the body of POST /requests/{id}/approve.
type approveRequestBody struct {
	AreaID string `json:"area_id"`
	Note   string `json:"note"`
}

// ApproveRequest approves a pending request by linking an existing area
// (the area an admin created for it in a separate step). Idempotent: a
// retry with the same area answers 200 without a further notification. A
// new approval requests a run of the area work, which tells the requester
// once the area finished its first run.
// POST /api/v1/admin/geodata/requests/{id}/approve → 200
// GeodataAdminRequest; 404 request_not_found; 409 request_not_pending;
// 422 area_not_found, note_too_long.
func (g *GeodataHandler) ApproveRequest(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	var body approveRequestBody
	if !decodeGeodataBody(w, r, &body, false) {
		return
	}
	id := chi.URLParam(r, "id")
	_, changed, err := geodata.ApproveAreaRequest(r.Context(), g.DB, id, middleware.GetUserID(r.Context()),
		body.AreaID, body.Note)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	if changed {
		g.requestRun(r.Context())
	}
	g.writeAdminRequest(w, r, id)
}

// declineRequestBody is the body of POST /requests/{id}/decline.
type declineRequestBody struct {
	Note string `json:"note"`
}

// DeclineRequest declines a pending request with an optional note.
// POST /api/v1/admin/geodata/requests/{id}/decline → 200
// GeodataAdminRequest; 404 request_not_found; 409 request_not_pending;
// 422 note_too_long.
func (g *GeodataHandler) DeclineRequest(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	var body declineRequestBody
	if !decodeGeodataBody(w, r, &body, true) {
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := geodata.DeclineAreaRequest(r.Context(), g.DB, id, middleware.GetUserID(r.Context()), body.Note); err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.writeAdminRequest(w, r, id)
}
