package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// GeodataSettings is the part of the settings store the geodata API uses
// (the server standard for new areas). *settings.SettingsStore implements it.
type GeodataSettings interface {
	Get(key string) settings.CachedSetting
	// Update is a read-modify-write under the settings write lock, with
	// the registered write checks (settings.SettingsStore.Update).
	Update(ctx context.Context, adminID string,
		fn func(cur settings.Current) (map[string]*string, error)) (map[string]string, error)
}

var _ GeodataSettings = (*settings.SettingsStore)(nil)

// GeodataHandler serves the geodata areas: the admin API under
// /api/v1/admin/geodata and the list every user sees under
// /api/v1/geodata/areas. A handler without DB answers 503.
type GeodataHandler struct {
	// DB is the pool (or, in tests, a transaction) the areas live in.
	DB geodata.DB
	// Volumes are the data directories of the geodata volumes, for the
	// storage summary, plans and the high-resolution elevation count.
	Volumes geodata.Volumes
	// Configured reports whether a capability is configured on this server;
	// a feature is offered only when its capability is. nil offers every
	// feature.
	Configured func(capability string) bool
	// Settings holds geodata.defaults and geodata.max_bbox_sq_deg; nil
	// serves the built-in defaults and refuses PUT /defaults.
	Settings GeodataSettings
	// Sizes and Replication answer plans (one HEAD request per unknown
	// source size, one state request per refreshed source); nil falls back
	// to the catalogue size and to the age of the data.
	Sizes       geodata.SizeProber
	Replication geodata.ReplicationProber
	// CheckDisk is the disk check of plans; nil: tasks.CheckDisk.
	CheckDisk func(ctx context.Context, need tasks.DiskNeed) tasks.DiskCheck
	// FirstRunChecks are the checks of features other tasks serve that
	// geodata.reconcile applies before it tells a requester that the area
	// finished its first run (ReconcileConfig.FirstRunChecks); the request
	// lists derive the state of a linked area with them. nil: reconcile
	// work only.
	FirstRunChecks []geodata.FirstRunCheck
	// RequestRun asks for a run of geodata.reconcile after an admin action;
	// nil: a manual request through the process-wide engine.
	RequestRun func(ctx context.Context) error
	// Schedules lists the system schedules (for the refresh period); nil:
	// the process-wide engine.
	Schedules func(ctx context.Context) ([]tasks.Schedule, error)
	// Now is the clock; nil: time.Now.
	Now func() time.Time
	// Adopted reports whether the existing installation was adopted into
	// areas (geodata.adopted). Before that, the routes that change areas and
	// the plan answer 409 adoption_pending: adoption keeps rows that exist,
	// so an area or source written earlier would make the first run load
	// the data again. nil: adopted.
	Adopted func(ctx context.Context) (bool, error)
	// Versions is the environment of the input versions plans and the area
	// overview compare stored cells with (its Mode follows the policy). A
	// zero Dirs falls back to Volumes.Dirs.
	Versions geodata.VersionEnv
	// Policy returns the derived data policy; nil: read from Settings.
	Policy func() geodata.Policy
	// InventoryPass records grid files geo_artifacts does not know yet
	// before GET /storage lists them (throttled); nil: none.
	InventoryPass *geodata.InventoryPass
	// Offline is the offline map part of the API.
	Offline GeodataOffline
}

// GeodataOffline is what the geodata API needs of the offline map.
type GeodataOffline struct {
	// Gate returns the state an area gaining offline_map is checked against
	// (whether a worker can build the map, whether a legacy archive is
	// served); the same check planned changes use. nil skips the checks.
	Gate func(ctx context.Context) (*geodata.OfflineGate, error)
	// Legacy reports the valid legacy archive (the router's cached check);
	// nil: none.
	Legacy func(ctx context.Context) (offlinemap.LegacyInfo, bool)
	// Upstream is the process's one client of the upstream build host
	// (plan estimates and the dry run of a move share its slots with the
	// builds); nil: no estimates.
	Upstream *offlinemap.Upstream
	// Store is the kind of the offline map store (offlinemap.StoreKindLocal
	// or StoreKindS3).
	Store string
	// RequestRun asks for a run of geodata.offline_map; nil: a request
	// through the process-wide engine.
	RequestRun func(ctx context.Context, mode tasks.RequestMode) (tasks.RequestResult, error)
}

// geodataMaxBody bounds request bodies of the geodata API.
const geodataMaxBody = 1 << 20

// Error codes the geodata API returns besides those of the geodata package
// (feature and category codes).
const (
	geodataErrUnavailable     = "geodata_unavailable"
	geodataErrInvalidRequest  = "invalid_request"
	geodataErrNotFound        = "not_found"
	geodataErrAreaExists      = "area_exists"
	geodataErrAreaWorking     = "area_working"
	geodataErrAreaDeleting    = "area_deleting"
	geodataErrConfirmRequired = "confirm_required"
	geodataErrNothingPending  = "nothing_pending"
	geodataErrNoOSMData       = "no_osm_data"
	geodataErrNothingToBuild  = "nothing_to_build"
	geodataErrUnknownRegion   = "unknown_region"
	geodataErrInvalidArea     = "invalid_area"
	geodataErrSettingsMissing = "settings_unavailable"
	geodataErrAdoptionPending = "adoption_pending"
	geodataErrValueNotOffered = geodata.CodeValueNotOffered
)

