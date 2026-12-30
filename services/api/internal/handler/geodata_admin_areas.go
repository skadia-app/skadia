package handler

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// ListAreas returns every area with its state.
// GET /api/v1/admin/geodata/areas
func (g *GeodataHandler) ListAreas(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	views, err := g.areaViews(r.Context(), nil, true)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, views)
}

// writeArea answers with the current view of one area.
func (g *GeodataHandler) writeArea(w http.ResponseWriter, r *http.Request, status int, id string) {
	g.writeAreaWith(w, r, status, id, func(v GeodataAreaView) any { return v })
}

// writeAreaWith is writeArea with the view wrapped by body.
func (g *GeodataHandler) writeAreaWith(w http.ResponseWriter, r *http.Request, status int, id string,
	body func(GeodataAreaView) any) {
	views, err := g.areaViews(r.Context(), []string{id}, true)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	if len(views) == 0 {
		// Removed meanwhile (a delete run finished): nothing left to show.
		w.WriteHeader(status)
		return
	}
	httputil.WriteJSON(w, status, body(views[0]))
}

// createdRectangleView is the 201 body of a new rectangle: the area view
// and its warnings as the change preview shows them, those of its source
// choice and inside_area (param area is the new area's id). Both are decided
// again at creation, so they can differ from the preview's; the stored
// sources are the view's sources.
type createdRectangleView struct {
	GeodataAreaView
	Warnings []geodata.PlanWarning `json:"warnings"`
}

// createAreaRequest is the body of POST /areas: a catalogue region
// (kind catalog, region_id) or a rectangle (kind bbox, label, bbox).
type createAreaRequest struct {
	Kind            string        `json:"kind"`
	RegionID        string        `json:"region_id"`
	Label           string        `json:"label"`
	BBox            *geodata.BBox `json:"bbox"`
	Features        []string      `json:"features"`
	Categories      *[]string     `json:"categories"`
	AutoUpdate      *bool         `json:"auto_update"`
	IgnoreDiskCheck bool          `json:"ignore_disk_check"`
	// OfflineDetail is the detail level of offline_map (7-15); without it
	// an area with the feature gets geodata.DefaultOfflineDetail.
	OfflineDetail *int `json:"offline_detail"`
	// ConfirmLegacyReplace confirms that the managed offline map replaces
	// the manually placed archive (offline_legacy_confirm_required).
	ConfirmLegacyReplace bool `json:"confirm_legacy_replace"`
	// RequestID approves this pending area request with the new area in
	// the same transaction.
	RequestID string `json:"request_id"`
	// RequestNote is the optional note to the requester with that
	// approval.
	RequestNote string `json:"request_note"`
}

// offeredRegion returns the catalogue region an add names. A region that
// no longer exists upstream (source_missing) is not offered for adding.
func offeredRegion(id string) (osm.Region, error) {
	reg, ok := osm.RegionByID(id)
	if !ok || !geodata.ValidID(id) {
		return osm.Region{}, fmt.Errorf("%w: %q", geodata.ErrUnknownRegion, id)
	}
	if reg.SourceMissing {
		return osm.Region{}, fmt.Errorf("%w: %q no longer exists upstream", geodata.ErrUnknownRegion, id)
	}
	return reg, nil
}

// missingBBox is the error of a rectangle add without a rectangle.
func (g *GeodataHandler) missingBBox() error {
	return &geodata.AreaError{Code: geodata.CodeBBoxInvalid,
		Params:  map[string]any{"rule": geodata.RectangleRuleRange, "max_sq_deg": g.maxBBoxSqDeg()},
		Message: "rectangle: bbox is required"}
}

