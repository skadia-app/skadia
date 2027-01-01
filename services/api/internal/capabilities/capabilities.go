package capabilities

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

const (
	KeyDeploymentProfile           = "deployment_profile"
	KeyStorageMode                 = "storage_mode"
	KeyStorageBackend              = "storage_backend"
	KeyLibraryPaths                = "library_paths"
	KeyLibrarySchemas              = "library_schemas"
	KeyLibrarySync                 = "library_sync"
	KeyImportPathEnabled           = "import_path_enabled"
	KeyDirectUploadLifecycle       = "direct_upload_lifecycle"
	KeyRoutePhotoMedia             = "route_photo_media"
	KeyGDPRArtifacts               = "gdpr_artifacts"
	KeyOSMImport                   = "osm_import"
	KeyOSMEnrichment               = "osm_enrichment"
	KeyBRouter                     = "brouter"
	KeyBRouterSegmentDownload      = "brouter_segment_download"
	KeyBRouterSegmentBuild         = "brouter_segment_build"
	KeyBadRouter                   = "badrouter"
	KeyRouting                     = "routing"
	KeyRoutingTiles                = "routing_tiles"
	KeyDEMCorrection               = "dem_correction"
	KeyCoverage                    = "coverage"
	KeyCoverageTiles               = "coverage_tiles"
	KeySystemLayersVector          = "system_layers_vector"
	KeySystemLayersCoverage        = "system_layers_coverage"
	KeyOfflineMap                  = "offline_map"
	KeyGeoPOIEnrichment            = "geo_poi_enrichment"
	KeySurfaceEnrichment           = "surface_enrichment"
	KeyActivityTrackSummaryGeo     = "activity_track_summary_geo"
	KeyActivityTrackSummarySurface = "activity_track_summary_surface"
	KeySegments                    = "segments"
	KeySegmentVersionWorkflow      = "segment_version_workflow"
	KeySegmentRecompute            = "segment_recompute"
	KeySegmentPublish              = "segment_publish"
	KeySegmentOSMLiftImport        = "segment_osm_lift_import"
	KeySegmentEnrichmentSuggest    = "segment_enrichment_suggest"
	KeyOSMLiftSnap                 = "osm_lift_snap"
	KeyIsochrone                   = "isochrone"
	KeyRouteSuggestion             = "route_suggestion"
	KeyLocalPOISearch              = "local_poi_search"
	KeyMLService                   = "ml_service"
	KeyDocumentML                  = "document_ml"
	KeyPhotoEmbeddings             = "photo_embeddings"
	KeyPhotoEmbeddingStorageAccess = "photo_embedding_storage_access"
	KeyAIAgent                     = "ai_agent"

	ReasonCoreProfile        = "core_profile"
	ReasonMissingArtifacts   = "missing_artifacts"
	ReasonMissingProfiles    = "missing_profiles"
	ReasonMissingService     = "missing_service"
	ReasonStorageUnavailable = "storage_unavailable"
	ReasonS3Storage          = "s3_storage"
	ReasonNotConfigured      = "not_configured"
	// ReasonCheckFailed: whether the feature is available could not be read.
	// It says nothing about what is installed, so nobody may treat it as
	// missing data.
	ReasonCheckFailed = "check_failed"
)

var canonicalKeys = []string{
	KeyDeploymentProfile,
	KeyStorageMode,
	KeyStorageBackend,
	KeyLibraryPaths,
	KeyLibrarySchemas,
	KeyLibrarySync,
	KeyImportPathEnabled,
	KeyDirectUploadLifecycle,
	KeyRoutePhotoMedia,
	KeyGDPRArtifacts,
	KeyOSMImport,
	KeyOSMEnrichment,
	KeyBRouter,
	KeyBRouterSegmentDownload,
	KeyBRouterSegmentBuild,
	KeyBadRouter,
	KeyRouting,
	KeyRoutingTiles,
	KeyDEMCorrection,
	KeyCoverage,
	KeyCoverageTiles,
	KeySystemLayersVector,
	KeySystemLayersCoverage,
	KeyOfflineMap,
	KeyGeoPOIEnrichment,
	KeySurfaceEnrichment,
	KeyActivityTrackSummaryGeo,
	KeyActivityTrackSummarySurface,
	KeySegments,
	KeySegmentVersionWorkflow,
	KeySegmentRecompute,
	KeySegmentPublish,
	KeySegmentOSMLiftImport,
	KeySegmentEnrichmentSuggest,
	KeyOSMLiftSnap,
	KeyIsochrone,
	KeyRouteSuggestion,
	KeyLocalPOISearch,
	KeyMLService,
	KeyDocumentML,
	KeyPhotoEmbeddings,
	KeyPhotoEmbeddingStorageAccess,
	KeyAIAgent,
}