// Routes registers the admin routes on r, the router of /api/v1/admin (the
// caller applies RequireAdmin).
func (g *GeodataHandler) Routes(r chi.Router) {
	r.Get("/geodata/catalog", g.GetCatalog)
	r.Get("/geodata/areas", g.ListAreas)
	r.Post("/geodata/plan", g.Plan)
	r.Post("/geodata/areas", g.CreateArea)
	r.Patch("/geodata/areas/{id}", g.PatchArea)
	r.Delete("/geodata/areas/{id}", g.DeleteArea)
	r.Post("/geodata/areas/{id}/planned-changes", g.PlanAreaChange)
	r.Post("/geodata/areas/{id}/{action}", g.AreaAction)
	r.Delete("/geodata/planned-changes/{id}", g.DiscardPlannedChange)
	r.Get("/geodata/suggestions", g.Suggestions)
	r.Get("/geodata/storage", g.GetStorage)
	r.Post("/geodata/offline/update", g.OfflineUpdate)
	r.Post("/geodata/offline/retry", g.OfflineRetry)
	r.Post("/geodata/cleanup", g.Cleanup)
	r.Delete("/geodata/cleanup", g.WithdrawCleanup)
	r.Post("/geodata/cleanup-intermediate", g.CleanupIntermediate)
	r.Delete("/geodata/cleanup-intermediate", g.WithdrawCleanupIntermediate)
	r.Get("/geodata/defaults", g.GetDefaults)
	r.Put("/geodata/defaults", g.PutDefaults)
	r.Get("/geodata/requests", g.ListRequests)
	r.Post("/geodata/requests/{id}/approve", g.ApproveRequest)
	r.Post("/geodata/requests/{id}/decline", g.DeclineRequest)
}

// UserRoutes registers the routes every signed-in user reaches on r, the
// router of /api/v1 (session only: not registered for API keys).
func (g *GeodataHandler) UserRoutes(r chi.Router) {
	r.Get("/geodata/areas", g.ListAvailableAreas)
	r.Get("/geodata/catalog", g.ListRequestableRegions)
	r.Get("/geodata/requests", g.ListOwnRequests)
	r.Post("/geodata/requests", g.CreateOwnRequest)
	r.Delete("/geodata/requests/{id}", g.WithdrawOwnRequest)
}

func (g *GeodataHandler) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// ready writes 503 and returns false when the handler has no database.
func (g *GeodataHandler) ready(w http.ResponseWriter) bool {
	if g == nil || g.DB == nil {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodataErrUnavailable,
			"geodata areas are not available in this process", nil)
		return false
	}
	return true
}

// adopted reports whether the existing installation was adopted into areas.
func (g *GeodataHandler) adopted(ctx context.Context) (bool, error) {
	if g.Adopted == nil {
		return true, nil
	}
	return g.Adopted(ctx)
}

// requireAdopted answers 409 adoption_pending and returns false while the
// existing installation has not been adopted into areas.
func (g *GeodataHandler) requireAdopted(w http.ResponseWriter, r *http.Request) bool {
	ok, err := g.adopted(r.Context())
	if err != nil {
		writeGeodataError(w, r, fmt.Errorf("read geodata adoption: %w", err))
		return false
	}
	if !ok {
		httputil.WriteMachineError(w, http.StatusConflict, geodataErrAdoptionPending,
			"the existing geodata has not been adopted into areas yet; areas can be changed once a task worker "+
				"that mounts every geodata volume has adopted it", nil)
		return false
	}
	return true
}

func (g *GeodataHandler) planEnv() geodata.PlanEnv {
	return geodata.PlanEnv{
		DB:           g.DB,
		Volumes:      g.Volumes,
		CheckDisk:    g.CheckDisk,
		Sizes:        g.Sizes,
		Replication:  g.Replication,
		Now:          g.Now,
		MaxBBoxSqDeg: g.maxBBoxSqDeg(),
		Versions:     g.Versions,
		Policy:       g.policyReader(),
		Offline: geodata.OfflinePlanEnv{
			Upstream: g.Offline.Upstream, Gate: g.Offline.Gate, Legacy: g.Offline.Legacy, Store: g.Offline.Store,
		},
	}
}

// policyReader returns the function that reads the derived data policy.
func (g *GeodataHandler) policyReader() func() geodata.Policy {
	if g.Policy != nil {
		return g.Policy
	}
	var src tasks.SettingsSource
	if g.Settings != nil {
		src = g.Settings
	}
	return geodata.PolicyReader(src, g.Configured)
}

// versionEnv returns the environment of the input versions under the
// current policy.
func (g *GeodataHandler) versionEnv(p geodata.Policy) geodata.VersionEnv {
	env := g.Versions
	if env.Dirs == (geodata.Dirs{}) {
		env.Dirs = g.Volumes.Dirs
	}
	return p.VersionEnv(env)
}

// maxBBoxSqDeg returns the largest rectangle area in square degrees (the
// setting geodata.max_bbox_sq_deg); the default when the setting is missing
// or invalid.
func (g *GeodataHandler) maxBBoxSqDeg() float64 {
	if g.Settings != nil {
		if n, err := settings.ParseGeodataMaxBBoxSqDeg(g.Settings.Get(settings.GeodataMaxBBoxSqDegKey).Value); err == nil {
			return n
		}
	}
	return geodata.DefaultMaxBBoxSqDeg
}

// offered returns the features this server offers.
func (g *GeodataHandler) offered() []geodata.Feature {
	if g.Configured == nil {
		return slices.Clone(geodata.AllFeatures)
	}
	return geodata.OfferedFeatures(g.Configured)
}

// requestRun asks for a run of geodata.reconcile after an admin action left
// work pending. A failure is logged only: the action is stored, the area
// carries the manual marker, and the next run of the schedule applies it.
func (g *GeodataHandler) requestRun(ctx context.Context) {
	var err error
	if g.RequestRun != nil {
		err = g.RequestRun(ctx)
	} else {
		_, err = tasks.RequestRun(ctx, geodata.ReconcileKey, tasks.Manual)
	}
	if err != nil {
		slog.Warn("geodata: requesting a run of the area work failed", "error", err)
	}
}

// offlineSettings reads the offline map settings from g.Settings (the
// registered defaults without one).
func (g *GeodataHandler) offlineSettings() geodata.OfflineSettings {
	if g.Settings == nil {
		return geodata.OfflineSettings{}
	}
	return geodata.OfflineSettings{Source: g.Settings}
}