// CreateArea adds a catalogue region or a rectangle as an area and requests
// a run. A rectangle gets a generated id and the sources the source choice
// picks.
// POST /api/v1/admin/geodata/areas → 201 Area (a rectangle's also carries
// warnings, the source choice's plan warnings); 409 id exists or adoption
// pending; 422 rules (bbox_invalid, no_source, unknown_region, the feature,
// category and offline_* codes such as offline_no_cells). With request_id the area approves that request in
// the same transaction, with request_note as the note to the requester:
// 404 request_not_found, 409 request_not_pending, 422 note_too_long
// (nothing is created).
func (g *GeodataHandler) CreateArea(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req createAreaRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	switch req.Kind {
	case geodata.AreaKindCatalog:
		if req.Label != "" || req.BBox != nil {
			httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrInvalidArea,
				"a catalogue area takes its label and bbox from the catalogue", nil)
			return
		}
	case geodata.AreaKindBBox:
		if req.RegionID != "" {
			httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrInvalidArea,
				"a rectangle area has no region_id", nil)
			return
		}
	default:
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrInvalidArea,
			fmt.Sprintf("kind must be %q or %q", geodata.AreaKindCatalog, geodata.AreaKindBBox), nil)
		return
	}
	var reg osm.Region
	if req.Kind == geodata.AreaKindCatalog {
		var err error
		if reg, err = offeredRegion(req.RegionID); err != nil {
			writeGeodataError(w, r, err)
			return
		}
	}
	fs, err := geodata.ValidateFeatures(req.Features, g.Configured)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	autoUpdate := g.defaults().AutoUpdate
	if req.AutoUpdate != nil {
		autoUpdate = *req.AutoUpdate
	}
	var cats []string
	if req.Categories != nil {
		cats = *req.Categories
	}
	gate, err := g.offlineGate(r.Context(), slices.Contains(fs, geodata.FeatureOfflineMap))
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	var eff geodata.ActionEffect
	opts := geodata.ActionOptions{IgnoreDisk: req.IgnoreDiskCheck, Offline: gate, Effect: &eff}
	var approve *geodata.RequestApproval
	if req.RequestID != "" {
		approve = &geodata.RequestApproval{RequestID: req.RequestID, AdminID: middleware.GetUserID(r.Context()),
			Note: req.RequestNote}
	}
	if req.Kind == geodata.AreaKindBBox {
		if req.BBox == nil {
			writeGeodataError(w, r, g.missingBBox())
			return
		}
		a, warns, err := geodata.CreateRectangleArea(r.Context(), g.DB, geodata.NewRectangle{
			Label: req.Label, BBox: *req.BBox, Features: fs, Categories: cats, AutoUpdate: autoUpdate,
			OfflineMaxZoom: req.OfflineDetail, ConfirmLegacyReplace: req.ConfirmLegacyReplace,
			Approve: approve,
		}, g.maxBBoxSqDeg(), opts)
		if err != nil {
			writeGeodataError(w, r, err)
			return
		}
		g.requestRuns(r.Context(), eff)
		g.writeAreaWith(w, r, http.StatusCreated, a.ID, func(v GeodataAreaView) any {
			return createdRectangleView{GeodataAreaView: v, Warnings: warns}
		})
		return
	}
	a, err := geodata.CreateArea(r.Context(), g.DB, geodata.NewArea{
		ID: reg.ID, Kind: geodata.AreaKindCatalog, Label: reg.Label, BBox: geodata.RegionBBox(reg),
		Features: fs, Categories: cats, AutoUpdate: autoUpdate,
		Sources:        []geodata.NewSource{{ID: reg.ID, PBFURL: reg.URL}},
		OfflineMaxZoom: req.OfflineDetail, ConfirmLegacyReplace: req.ConfirmLegacyReplace,
		Approve: approve,
	}, opts)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRuns(r.Context(), eff)
	g.writeArea(w, r, http.StatusCreated, a.ID)
}

// patchAreaRequest is the body of PATCH /areas/{id}.
type patchAreaRequest struct {
	Features        []string  `json:"features"`
	Categories      *[]string `json:"categories"`
	AutoUpdate      *bool     `json:"auto_update"`
	Label           *string   `json:"label"`
	IgnoreDiskCheck bool      `json:"ignore_disk_check"`
	// OfflineDetail is the new detail level of offline_map; alone it
	// changes the detail of an area that has the feature.
	OfflineDetail *int `json:"offline_detail"`
	// ConfirmLegacyReplace as in the body of POST /areas.
	ConfirmLegacyReplace bool `json:"confirm_legacy_replace"`
}

