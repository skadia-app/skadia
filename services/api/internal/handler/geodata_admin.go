package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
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
// caller applies RequireAdmin and then the admin purpose).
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