var validKeys = func() map[string]struct{} {
	out := make(map[string]struct{}, len(canonicalKeys))
	for _, key := range canonicalKeys {
		out[key] = struct{}{}
	}
	return out
}()

// FeatureState is the canonical capability contract. configured says the
// deployment profile/storage mode intends to expose the feature; available says
// the runtime artifacts or services needed for it are present right now.
type FeatureState struct {
	Configured bool   `json:"configured"`
	Available  bool   `json:"available"`
	Reason     string `json:"reason,omitempty"`
}

// Capabilities describes deployment, storage, feature states, and legacy
// boolean fields kept for older frontend callers.
type Capabilities struct {
	DeploymentProfile       string                  `json:"deployment_profile"`
	DeploymentProfileSource string                  `json:"deployment_profile_source"`
	StorageMode             string                  `json:"storage_mode"`
	StorageBackend          string                  `json:"storage_backend"`
	Features                map[string]FeatureState `json:"features"`

	Routing                     bool `json:"routing"`
	BRouter                     bool `json:"brouter"`
	BadRouter                   bool `json:"badrouter"`
	OfflineMap                  bool `json:"offline_map"`
	SurfaceEnrich               bool `json:"surface_enrichment"`
	DEMCorrection               bool `json:"dem_correction"`
	Isochrone                   bool `json:"isochrone"`
	RouteSuggestion             bool `json:"route_suggestion"`
	MLService                   bool `json:"ml_service"`
	ImportPathEnabled           bool `json:"import_path_enabled"`
	Coverage                    bool `json:"coverage"`
	CoverageTiles               bool `json:"coverage_tiles"`
	PhotoEmbeddings             bool `json:"photo_embeddings"`
	PhotoEmbeddingStorageAccess bool `json:"photo_embedding_storage_access"`

	// GeodataVersion is the geodata version (server setting geodata.version):
	// it changes with every change of the OSM tables or the geodata files,
	// and clients append it to tile requests. It is never cached: the
	// capabilities handler reads it per request. Nil when it could not be
	// read.
	GeodataVersion *int64 `json:"geodata_version,omitempty"`
}

// RuntimeProbeState contains runtime artifact/service checks before profile and
// storage policy are applied.
type RuntimeProbeState struct {
	SurfaceEnrich bool
	// MapDataCheckFailed: the database did not say whether it holds map data.
	// SurfaceEnrich is false then without meaning that there is none.
	MapDataCheckFailed bool
	BRouter            bool
	BadRouter          bool
	BadRouterTiles     bool
	BadRouterProfiles  bool
	DEMCorrection      bool
	OfflineMap         bool
	Coverage           bool
	CoverageTiles      bool
	MLService          bool
	MLLocalStorageRead bool
	MLS3StorageRead    bool
}

type DetectInput struct {
	DeploymentProfile           string
	DeploymentProfileSrc        string
	StorageMode                 string
	StorageBackend              string
	BRouterURL                  string
	TileDir                     string
	PMTilesDir                  string
	CoverageDir                 string
	BadRouterProfilesKnown      bool
	BadRouterProfilesConfigured bool
	BadRouterProfilesAvailable  bool
	BadRouterProfilesReason     string
	ImportAllowedDirs           []string
	ImportPathEnabledHint       bool
	MLProbeVersion              uint64
}

func (in DetectInput) normalized() DetectInput {
	if in.DeploymentProfile == "" {
		in.DeploymentProfile = "full"
	}
	if in.DeploymentProfileSrc == "" {
		in.DeploymentProfileSrc = "implicit_legacy"
	}
	if in.StorageBackend == "" {
		in.StorageBackend = "local"
	}
	if in.StorageMode == "" {
		if in.StorageBackend == "s3" {
			in.StorageMode = "s3-external"
		} else {
			in.StorageMode = "local"
		}
	}
	return in
}