// offlineStorageEnv is the environment of the offline map's storage view.
func (g *GeodataHandler) offlineStorageEnv() geodata.OfflineStorageEnv {
	return geodata.OfflineStorageEnv{Store: g.Offline.Store, Legacy: g.Offline.Legacy, Settings: g.offlineSettings()}
}

// requestOfflineRun asks for a run of geodata.offline_map.
func (g *GeodataHandler) requestOfflineRun(ctx context.Context, mode tasks.RequestMode) (tasks.RequestResult, error) {
	if g.Offline.RequestRun != nil {
		return g.Offline.RequestRun(ctx, mode)
	}
	return tasks.RequestRun(ctx, geodata.OfflineMapKey, mode)
}

// requestRuns asks for the runs an admin action left work for (eff, set by
// the action after it committed): geodata.reconcile for the area's data,
// geodata.offline_map for its offline cells. A failure is logged only: the
// action is stored and the next scheduled run applies it.
func (g *GeodataHandler) requestRuns(ctx context.Context, eff geodata.ActionEffect) {
	if eff.Reconcile {
		g.requestRun(ctx)
	}
	if eff.Offline {
		if _, err := g.requestOfflineRun(ctx, tasks.Manual); err != nil {
			slog.Warn("geodata: requesting a run of the offline map failed", "error", err)
		}
	}
}

// offlineGate returns the state an area gaining offline_map is checked
// against when the written feature set has the feature (wants), else nil:
// the stores check an area only when it gains offline_map.
func (g *GeodataHandler) offlineGate(ctx context.Context, wants bool) (*geodata.OfflineGate, error) {
	if g.Offline.Gate == nil || !wants {
		return nil, nil
	}
	gate, err := g.Offline.Gate(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the offline map workers: %w", err)
	}
	return gate, nil
}

// writeGeodataError maps the errors of the geodata package to status codes:
// 404 unknown area, 409 conflicts with the area's state, 422 a request the
// rules of areas reject; anything else is logged and answered with 500.
func writeGeodataError(w http.ResponseWriter, r *http.Request, err error) {
	// An AreaError wraps ErrInvalidArea: its own code and parameters win
	// over the generic mapping below.
	if ae, ok := errors.AsType[*geodata.AreaError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ae.Code, ae.Error(), ae.Params)
		return
	}
	if fe, ok := errors.AsType[*geodata.FeatureError](err); ok {
		details := map[string]any{}
		if fe.Feature != "" {
			details["feature"] = string(fe.Feature)
		}
		if fe.Requires != "" {
			details["requires"] = string(fe.Requires)
		}
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, fe.Code, fe.Error(), details)
		return
	}
	if ce, ok := errors.AsType[*geodata.CategoryError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ce.Code, ce.Error(),
			map[string]any{"category": ce.Category})
		return
	}
	if re, ok := errors.AsType[*geodata.RequestRateError](err); ok {
		retryAfter := int(re.RetryAfter.Seconds())
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		httputil.WriteMachineError(w, http.StatusTooManyRequests, geodataErrRequestRate, re.Error(),
			map[string]any{"max_per_day": geodata.MaxAreaRequestsPerDay, "retry_after": retryAfter})
		return
	}
	type mapping struct {
		target error
		status int
		code   string
	}
	for _, m := range []mapping{
		{geodata.ErrNotFound, http.StatusNotFound, geodataErrNotFound},
		{geodata.ErrAreaExists, http.StatusConflict, geodataErrAreaExists},
		{geodata.ErrAreaWorking, http.StatusConflict, geodataErrAreaWorking},
		{geodata.ErrAreaDeleting, http.StatusConflict, geodataErrAreaDeleting},
		{geodata.ErrNothingPending, http.StatusConflict, geodataErrNothingPending},
		{geodata.ErrConfirmRequired, http.StatusUnprocessableEntity, geodataErrConfirmRequired},
		{geodata.ErrNoOSMData, http.StatusUnprocessableEntity, geodataErrNoOSMData},
		{geodata.ErrNothingToBuild, http.StatusUnprocessableEntity, geodataErrNothingToBuild},
		{geodata.ErrUnknownRegion, http.StatusUnprocessableEntity, geodataErrUnknownRegion},
		{geodata.ErrInvalidArea, http.StatusUnprocessableEntity, geodataErrInvalidArea},
		{geodata.ErrRequestNotFound, http.StatusNotFound, geodataErrRequestNotFound},
		{geodata.ErrRequestNotPending, http.StatusConflict, geodataErrRequestNotPending},
		{geodata.ErrRequestLimit, http.StatusConflict, geodataErrRequestLimit},
		{geodata.ErrRequestRate, http.StatusTooManyRequests, geodataErrRequestRate},
		{geodata.ErrRequestDuplicate, http.StatusConflict, geodataErrRequestDuplicate},
		{geodata.ErrRequestAreaMissing, http.StatusUnprocessableEntity, geodataErrAreaNotFound},
	} {
		if errors.Is(err, m.target) {
			httputil.WriteMachineError(w, m.status, m.code, publicerr.Text(err), nil)
			return
		}
	}
	slog.Error("geodata: request failed", "error", err, "method", r.Method, "path", r.URL.Path)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "internal error", r.URL.Path)
}

func writeGeodataInvalid(w http.ResponseWriter, msg string) {
	httputil.WriteMachineError(w, http.StatusBadRequest, geodataErrInvalidRequest, msg, nil)
}

// decodeGeodataBody decodes the single JSON object of a geodata API
// request (decodeJSONObjectBody); with allowEmpty an empty body leaves v
// unchanged.
func decodeGeodataBody(w http.ResponseWriter, r *http.Request, v any, allowEmpty bool) bool {
	return decodeJSONObjectBody(w, r, v, geodataMaxBody, allowEmpty)
}

// areaPathID returns the {id} path parameter; an id that cannot name an
// area is answered with 404.
func areaPathID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if !geodata.ValidID(id) {
		httputil.WriteMachineError(w, http.StatusNotFound, geodataErrNotFound, "", nil)
		return "", false
	}
	return id, true
}