// PatchArea edits an area. Removing osm_data deletes the area's map data and
// needs ?confirm=true. A feature the area does not have yet must be offered
// by this server; features it keeps are accepted as they are.
// PATCH /api/v1/admin/geodata/areas/{id} → 200 Area; 422 rules or missing
// confirmation; 409 while the area is being deleted.
func (g *GeodataHandler) PatchArea(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	id, ok := areaPathID(w, r)
	if !ok {
		return
	}
	var req patchAreaRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	ctx := r.Context()
	edit := geodata.EditRequest{
		Features:             req.Features,
		Categories:           req.Categories,
		AutoUpdate:           req.AutoUpdate,
		Label:                req.Label,
		ConfirmRemoveOSM:     r.URL.Query().Get("confirm") == "true",
		OfflineMaxZoom:       req.OfflineDetail,
		ConfirmLegacyReplace: req.ConfirmLegacyReplace,
	}
	gate, err := g.offlineGate(ctx, slices.Contains(req.Features, string(geodata.FeatureOfflineMap)))
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	var eff geodata.ActionEffect
	a, err := geodata.EditArea(ctx, g.DB, id, edit, g.Configured,
		geodata.ActionOptions{IgnoreDisk: req.IgnoreDiskCheck, Offline: gate, Effect: &eff})
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRuns(ctx, eff)
	g.writeArea(w, r, http.StatusOK, a.ID)
}

// DeleteArea asks for the removal of an area (its map data and its source
// file unless another area uses it; files on the grids stay). Needs
// ?confirm=true.
// DELETE /api/v1/admin/geodata/areas/{id} → 202; 409 while a run works on
// the area; 422 without the confirmation.
func (g *GeodataHandler) DeleteArea(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	id, ok := areaPathID(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("confirm") != "true" {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrConfirmRequired,
			"deleting an area deletes its map data; confirm with ?confirm=true", nil)
		return
	}
	var eff geodata.ActionEffect
	a, err := geodata.RequestDelete(r.Context(), g.DB, id, geodata.ActionOptions{Effect: &eff})
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRuns(r.Context(), eff)
	g.writeArea(w, r, http.StatusAccepted, a.ID)
}

// actionRequest is the optional body of the row actions.
type actionRequest struct {
	IgnoreDiskCheck bool `json:"ignore_disk_check"`
}

// areaActions are the row actions of POST /areas/{id}/{action}.
var areaActions = map[string]func(context.Context, geodata.DB, string, geodata.ActionOptions) (geodata.Area, error){
	"refresh":          geodata.RequestRefresh,
	"redownload":       geodata.RequestRedownload,
	"rebuild":          geodata.RequestRebuild,
	"rebuild_outdated": geodata.RequestRebuildOutdated,
	"reimport":         geodata.RequestReimport,
	"retry":            geodata.Retry,
}

// AreaAction runs a row action: refresh, redownload, rebuild,
// rebuild_outdated, reimport or retry. Each sets the manual marker and
// requests a run.
// POST /api/v1/admin/geodata/areas/{id}/{action} → 202 Area.
func (g *GeodataHandler) AreaAction(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	id, ok := areaPathID(w, r)
	if !ok {
		return
	}
	fn, ok := areaActions[chi.URLParam(r, "action")]
	if !ok {
		httputil.WriteMachineError(w, http.StatusNotFound, geodataErrNotFound, "unknown action", nil)
		return
	}
	var req actionRequest
	if !decodeGeodataBody(w, r, &req, true) {
		return
	}
	var eff geodata.ActionEffect
	a, err := fn(r.Context(), g.DB, id, geodata.ActionOptions{
		IgnoreDisk:     req.IgnoreDiskCheck,
		BuildsSegments: g.policyReader()().BuildsSegments(),
		Effect:         &eff,
	})
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRuns(r.Context(), eff)
	g.writeArea(w, r, http.StatusAccepted, a.ID)
}