func (in DetectInput) CacheKey() string {
	in = in.normalized()
	parts := []string{
		"profile=" + in.DeploymentProfile,
		"profile_source=" + in.DeploymentProfileSrc,
		"storage_mode=" + in.StorageMode,
		"storage_backend=" + in.StorageBackend,
		"brouter_url=" + in.BRouterURL,
		"tile_dir=" + in.TileDir,
		"pmtiles_dir=" + in.PMTilesDir,
		"coverage_dir=" + in.CoverageDir,
		"badrouter_profiles_known=" + strconvFormatBool(in.BadRouterProfilesKnown),
		"badrouter_profiles_configured=" + strconvFormatBool(in.BadRouterProfilesConfigured),
		"badrouter_profiles_available=" + strconvFormatBool(in.BadRouterProfilesAvailable),
		"badrouter_profiles_reason=" + in.BadRouterProfilesReason,
		"ml_probe=" + strconvFormatUint(in.MLProbeVersion),
	}
	dirs := append([]string(nil), in.ImportAllowedDirs...)
	sort.Strings(dirs)
	parts = append(parts, "import_dirs="+strings.Join(dirs, "\x1f"))
	if in.ImportPathEnabledHint {
		parts = append(parts, "import_path_hint=true")
	}
	return strings.Join(parts, "\x1e")
}

func strconvFormatUint(v uint64) string {
	if v == 0 {
		return "0"
	}
	const digits = "0123456789"
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}