// ---------------------------------------------------------------------------
// Catalogue
// ---------------------------------------------------------------------------

// GeodataCatalogEntry is one region of the catalogue.
type GeodataCatalogEntry struct {
	ID string `json:"id"`
	// Label is the default label of an area of this region (the German
	// label of a former hand-written entry, else the upstream name).
	Label string `json:"label"`
	// Name is the upstream name.
	Name string `json:"name"`
	// Continent is the id of the top-level ancestor.
	Continent string `json:"continent"`
	// Parent is the id of the parent ("" at the top level).
	Parent string          `json:"parent"`
	Class  osm.RegionClass `json:"class"`
	ISO    []string        `json:"iso"`
	BBox   geodata.BBox    `json:"bbox"`
	SizeMB int             `json:"size_mb"` // 0 = unknown
	// Installed marks a region that is an area.
	Installed bool `json:"installed"`
	// SourceMissing marks a region that no longer exists upstream: it is
	// listed to name existing areas but cannot be added.
	SourceMissing bool `json:"source_missing"`
}

// installedRegionIDs maps the ids of the areas: a catalogue region is
// installed when an area has its id.
func installedRegionIDs(areas []geodata.Area) map[string]bool {
	installed := make(map[string]bool, len(areas))
	for _, a := range areas {
		installed[a.ID] = true
	}
	return installed
}

// regionISO is the ISO codes of a region, never nil (it is a JSON array).
func regionISO(reg osm.Region) []string {
	if reg.ISO == nil {
		return []string{}
	}
	return reg.ISO
}

// GeodataUserCatalogEntry is a catalogue region as signed-in users see it
// when they pick one to request: no download size and no source state.
type GeodataUserCatalogEntry struct {
	ID string `json:"id"`
	// Label is the default label of an area of this region.
	Label string `json:"label"`
	// Name is the upstream name.
	Name string `json:"name"`
	// Continent is the id of the top-level ancestor.
	Continent string `json:"continent"`
	// Parent is the id of the parent ("" at the top level).
	Parent string          `json:"parent"`
	Class  osm.RegionClass `json:"class"`
	ISO    []string        `json:"iso"`
	BBox   geodata.BBox    `json:"bbox"`
	// Installed marks a region that is an area already; users see this in
	// GET /geodata/areas as well.
	Installed bool `json:"installed"`
	// AreaFeatures are the features that area has or is being prepared
	// for (empty when the region is no area, or its area is being
	// removed): a request must ask for at least one other.
	AreaFeatures []string `json:"area_features"`
}

// ListRequestableRegions returns the catalogue regions a user can ask for:
// those that still exist upstream, marking the ones that are areas already
// with the features of that area.
// GET /api/v1/geodata/catalog
func (g *GeodataHandler) ListRequestableRegions(w http.ResponseWriter, r *http.Request) {
	if _, ok := httputil.RequireUserID(w, r); !ok || !g.ready(w) {
		return
	}
	areas, err := geodata.ListAreas(r.Context(), g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	installed := installedRegionIDs(areas)
	// Features of an area being removed do not count (as for a request).
	features := make(map[string][]string, len(areas))
	for _, a := range areas {
		if !a.HasOp(geodata.OpDelete) {
			features[a.ID] = geodata.FeatureStrings(geodata.SortFeatures(a.Features))
		}
	}
	out := make([]GeodataUserCatalogEntry, 0, len(osm.Regions))
	for _, reg := range osm.Regions {
		if reg.SourceMissing {
			continue
		}
		fs := features[reg.ID]
		if fs == nil {
			fs = []string{}
		}
		out = append(out, GeodataUserCatalogEntry{
			ID: reg.ID, Label: reg.Label, Name: reg.Name, Continent: reg.Continent, Parent: reg.Parent,
			Class: reg.Class, ISO: regionISO(reg), BBox: geodata.RegionBBox(reg), Installed: installed[reg.ID],
			AreaFeatures: fs,
		})
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// GetCatalog returns the catalogue regions, marking those that are areas
// and those that can no longer be added (source_missing). The size is the
// remembered size of the source file when one is known, else the
// catalogue's hint (0 = unknown).
// GET /api/v1/admin/geodata/catalog
func (g *GeodataHandler) GetCatalog(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	areas, err := geodata.ListAreas(ctx, g.DB)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	sources, err := geodata.ListSources(ctx, g.DB, nil)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	installed := installedRegionIDs(areas)
	sizes := make(map[string]int64, len(sources))
	for _, s := range sources {
		if s.SizeBytes != nil && *s.SizeBytes > 0 {
			sizes[s.ID] = *s.SizeBytes
		}
	}
	out := make([]GeodataCatalogEntry, 0, len(osm.Regions))
	for _, reg := range osm.Regions {
		e := GeodataCatalogEntry{
			ID: reg.ID, Label: reg.Label, Name: reg.Name, Continent: reg.Continent, Parent: reg.Parent,
			Class: reg.Class, ISO: regionISO(reg), BBox: geodata.RegionBBox(reg),
			SizeMB: reg.SizeMB, Installed: installed[reg.ID], SourceMissing: reg.SourceMissing,
		}
		if b, ok := sizes[reg.ID]; ok {
			e.SizeMB = int(math.Ceil(float64(b) / (1 << 20)))
		}
		out = append(out, e)
	}
	httputil.WriteJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------------------
// Areas
// ---------------------------------------------------------------------------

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

// ---------------------------------------------------------------------------
// Plan
// ---------------------------------------------------------------------------

// planAreaRequest is the area part of a plan change: the body of POST
// /areas for add, of PATCH /areas/{id} for update. Fields that do not
// change the work (auto_update, ignore_disk_check, the label of a
// catalogue area or of an update) are accepted and ignored; the label of a
// rectangle add is checked as the add would check it.
type planAreaRequest struct {
	Kind            string        `json:"kind"`
	RegionID        string        `json:"region_id"`
	Label           *string       `json:"label"`
	BBox            *geodata.BBox `json:"bbox"`
	Features        []string      `json:"features"`
	Categories      *[]string     `json:"categories"`
	AutoUpdate      *bool         `json:"auto_update"`
	IgnoreDiskCheck bool          `json:"ignore_disk_check"`
	// OfflineDetail is planned as the write would take it.
	OfflineDetail *int `json:"offline_detail"`
	// ConfirmLegacyReplace is accepted and ignored: a preview stores
	// nothing (the warning offline_legacy_archive says what saving needs).
	ConfirmLegacyReplace bool `json:"confirm_legacy_replace"`
}

type planChangeRequest struct {
	Op   geodata.ChangeOp `json:"op"`
	ID   string           `json:"id"`
	Area *planAreaRequest `json:"area"`
}

type planRequest struct {
	Changes []planChangeRequest `json:"changes"`
}

// maxPlanChanges bounds one plan request.
const maxPlanChanges = 100

// Plan previews hypothetical changes: the steps per area with estimates,
// the totals per file system and whether they fit.
// POST /api/v1/admin/geodata/plan → 200 Plan; 404 unknown area; 409/422 as
// the actions would answer.
func (g *GeodataHandler) Plan(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req planRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if len(req.Changes) == 0 || len(req.Changes) > maxPlanChanges {
		writeGeodataInvalid(w, fmt.Sprintf("changes must hold 1 to %d entries", maxPlanChanges))
		return
	}
	ctx := r.Context()
	changes := make([]geodata.PlanChange, 0, len(req.Changes))
	for _, c := range req.Changes {
		pc := geodata.PlanChange{Op: c.Op, ID: c.ID}
		if c.Area != nil {
			pc.Area = &geodata.PlanAreaInput{
				Kind: c.Area.Kind, RegionID: c.Area.RegionID, Features: c.Area.Features, Categories: c.Area.Categories,
				OfflineDetail: c.Area.OfflineDetail,
			}
		}
		switch c.Op {
		case geodata.ChangeAdd:
			if pc.Area == nil {
				writeGeodataInvalid(w, "an add change needs area")
				return
			}
			switch pc.Area.Kind {
			case geodata.AreaKindBBox:
				// The plan names a new rectangle new-<n>; an id or a region
				// of the request plays no part.
				pc.Area.RegionID = ""
				pc.Area.BBox = c.Area.BBox
				if c.Area.Label != nil {
					pc.Area.Label = *c.Area.Label
				}
			case "", geodata.AreaKindCatalog:
				if pc.Area.RegionID == "" {
					pc.Area.RegionID = c.ID
				}
				if _, err := offeredRegion(pc.Area.RegionID); err != nil {
					writeGeodataError(w, r, err)
					return
				}
			default:
				httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrInvalidArea,
					fmt.Sprintf("kind must be %q or %q", geodata.AreaKindCatalog, geodata.AreaKindBBox), nil)
				return
			}
			pc.ID = ""
			if err := g.checkPlanFeatures(ctx, pc.Area.Features, ""); err != nil {
				writeGeodataError(w, r, err)
				return
			}
		case geodata.ChangeUpdate:
			if pc.Area != nil && pc.Area.Features != nil {
				if err := g.checkPlanFeatures(ctx, pc.Area.Features, c.ID); err != nil {
					writeGeodataError(w, r, err)
					return
				}
			}
		case geodata.ChangeRemove, geodata.ChangeRefresh, geodata.ChangeRedownload,
			geodata.ChangeRebuild, geodata.ChangeReimport, geodata.ChangeRetry:
		default:
			writeGeodataInvalid(w, fmt.Sprintf("unknown change %q", c.Op))
			return
		}
		if c.Op != geodata.ChangeAdd && !geodata.ValidID(pc.ID) {
			writeGeodataError(w, r, geodata.ErrNotFound)
			return
		}
		changes = append(changes, pc)
	}
	plan, err := geodata.BuildPlan(ctx, g.planEnv(), changes)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, plan)
}

// checkPlanFeatures refuses features this server does not offer, as adding
// or editing the area would: for an existing area only the features it does
// not have yet.
func (g *GeodataHandler) checkPlanFeatures(ctx context.Context, keys []string, areaID string) error {
	fs, err := geodata.ParseFeatures(keys)
	if err != nil {
		return err
	}
	if g.Configured == nil {
		return nil
	}
	if areaID != "" {
		cur, err := geodata.GetArea(ctx, g.DB, areaID)
		if err != nil {
			return err
		}
		fs = slices.DeleteFunc(fs, cur.HasFeature)
	}
	return geodata.CheckOffered(fs, g.Configured)
}

// ---------------------------------------------------------------------------
// Storage and defaults
// ---------------------------------------------------------------------------

// GeodataStorageView is the body of GET /storage: the storage summary and
// whether the existing installation was adopted into areas (false: the
// routes that change areas answer 409 adoption_pending).
type GeodataStorageView struct {
	geodata.StorageSummary
	Adopted bool `json:"adopted"`
}

// GetStorage summarises where the geodata space goes.
// GET /api/v1/admin/geodata/storage
func (g *GeodataHandler) GetStorage(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	ctx := r.Context()
	if g.InventoryPass != nil {
		// Files copied by hand or left by a killed run appear in the
		// listing; a failed pass leaves the rows as they are.
		if _, err := g.InventoryPass.RunIfDue(ctx); err != nil {
			slog.Warn("geodata: inventory pass failed", "error", err)
		}
	}
	s, err := geodata.Storage(ctx, g.DB, g.Volumes)
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	if err := geodata.AnnotateIntermediateRequests(ctx, g.DB, s.Intermediate); err != nil {
		writeGeodataError(w, r, err)
		return
	}
	off, err := geodata.LoadOfflineStorage(ctx, g.DB, g.offlineStorageEnv())
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	s.Offline = &off
	adopted, err := g.adopted(ctx)
	if err != nil {
		writeGeodataError(w, r, fmt.Errorf("read geodata adoption: %w", err))
		return
	}
	httputil.WriteJSON(w, http.StatusOK, GeodataStorageView{StorageSummary: s, Adopted: adopted})
}

// defaults returns the effective server standard for new areas, restricted
// to the features this server offers.
func (g *GeodataHandler) defaults() geodata.Defaults {
	var raw string
	if g.Settings != nil {
		raw = g.Settings.Get(geodata.DefaultsKey).Value
	}
	return g.defaultsFrom(raw)
}

// defaultsFrom returns the server standard a stored geodata.defaults value
// gives, restricted to the features this server offers; the built-in
// default when the value is missing or invalid.
func (g *GeodataHandler) defaultsFrom(raw string) geodata.Defaults {
	offered := g.offered()
	if d, err := geodata.ParseDefaults(raw, offered); err == nil {
		return d
	}
	d, _ := geodata.ParseDefaults(settings.DefaultGeodataDefaults, offered)
	return d
}

// geodataDefaultsView is the body of GET/PUT /defaults: the server
// standard for new areas, the stored derived data policy, whether the
// cluster can build segments, and the policy values offered.
type geodataDefaultsView struct {
	Features       []string `json:"features"`
	AutoUpdate     bool     `json:"auto_update"`
	DerivedRebuild string   `json:"derived_rebuild"`
	BRouterMode    string   `json:"brouter_mode"`
	// SegmentBuild is the segment build capability the geodata workers
	// recorded: available only when every geodata worker seen within a week
	// can build, and build is offered only then. workers lists them. A
	// stored build stays stored when it is not; the segment step then fails
	// its cells with build_unavailable.
	SegmentBuild geodata.SegmentBuildState `json:"segment_build"`
	Offered      geodataDefaultsOffered    `json:"offered"`
}

// geodataDefaultsOffered are the values the policy settings accept, and the
// combinations of them not accepted together (each value of a pair is
// offered on its own).
type geodataDefaultsOffered struct {
	DerivedRebuild []string                     `json:"derived_rebuild"`
	BRouterMode    []string                     `json:"brouter_mode"`
	Excluded       []settings.GeodataPolicyPair `json:"excluded"`
}

// geodataDefaultsUpdate is the body of PUT /defaults. Every field is
// optional; offered is read-only and ignored.
type geodataDefaultsUpdate struct {
	Features       []string        `json:"features"`
	AutoUpdate     *bool           `json:"auto_update"`
	DerivedRebuild *string         `json:"derived_rebuild"`
	BRouterMode    *string         `json:"brouter_mode"`
	Offered        json.RawMessage `json:"offered"`
}

func (g *GeodataHandler) defaultsView(ctx context.Context) (geodataDefaultsView, error) {
	d := g.defaults()
	p := g.policyReader()()
	build, err := geodata.ReadSegmentBuild(ctx, g.DB)
	if err != nil {
		return geodataDefaultsView{}, err
	}
	return geodataDefaultsView{
		Features:       geodata.FeatureStrings(d.Features),
		AutoUpdate:     d.AutoUpdate,
		DerivedRebuild: p.DerivedRebuild,
		BRouterMode:    p.BRouterMode,
		SegmentBuild:   build,
		Offered: geodataDefaultsOffered{
			DerivedRebuild: geodata.DerivedRebuildOffered(),
			BRouterMode:    geodata.BRouterModesOffered(build.Available),
			Excluded:       geodata.PolicyExclusions(build.Available),
		},
	}, nil
}

// writeDefaults answers with the defaults view.
func (g *GeodataHandler) writeDefaults(w http.ResponseWriter, r *http.Request) {
	v, err := g.defaultsView(r.Context())
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, v)
}

// GetDefaults returns the server standard for new areas, the stored derived
// data policy, the recorded segment build capability of the cluster and the
// values offered.
// GET /api/v1/admin/geodata/defaults
func (g *GeodataHandler) GetDefaults(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	g.writeDefaults(w, r)
}

// writeNotOffered answers 422 value_not_offered for a policy value this
// server does not offer.
func writeNotOffered(w http.ResponseWriter, field, value string, err error) {
	httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrValueNotOffered, publicerr.Text(err),
		map[string]any{"field": field, "value": value})
}