func strconvFormatBool(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func ValidKey(key string) bool {
	_, ok := validKeys[key]
	return ok
}

func ValidKeysSorted() []string {
	out := append([]string(nil), canonicalKeys...)
	sort.Strings(out)
	return out
}

func (c *Capabilities) ApplyLegacyBooleans() {
	c.Routing = c.FeatureEnabled(KeyRouting)
	c.BRouter = c.FeatureEnabled(KeyBRouter)
	c.BadRouter = c.FeatureEnabled(KeyBadRouter)
	c.OfflineMap = c.FeatureEnabled(KeyOfflineMap)
	c.SurfaceEnrich = c.FeatureEnabled(KeySurfaceEnrichment)
	c.DEMCorrection = c.FeatureEnabled(KeyDEMCorrection)
	c.Isochrone = c.FeatureEnabled(KeyIsochrone)
	c.RouteSuggestion = c.FeatureEnabled(KeyRouteSuggestion)
	c.MLService = c.FeatureEnabled(KeyMLService)
	c.ImportPathEnabled = c.FeatureEnabled(KeyImportPathEnabled)
	c.Coverage = c.FeatureEnabled(KeyCoverage)
	c.CoverageTiles = c.FeatureEnabled(KeyCoverageTiles)
	c.PhotoEmbeddings = c.FeatureEnabled(KeyPhotoEmbeddings)
	c.PhotoEmbeddingStorageAccess = c.FeatureEnabled(KeyPhotoEmbeddingStorageAccess)
}

// loadedRouterFeatureKeys are the features a loaded unified router provides
// on its own, independent of the runtime artifact probes.
var loadedRouterFeatureKeys = []string{
	KeyBadRouter,
	KeyRouting,
	KeyRoutingTiles,
	KeyIsochrone,
	KeyRouteSuggestion,
}

// ApplyLoadedRouter marks the routing features that a loaded unified router
// provides as available, as long as the deployment profile configures them,
// and re-derives the legacy booleans. Call it only on a private copy, such as
// the result of Detect.
func (c *Capabilities) ApplyLoadedRouter() {
	for _, key := range loadedRouterFeatureKeys {
		state, ok := c.Features[key]
		if ok && state.Configured {
			state.Available = true
			state.Reason = ""
			c.Features[key] = state
		}
	}
	c.ApplyLegacyBooleans()
}

func (c Capabilities) FeatureEnabled(key string) bool {
	state, ok := c.Features[key]
	return ok && state.Configured && state.Available
}

// Clone returns a deep copy that shares no mutable state with c. Features and
// GeodataVersion are the reference-typed fields; FeatureState holds only
// value fields.
func (c Capabilities) Clone() Capabilities {
	out := c
	out.Features = maps.Clone(c.Features)
	if c.GeodataVersion != nil {
		v := *c.GeodataVersion
		out.GeodataVersion = &v
	}
	return out
}

const cacheTTL = 60 * time.Second

var (
	cacheMu sync.Mutex
	cache   = map[string]cachedCapabilities{}
)

type cachedCapabilities struct {
	caps    Capabilities
	expires time.Time
}

func InvalidateCache() {
	cacheMu.Lock()
	cache = map[string]cachedCapabilities{}
	cacheMu.Unlock()
}

// detectCacheKey extends the input key with whether database probes run.
// A result detected without a pool reports every database-backed feature as
// missing, so it must never be served to callers that probe the database.
func detectCacheKey(input DetectInput, dbProbes bool) string {
	return input.CacheKey() + "\x1edb_probes=" + strconvFormatBool(dbProbes)
}

// Detect returns the capabilities for input, served from a short-lived
// process-wide cache. Every result is a private deep copy: callers may mutate
// it (for example to apply request-local overrides) without affecting the
// cached entry or other goroutines. Results detected with and without a
// database pool are cached separately. A failed check of the map data is not
// cached, so that the next caller looks again.
func Detect(ctx context.Context, pool *pgxpool.Pool, input DetectInput) Capabilities {
	input = input.normalized()
	key := detectCacheKey(input, pool != nil)
	cacheMu.Lock()
	if cached, ok := cache[key]; ok && time.Now().Before(cached.expires) {
		caps := cached.caps.Clone()
		cacheMu.Unlock()
		return caps
	}
	cacheMu.Unlock()

	runtime := probeRuntime(ctx, pool, input)
	caps := BuildFromRuntime(input, runtime)

	cacheMu.Lock()
	if ctx.Err() == nil && !runtime.MapDataCheckFailed {
		cache[key] = cachedCapabilities{caps: caps.Clone(), expires: time.Now().Add(cacheTTL)}
	}
	cacheMu.Unlock()
	return caps
}

func probeRuntime(ctx context.Context, pool *pgxpool.Pool, input DetectInput) RuntimeProbeState {
	var runtime RuntimeProbeState
	// Everyone gets the cached result, so it must not depend on who asks first.
	// An account and a guest read the map data themselves; work for a purpose
	// of the instance may lack that right.
	if _, viewer := dbaccount.Viewer(ctx); !viewer {
		ctx = dbaccount.System(ctx, dbaccount.Maps)
	}
	if pool != nil {
		err := pool.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM osm_ways WHERE highway IS NOT NULL LIMIT 1)").Scan(&runtime.SurfaceEnrich)
		pgErr, ok := errors.AsType[*pgconn.PgError](err)
		noTable := ok && pgErr.Code == "42P01" // undefined_table
		if err != nil && !noTable {
			slog.Warn("capabilities: looking for map data failed", "error", err)
			runtime.MapDataCheckFailed = true
		}
		var hasDEM bool
		if err := pool.QueryRow(ctx,
			"SELECT EXISTS(SELECT 1 FROM dem.raster_tiles LIMIT 1)").Scan(&hasDEM); err == nil && hasDEM {
			runtime.DEMCorrection = true
		}
	}

	if input.BRouterURL != "" {
		client := &http.Client{Timeout: 2 * time.Second}
		if brouterServiceAvailable(ctx, client, input.BRouterURL) {
			runtime.BRouter = true
		}
	}
	// The offline map is served by the API's tile router: a published
	// overview (read from the database, so every instance agrees) or a valid
	// legacy archive in the tiles directory. The tile server is not involved.
	if input.DeploymentProfile != "core" {
		var q offlinemap.Querier
		if pool != nil {
			q = pool
		}
		runtime.OfflineMap = offlinemap.Available(ctx, q, input.PMTilesDir)
	}
	if hasBadRouterTileFile(input.TileDir) {
		runtime.BadRouterTiles = true
	}
	if !input.BadRouterProfilesKnown || input.BadRouterProfilesAvailable {
		runtime.BadRouterProfiles = true
	}
	if runtime.BadRouterTiles && runtime.BadRouterProfiles {
		runtime.BadRouter = true
	}
	if input.CoverageDir != "" && hasFileWithSuffixRecursive(input.CoverageDir, ".bin", 2) {
		runtime.Coverage = true
		runtime.CoverageTiles = true
	}
	runtime.MLService = MLServiceAvailable()
	runtime.MLLocalStorageRead = MLLocalStorageReadAvailable()
	runtime.MLS3StorageRead = MLS3StorageReadAvailable()
	return runtime
}