// PutDefaults stores the fields given: the server standard for new areas
// (a field left out keeps its stored value; the features must be offered
// by this server and include their requirements) and the policy settings
// (only offered values, and only combinations offered together: a policy
// field left out counts with its stored value; build only when the cluster
// can build segments, see geodataDefaultsView.SegmentBuild). The stored
// values are read and written in one settings write, so two concurrent
// requests neither lose a change nor store a combination the rules refuse;
// the generic settings route applies the same rules (geodata.PolicyError).
// PUT /api/v1/admin/geodata/defaults → 200 defaults; 422 rules,
// value_not_offered (details.field names the setting) or
// value_combination_not_offered (details.derived_rebuild,
// details.brouter_mode name the combination).
func (g *GeodataHandler) PutDefaults(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	var req geodataDefaultsUpdate
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	var fs []geodata.Feature
	if req.Features != nil {
		var err error
		if fs, err = geodata.ValidateFeatures(req.Features, g.Configured); err != nil {
			writeGeodataError(w, r, err)
			return
		}
	}
	if req.DerivedRebuild != nil {
		if err := geodata.CheckDerivedRebuild(*req.DerivedRebuild); err != nil {
			writeNotOffered(w, "derived_rebuild", *req.DerivedRebuild, err)
			return
		}
	}
	if req.BRouterMode != nil {
		if err := geodata.CheckBRouterMode(*req.BRouterMode); err != nil {
			writeNotOffered(w, "brouter_mode", *req.BRouterMode, err)
			return
		}
	}
	if g.Settings == nil {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodataErrSettingsMissing,
			"the settings store is not available", nil)
		return
	}
	_, err := g.Settings.Update(r.Context(), middleware.GetUserID(r.Context()),
		func(cur settings.Current) (map[string]*string, error) {
			updates := map[string]*string{}
			if req.Features != nil || req.AutoUpdate != nil {
				d := g.defaultsFrom(cur(geodata.DefaultsKey))
				if req.Features != nil {
					d.Features = fs
				}
				if req.AutoUpdate != nil {
					d.AutoUpdate = *req.AutoUpdate
				}
				raw, err := json.Marshal(struct {
					Features   []string `json:"features"`
					AutoUpdate bool     `json:"auto_update"`
				}{geodata.FeatureStrings(d.Features), d.AutoUpdate})
				if err != nil {
					return nil, err
				}
				value := string(raw)
				updates[geodata.DefaultsKey] = &value
			}
			if req.DerivedRebuild != nil {
				updates[geodata.DerivedRebuildKey] = req.DerivedRebuild
			}
			if req.BRouterMode != nil {
				updates[geodata.BRouterModeKey] = req.BRouterMode
			}
			return updates, nil
		})
	if pe, ok := errors.AsType[*geodata.PolicyError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, pe.Code, pe.Error(), pe.Params)
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.writeDefaults(w, r)
}

// ---------------------------------------------------------------------------
// Cleanup
// ---------------------------------------------------------------------------

// cleanupRequest is the body of POST /cleanup.
type cleanupRequest struct {
	Kind    string   `json:"kind"`
	Cells   []string `json:"cells"`
	Confirm bool     `json:"confirm"`
}

// cleanupRequested is the 202 body of POST /cleanup.
type cleanupRequested struct {
	Requested int `json:"requested"`
}

// Cleanup asks the next reconcile run to delete cells of one kind that no
// area needs. Every cell must be a valid id of the kind, have a row and be
// desired by no area; the run checks again before it deletes.
// POST /api/v1/admin/geodata/cleanup {kind, cells, confirm: true} → 202
// {requested}; 422 confirm_required, cells_required for an empty list, or
// invalid_cell, wrong_kind, no_row, desired with details.cell naming the
// first refused cell; 409 adoption pending.
func (g *GeodataHandler) Cleanup(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req cleanupRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if !req.Confirm {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrConfirmRequired,
			"deleting cells deletes their files; confirm with \"confirm\": true", nil)
		return
	}
	if len(req.Cells) == 0 {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupCellsRequired,
			"cells must name at least one cell", map[string]any{"kind": req.Kind})
		return
	}
	n, err := geodata.RequestCellCleanup(r.Context(), g.DB, geodata.CellKind(req.Kind), req.Cells)
	if ce, ok := errors.AsType[*geodata.CleanupError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ce.Code, ce.Error(),
			map[string]any{"cell": ce.Cell, "kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRun(r.Context())
	httputil.WriteJSON(w, http.StatusAccepted, cleanupRequested{Requested: n})
}

// withdrawCleanupRequest is the body of DELETE /cleanup.
type withdrawCleanupRequest struct {
	Kind  string   `json:"kind"`
	Cells []string `json:"cells"`
}

// cleanupWithdrawn is the 200 body of DELETE /cleanup.
type cleanupWithdrawn struct {
	Withdrawn int `json:"withdrawn"`
}

// WithdrawCleanup takes back cleanup requests of cells of one kind that
// the reconcile run has not carried out yet. Cells without a request are
// skipped.
// DELETE /api/v1/admin/geodata/cleanup {kind, cells} → 200 {withdrawn};
// 422 cells_required for an empty list, invalid_cell or wrong_kind with
// details.cell; 409 adoption pending.
func (g *GeodataHandler) WithdrawCleanup(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req withdrawCleanupRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if len(req.Cells) == 0 {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupCellsRequired,
			"cells must name at least one cell", map[string]any{"kind": req.Kind})
		return
	}
	n, err := geodata.WithdrawCellCleanup(r.Context(), g.DB, geodata.CellKind(req.Kind), req.Cells)
	if ce, ok := errors.AsType[*geodata.CleanupError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, ce.Code, ce.Error(),
			map[string]any{"cell": ce.Cell, "kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, cleanupWithdrawn{Withdrawn: n})
}

// cleanupIntermediateRequest is the body of POST /cleanup-intermediate.
// Count and Bytes are what the storage view showed the admin; they go
// together.
type cleanupIntermediateRequest struct {
	Kind    string `json:"kind"`
	Confirm bool   `json:"confirm"`
	Count   *int64 `json:"count"`
	Bytes   *int64 `json:"bytes"`
}

// cleanupIntermediateRequested is the 202 body of POST
// /cleanup-intermediate: the listing the request recorded.
type cleanupIntermediateRequested struct {
	Kind  string `json:"kind"`
	Count int64  `json:"count"`
	Bytes int64  `json:"bytes"`
}

// CleanupIntermediate asks the next reconcile run to delete the
// intermediate files of one kind (source, filtered or dem_source) that are
// listed now. The run deletes only those of them still listed then and
// reports the difference. With count and bytes (what the admin confirmed)
// the current listing must match.
// POST /api/v1/admin/geodata/cleanup-intermediate {kind, confirm: true,
// count?, bytes?} → 202 {kind, count, bytes}; 422 confirm_required,
// wrong_kind with details.kind for a kind that cannot be deleted,
// nothing_to_delete; 409 listing_changed with details {kind, count, bytes}
// of the current listing, adoption pending; 400 count without bytes or
// the other way round.
func (g *GeodataHandler) CleanupIntermediate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req cleanupIntermediateRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	if !req.Confirm {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrConfirmRequired,
			"deleting intermediate files cannot be undone; confirm with \"confirm\": true", nil)
		return
	}
	if (req.Count == nil) != (req.Bytes == nil) {
		writeGeodataInvalid(w, "count and bytes go together")
		return
	}
	var confirmed *geodata.IntermediateListing
	if req.Count != nil {
		confirmed = &geodata.IntermediateListing{Count: *req.Count, Bytes: *req.Bytes}
	}
	got, err := geodata.RequestIntermediateCleanup(r.Context(), g.DB, g.Volumes.Dirs, req.Kind, confirmed)
	if errors.Is(err, geodata.ErrUnknownIntermediate) {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupWrongKind, publicerr.Text(err),
			map[string]any{"kind": req.Kind})
		return
	}
	if le, ok := errors.AsType[*geodata.IntermediateListingError](err); ok {
		status := http.StatusConflict
		if le.Code == geodata.CleanupNothingToDelete {
			status = http.StatusUnprocessableEntity
		}
		httputil.WriteMachineError(w, status, le.Code, le.Error(),
			map[string]any{"kind": le.Kind, "count": le.Current.Count, "bytes": le.Current.Bytes})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.requestRun(r.Context())
	httputil.WriteJSON(w, http.StatusAccepted, cleanupIntermediateRequested{Kind: req.Kind, Count: got.Count, Bytes: got.Bytes})
}