func brouterServiceAvailable(ctx context.Context, client *http.Client, baseURL string) bool {
	probeURL, err := brouterProbeURL(baseURL)
	if err != nil {
		slog.Warn("BRouter probe URL invalid", "url", baseURL, "error", err)
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		slog.Warn("BRouter probe request invalid", "url", probeURL, "error", err)
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		slog.Warn("BRouter not reachable", "error", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return true
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode == http.StatusBadRequest && brouterMissingDatafileResponse(string(body)) {
		return true
	}
	slog.Warn("BRouter probe returned unusable status", "status", resp.StatusCode)
	return false
}

func brouterProbeURL(baseURL string) (string, error) {
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/brouter")
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("lonlats", "0,0|0.001,0.001")
	q.Set("profile", "hiking-mountain")
	q.Set("alternativeidx", "0")
	q.Set("format", "geojson")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func brouterMissingDatafileResponse(body string) bool {
	body = strings.ToLower(body)
	return strings.Contains(body, "datafile ") && strings.Contains(body, ".rd5 not found")
}

func hasBadRouterTileFile(dir string) bool {
	if dir == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "tile_") || !strings.HasSuffix(name, ".bin") {
			continue
		}
		info, err := e.Info()
		if err == nil && info.Size() > 0 {
			return true
		}
	}
	return false
}

func hasFileWithSuffixRecursive(dir, suffix string, maxDepth int) bool {
	if dir == "" || maxDepth < 0 {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			if hasFileWithSuffixRecursive(filepath.Join(dir, e.Name()), suffix, maxDepth-1) {
				return true
			}
			continue
		}
		if strings.HasSuffix(e.Name(), suffix) {
			return true
		}
	}
	return false
}