// withdrawIntermediateRequest is the body of DELETE /cleanup-intermediate.
type withdrawIntermediateRequest struct {
	Kind string `json:"kind"`
}

// intermediateWithdrawn is the 200 body of DELETE /cleanup-intermediate.
type intermediateWithdrawn struct {
	Kind      string `json:"kind"`
	Withdrawn bool   `json:"withdrawn"`
}

// WithdrawCleanupIntermediate takes back the pending request to delete an
// intermediate kind.
// DELETE /api/v1/admin/geodata/cleanup-intermediate {kind} → 200 {kind,
// withdrawn} (false: there was no request); 422 wrong_kind with
// details.kind; 409 adoption pending.
func (g *GeodataHandler) WithdrawCleanupIntermediate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req withdrawIntermediateRequest
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	ok, err := geodata.WithdrawIntermediateCleanup(r.Context(), g.DB, req.Kind)
	if errors.Is(err, geodata.ErrUnknownIntermediate) {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodata.CleanupWrongKind, publicerr.Text(err),
			map[string]any{"kind": req.Kind})
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, intermediateWithdrawn{Kind: req.Kind, Withdrawn: ok})
}

// ---------------------------------------------------------------------------
// Offline map
// ---------------------------------------------------------------------------

// offlineUpdateRequest is the body of POST /offline/update.
type offlineUpdateRequest struct {
	// DryRun sizes the move without starting it.
	DryRun bool `json:"dry_run"`
}

// OfflineRunView is the answer of a requested offline map run.
type OfflineRunView struct {
	// Status is tasks.StatusRequested or tasks.StatusQueuedAfterCurrent.
	Status string `json:"status"`
}

// writeOfflineError maps the errors of the offline map actions.
func writeOfflineError(w http.ResponseWriter, r *http.Request, err error) {
	if ue, ok := errors.AsType[*geodata.OfflineUpstreamError](err); ok {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodata.CodeOfflineUpstreamUnavailable,
			"the upstream build host could not be read", map[string]any{"reason": ue.Reason})
		return
	}
	if mm, ok := errors.AsType[*offlinemap.SchemaMismatchError](err); ok {
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineSchemaMismatch,
			"the newest build has a tile schema this version does not render",
			map[string]any{"schema": mm.Version.Raw, "supported_major": mm.Supported})
		return
	}
	switch {
	case errors.Is(err, geodata.ErrOfflineNothingDesired):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineNothingDesired,
			"no area has the offline map", nil)
	case errors.Is(err, geodata.ErrOfflineNothingFailed):
		httputil.WriteMachineError(w, http.StatusConflict, geodata.CodeOfflineNothingFailed,
			"no cell of the offline map failed", nil)
	default:
		if _, ok := tasks.AsError(err); ok {
			writeTasksError(w, r, err)
			return
		}
		writeGeodataError(w, r, err)
	}
}

// OfflineUpdate moves the whole offline map to the newest build (the newest
// served Monday build while one is served), or with dry_run sizes that move
// without starting it.
// Without dry_run the move is requested only when it can start (the
// target build resolves, is served and has the supported tile schema); a
// move that cannot start answers as the dry run would and stores nothing.
// POST /api/v1/admin/geodata/offline/update {} → 202 {status};
// {"dry_run": true} → 200 {to_build, cells, bytes}; 409
// offline_nothing_desired; 503 offline_upstream_unavailable {reason}, 409
// offline_schema_mismatch {schema, supported_major}.
func (g *GeodataHandler) OfflineUpdate(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req offlineUpdateRequest
	if !decodeGeodataBody(w, r, &req, true) {
		return
	}
	ctx := r.Context()
	if req.DryRun {
		est, err := geodata.EstimateOfflineMove(ctx, g.DB, g.Offline.Upstream)
		if err != nil {
			writeOfflineError(w, r, err)
			return
		}
		httputil.WriteJSON(w, http.StatusOK, est)
		return
	}
	if err := geodata.RequestOfflineMove(ctx, g.DB, g.Offline.Upstream); err != nil {
		writeOfflineError(w, r, err)
		return
	}
	res, err := g.requestOfflineRun(ctx, tasks.Manual)
	if err != nil {
		// The request is stored: the next scheduled run starts the move.
		writeOfflineError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, OfflineRunView{Status: res.Status})
}

// OfflineRetry retries the failed cells of the offline map ("Erneut
// versuchen"): it clears the errors of every cell no run holds
// (geodata.RetryOfflineCells) and requests a manual run.
// POST /api/v1/admin/geodata/offline/retry {} → 202 {status}; 409
// offline_nothing_failed.
func (g *GeodataHandler) OfflineRetry(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	if !g.requireAdopted(w, r) {
		return
	}
	var req struct{}
	if !decodeGeodataBody(w, r, &req, true) {
		return
	}
	ctx := r.Context()
	if err := geodata.RetryOfflineCells(ctx, g.DB); err != nil {
		writeOfflineError(w, r, err)
		return
	}
	res, err := g.requestOfflineRun(ctx, tasks.Manual)
	if err != nil {
		writeOfflineError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusAccepted, OfflineRunView{Status: res.Status})
}