func BuildFromRuntime(input DetectInput, runtime RuntimeProbeState) Capabilities {
	input = input.normalized()
	features := make(map[string]FeatureState, len(canonicalKeys))
	set := func(key string, configured, available bool, reason string) {
		if configured && available {
			reason = ""
		}
		features[key] = FeatureState{Configured: configured, Available: configured && available, Reason: reason}
	}
	localStorage := input.StorageBackend == "local" && input.StorageMode == "local"
	core := input.DeploymentProfile == "core"
	importPathConfigured := localStorage && (input.ImportPathEnabledHint || importPathEnabled(input.ImportAllowedDirs))
	badRouterTilesAvailable := runtime.BadRouterTiles || runtime.BadRouter
	badRouterProfilesAvailable := runtime.BadRouterProfiles || runtime.BadRouter
	badRouterAvailable := runtime.BadRouter || (badRouterTilesAvailable && badRouterProfilesAvailable)
	badRouterReason := ReasonMissingProfiles
	if !badRouterProfilesAvailable {
		badRouterReason = ReasonMissingProfiles
		if input.BadRouterProfilesReason != "" {
			badRouterReason = input.BadRouterProfilesReason
		}
	} else if !badRouterTilesAvailable {
		badRouterReason = ReasonMissingArtifacts
	}
	routingAvailable := runtime.BRouter || (!core && badRouterAvailable)
	routingReason := reasonMissing(routingAvailable, ReasonMissingService)
	if !runtime.BRouter && !core {
		routingReason = badRouterReason
	}

	set(KeyDeploymentProfile, true, true, "")
	set(KeyStorageMode, true, true, "")
	set(KeyStorageBackend, true, true, "")
	set(KeyLibraryPaths, localStorage, localStorage, reasonIf(!localStorage, ReasonS3Storage))
	set(KeyLibrarySchemas, localStorage, localStorage, reasonIf(!localStorage, ReasonS3Storage))
	set(KeyLibrarySync, localStorage, localStorage, reasonIf(!localStorage, ReasonS3Storage))
	set(KeyImportPathEnabled, importPathConfigured, importPathConfigured, reasonIf(!localStorage, ReasonS3Storage))
	set(KeyDirectUploadLifecycle, true, true, "")
	set(KeyRoutePhotoMedia, true, true, "")
	set(KeyGDPRArtifacts, true, true, "")
	set(KeyBRouter, true, runtime.BRouter, reasonMissing(runtime.BRouter, ReasonMissingService))
	set(KeyBRouterSegmentDownload, true, true, "")
	set(KeyRouting, true, routingAvailable, routingReason)
	set(KeySegments, true, true, "")
	set(KeySegmentVersionWorkflow, true, true, "")
	set(KeySegmentRecompute, true, true, "")
	set(KeySegmentPublish, true, true, "")
	set(KeyAIAgent, true, true, "")

	mlStorageReadAvailable := false
	switch input.StorageBackend {
	case "local":
		mlStorageReadAvailable = runtime.MLLocalStorageRead
	case "s3":
		mlStorageReadAvailable = runtime.MLS3StorageRead
	}
	mlStorageReadReason := ReasonStorageUnavailable
	if !runtime.MLService {
		mlStorageReadReason = ReasonMissingService
	}
	set(KeyPhotoEmbeddingStorageAccess, true, runtime.MLService && mlStorageReadAvailable, mlStorageReadReason)

	mapDataReason := ReasonMissingArtifacts
	if runtime.MapDataCheckFailed {
		mapDataReason = ReasonCheckFailed
	}
	fullOnly := []struct {
		key       string
		available bool
		reason    string
	}{
		{KeyOSMImport, true, ""},
		{KeyOSMEnrichment, runtime.SurfaceEnrich, mapDataReason},
		{KeyBRouterSegmentBuild, true, ""},
		{KeyBadRouter, badRouterAvailable, badRouterReason},
		{KeyRoutingTiles, badRouterTilesAvailable, ReasonMissingArtifacts},
		{KeyDEMCorrection, runtime.DEMCorrection, ReasonMissingArtifacts},
		{KeyCoverage, runtime.Coverage, ReasonMissingArtifacts},
		{KeyCoverageTiles, runtime.CoverageTiles, ReasonMissingArtifacts},
		{KeySystemLayersVector, runtime.SurfaceEnrich, mapDataReason},
		{KeySystemLayersCoverage, runtime.Coverage, ReasonMissingArtifacts},
		{KeyOfflineMap, runtime.OfflineMap, ReasonMissingArtifacts},
		{KeyGeoPOIEnrichment, runtime.SurfaceEnrich, mapDataReason},
		{KeySurfaceEnrichment, runtime.SurfaceEnrich, mapDataReason},
		{KeyActivityTrackSummaryGeo, runtime.SurfaceEnrich, mapDataReason},
		{KeyActivityTrackSummarySurface, runtime.SurfaceEnrich, mapDataReason},
		{KeySegmentOSMLiftImport, runtime.SurfaceEnrich, mapDataReason},
		{KeySegmentEnrichmentSuggest, runtime.SurfaceEnrich && badRouterAvailable, mapDataReason},
		{KeyOSMLiftSnap, runtime.SurfaceEnrich, mapDataReason},
		{KeyIsochrone, badRouterAvailable, badRouterReason},
		{KeyRouteSuggestion, badRouterAvailable, badRouterReason},
		{KeyLocalPOISearch, runtime.SurfaceEnrich, mapDataReason},
		{KeyMLService, runtime.MLService, ReasonMissingService},
		{KeyDocumentML, runtime.MLService && mlStorageReadAvailable, mlStorageReadReason},
		{KeyPhotoEmbeddings, runtime.MLService && mlStorageReadAvailable, mlStorageReadReason},
	}
	for _, item := range fullOnly {
		if core {
			set(item.key, false, false, ReasonCoreProfile)
		} else {
			set(item.key, true, item.available, item.reason)
		}
	}

	caps := Capabilities{
		DeploymentProfile:       input.DeploymentProfile,
		DeploymentProfileSource: input.DeploymentProfileSrc,
		StorageMode:             input.StorageMode,
		StorageBackend:          input.StorageBackend,
		Features:                features,
	}
	caps.ApplyLegacyBooleans()
	return caps
}

func reasonIf(cond bool, reason string) string {
	if cond {
		return reason
	}
	return ""
}

func reasonMissing(available bool, reason string) string {
	if available {
		return ""
	}
	return reason
}

func importPathEnabled(importAllowedDirs []string) bool {
	tmpDir := os.TempDir()
	for _, dir := range importAllowedDirs {
		if dir != "" && filepath.Clean(dir) != filepath.Clean(tmpDir) {
			return true
		}
	}
	return false
}
