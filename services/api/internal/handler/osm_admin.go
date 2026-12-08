package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/geosearch/geoareas"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

var validRegionID = regexp.MustCompile(`^[a-z0-9_-]+$`)
var geoSearchCache = geosearch.NewCache(10 * time.Minute)
var geoSearchLimiter = geosearch.NewLimiter(60, time.Hour, time.Now)

type adminJobI18n struct {
	MessageCode string         `json:"message_code,omitempty"`
	StatusCode  string         `json:"status_code,omitempty"`
	EntityKey   string         `json:"entity_key,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
}

func adminJobConflictResponse(legacyError string, meta adminJobI18n) map[string]any {
	resp := map[string]any{"error": legacyError}
	addAdminJobI18n(resp, meta)
	if meta.MessageCode != "" {
		resp["error_code"] = meta.MessageCode
	}
	return resp
}

func adminJobAcceptedResponse(jobID string, legacy map[string]any, meta adminJobI18n) map[string]any {
	resp := map[string]any{}
	if jobID != "" {
		resp["job_id"] = jobID
	}
	for k, v := range legacy {
		resp[k] = v
	}
	addAdminJobI18n(resp, meta)
	return resp
}

func addAdminJobI18n(resp map[string]any, meta adminJobI18n) {
	if meta.MessageCode != "" {
		resp["message_code"] = meta.MessageCode
	}
	if meta.StatusCode != "" {
		resp["status_code"] = meta.StatusCode
	}
	if meta.EntityKey != "" {
		resp["entity_key"] = meta.EntityKey
	}
	if len(meta.Params) > 0 {
		resp["params"] = meta.Params
	}
}

func (h *Handler) setBackgroundJobI18nMetadata(ctx context.Context, jobID string, meta adminJobI18n) {
	if h == nil || h.DB == nil || h.DB.Pool == nil || jobID == "" {
		return
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		slog.Warn("background job i18n metadata marshal failed", "job_id", jobID, "error", err)
		return
	}
	if _, err := h.DB.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET metadata = COALESCE(metadata, '{}'::jsonb) || $2::jsonb,
		    updated_at = NOW()
		WHERE id = $1`, jobID, raw); err != nil {
		slog.Warn("background job i18n metadata update failed", "job_id", jobID, "error", err)
	}
}

func (r *jobReporter) SetMessageCode(code string, params map[string]any) {
	if r == nil || r.db == nil || r.db.Pool == nil || r.jobID == "" {
		return
	}
	meta := adminJobI18n{MessageCode: code, StatusCode: "failed", Params: params}
	raw, err := json.Marshal(meta)
	if err != nil {
		slog.Warn("job reporter i18n metadata marshal failed", "job_id", r.jobID, "error", err)
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := r.db.Pool.Exec(dbCtx, `
		UPDATE background_jobs
		SET metadata = COALESCE(metadata, '{}'::jsonb) || $2::jsonb,
		    updated_at = NOW()
		WHERE id = $1`, r.jobID, raw); err != nil {
		slog.Warn("job reporter i18n metadata update failed", "job_id", r.jobID, "error", err)
	}
}

// GetOSMStatus returns counts from OSM tables.
// GET /api/v1/admin/osm-status
func (h *Handler) GetOSMStatus(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	ctx := r.Context()

	// POI categories
	categories := make(map[string]int64)
	rows, err := h.DB.Pool.Query(ctx, "SELECT category, COUNT(*) FROM osm_pois GROUP BY category")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var cat string
			var cnt int64
			if rows.Scan(&cat, &cnt) == nil {
				categories[cat] = cnt
			}
		}
	}

	// Non-POI table counts (approximate via pg_class.reltuples — instant, no sequential scan)
	var ways, lifts, pistes, pisteAreas, waterways, forests, glaciers, wetlands, routes, boundaries, landuse, railways int64
	type tableCount struct {
		table string
		ptr   *int64
	}
	approxCounts := []tableCount{
		{"osm_ways", &ways}, {"osm_lifts", &lifts}, {"osm_pistes", &pistes},
		{"osm_piste_areas", &pisteAreas},
		{"osm_waterways", &waterways}, {"osm_forests", &forests},
		{"osm_glaciers", &glaciers}, {"osm_wetlands", &wetlands},
		{"osm_routes", &routes}, {"osm_boundaries", &boundaries},
		{"osm_landuse", &landuse}, {"osm_railways", &railways},
	}
	for _, tc := range approxCounts {
		h.DB.Pool.QueryRow(ctx,
			`SELECT COALESCE(reltuples, 0)::bigint FROM pg_class WHERE relname = $1`,
			tc.table).Scan(tc.ptr)
	}

	hasData := len(categories) > 0 || ways > 0 || lifts > 0 || routes > 0

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"categories": categories,
		"ways":       ways,
		"lifts":      lifts,
		"pistes":     pistes + pisteAreas,
		"waterways":  waterways,
		"forests":    forests,
		"glaciers":   glaciers,
		"wetlands":   wetlands,
		"routes":     routes,
		"boundaries": boundaries,
		"landuse":    landuse,
		"railways":   railways,
		"has_data":   hasData,
		// Legacy fields
		"summits":     categories["summit"],
		"passes":      categories["pass"],
		"settlements": categories["settlement"],
		"amenities":   categories["gastronomy"] + categories["accommodation"] + categories["shelter"] + categories["transport"],
	})
}

// GetOSMRegionStatus returns all tracked import regions with metadata.
// GET /api/v1/admin/osm-regions/status
func (h *Handler) GetOSMRegionStatus(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	rows, err := h.DB.Pool.Query(r.Context(), `
		SELECT region_id, label, continent, imported_at, pbf_date,
		       pbf_size_bytes, import_duration_s, categories, status,
		       data_date, update_interval, replication_url, last_updated_at
		FROM osm_import_regions ORDER BY continent, label`)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	defer rows.Close()

	type region struct {
		RegionID        string   `json:"region_id"`
		Label           string   `json:"label"`
		Continent       string   `json:"continent"`
		ImportedAt      string   `json:"imported_at"`
		PBFDate         *string  `json:"pbf_date"`
		PBFSizeBytes    *int64   `json:"pbf_size_bytes"`
		ImportDurationS *int     `json:"import_duration_s"`
		Categories      []string `json:"categories"`
		Status          string   `json:"status"`
		DataDate        *string  `json:"data_date"`
		UpdateInterval  string   `json:"update_interval"`
		ReplicationURL  *string  `json:"replication_url"`
		LastUpdatedAt   *string  `json:"last_updated_at"`
	}
	var regions []region
	for rows.Next() {
		var reg region
		var importedAt time.Time
		var dataDate *time.Time
		var lastUpdatedAt *time.Time
		if err := rows.Scan(&reg.RegionID, &reg.Label, &reg.Continent, &importedAt,
			&reg.PBFDate, &reg.PBFSizeBytes, &reg.ImportDurationS, &reg.Categories, &reg.Status,
			&dataDate, &reg.UpdateInterval, &reg.ReplicationURL, &lastUpdatedAt); err != nil {
			slog.Warn("osm regions: scan failed", "error", err)
			continue
		}
		reg.ImportedAt = importedAt.Format(time.RFC3339)
		if dataDate != nil {
			s := dataDate.Format(time.RFC3339)
			reg.DataDate = &s
		}
		if lastUpdatedAt != nil {
			s := lastUpdatedAt.Format(time.RFC3339)
			reg.LastUpdatedAt = &s
		}
		regions = append(regions, reg)
	}
	if regions == nil {
		regions = []region{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"regions": regions})
}

// GetOSMDiskUsage returns estimated disk usage of OSM tables.
// Uses direct query instead of view for robustness (view may not exist or have permission issues).
// GET /api/v1/admin/osm-disk-usage
func (h *Handler) GetOSMDiskUsage(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	// Bekannte OSM-Tabellen direkt abfragen — vermeidet Abhängigkeit auf osm_disk_usage View
	osmTables := []string{
		"osm_pois", "osm_ways", "osm_lifts", "osm_waterways", "osm_waters",
		"osm_forests", "osm_glaciers", "osm_wetlands", "osm_boundaries",
		"osm_pistes", "osm_piste_areas", "osm_routes", "osm_import_regions",
		"osm_landuse", "osm_railways",
		"enrichment.raster_tiles",
		// osm2pgsql-interne Staging-Tabellen (während und nach Import vorhanden)
		"planet_osm_ways", "planet_osm_nodes", "planet_osm_rels",
	}

	type tableSize struct {
		Tablename  string `json:"tablename"`
		TotalBytes int64  `json:"total_bytes"`
	}
	var tables []tableSize
	var totalBytes int64

	for _, tbl := range osmTables {
		var size int64
		err := h.DB.Pool.QueryRow(r.Context(),
			`SELECT COALESCE(pg_total_relation_size($1::regclass), 0)`, tbl).Scan(&size)
		if err != nil {
			// Tabelle existiert nicht (noch kein osm2pgsql-Lauf) — überspringen
			continue
		}
		tables = append(tables, tableSize{Tablename: tbl, TotalBytes: size})
		totalBytes += size
	}

	if tables == nil {
		tables = []tableSize{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"tables":      tables,
		"total_bytes": totalBytes,
	})
}

// DeleteOSMRegion removes a region: deletes OSM data, tracking entry, and PBF files.
// DELETE /api/v1/admin/osm-regions/{regionID}
func (h *Handler) DeleteOSMRegion(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	regionID := chi.URLParam(r, "regionID")
	if regionID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing region ID", r.URL.Path)
		return
	}
	if !validRegionID.MatchString(regionID) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid region ID", r.URL.Path)
		return
	}

	// Fetch status (also verifies the region exists)
	var status string
	err := h.DB.Pool.QueryRow(r.Context(),
		"SELECT status FROM osm_import_regions WHERE region_id = $1", regionID).Scan(&status)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "Region nicht gefunden", r.URL.Path)
		return
	}
	if status == "importing" {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{
			"status":  "importing",
			"message": "Region wird gerade importiert — Löschen nicht möglich",
		})
		return
	}

	// Delete OSM data associated with this region
	pipeline := &osmregions.Pipeline{Pool: h.DB.Pool}
	if err := pipeline.ClearRegionData(r.Context(), regionID); err != nil {
		slog.Error("delete region: clear data failed", "region", regionID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}

	// The region's country boundaries are gone; drop their rows from the
	// country boundary index. Lookups never use index rows of deleted rows,
	// so this only reclaims space.
	h.DB.RefreshCountryBoundaryIndexInBackground()

	// Delete tracking entry
	h.DB.Pool.Exec(r.Context(),
		`DELETE FROM osm_import_regions WHERE region_id = $1`, regionID)

	// Delete PBF files to reclaim disk space
	dataDir := h.Config.OSMDataDir
	pbfPath := filepath.Join(dataDir, regionID+"-latest.osm.pbf")
	os.Remove(pbfPath)
	os.Remove(strings.TrimSuffix(pbfPath, ".osm.pbf") + "-filtered.osm.pbf")
	capabilities.InvalidateCache()

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// SearchAddress searches imported map data and, when the user turned it on
// and the instance allows it, the online place search.
// GET /api/v1/geo/search?q=...&type=street|place|all|external&limit=20&lat=1.2&lng=3.4&sources=external&lang=de
func (h *Handler) SearchAddress(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if utf8.RuneCountInString(q) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "query must be at least 2 characters", r.URL.Path)
		return
	}
	searchType := r.URL.Query().Get("type")
	if searchType == "" {
		searchType = "all"
	}
	limit := 20
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 && l <= 100 {
		limit = l
	}

	// Proximity-Sortierung wenn lat/lng gegeben
	hasLocation := r.URL.Query().Has("lat") && r.URL.Query().Has("lng")
	lat, _ := strconv.ParseFloat(r.URL.Query().Get("lat"), 64)
	lng, _ := strconv.ParseFloat(r.URL.Query().Get("lng"), 64)

	opts := geosearch.SearchOptions{
		Query:           q,
		Type:            searchType,
		Limit:           limit,
		UserID:          middleware.GetUserID(r.Context()),
		IncludeExternal: geoSearchIncludesExternal(r),
		Lang:            geoSearchLang(r),
	}
	if hasLocation && validLatLng(lat, lng) {
		opts.Near = &geosearch.Point{Lat: lat, Lng: lng}
	}

	var local geosearch.LocalSearcher
	if h.DB != nil && h.DB.Pool != nil {
		searcher := geosearch.NewLocalDBSearcher(h.DB.Pool)
		searcher.Areas = geoareas.New(h.DB)
		local = searcher
	}
	onlineEnabled := h.geoSearchOnlineEnabled(r.Context(), opts.UserID)
	cfg := geosearch.ServiceConfig{
		Local:         local,
		Policy:        geosearch.ExternalPolicyDisabled,
		Cache:         geoSearchCache,
		QuotaLimiter:  h.geoSearchQuotaLimiter(),
		OnlineEnabled: onlineEnabled,
	}
	if onlineEnabled {
		cfg.Policy = geosearch.ExternalPolicyAllowed
		cfg.External = &geocoding.PhotonSearch{BaseURL: h.geoSearchOnlineURL()}
	}
	svc := geosearch.NewService(cfg)
	result, err := svc.Search(r.Context(), opts)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, result)
}

func (h *Handler) geoSearchQuotaLimiter() geosearch.QuotaLimiter {
	if h != nil && h.DB != nil && h.DB.Pool != nil {
		return handlerDBGeosearchQuotaLimiter{db: h.DB, limit: 60, window: time.Hour, fallback: geoSearchLimiter}
	}
	return geosearch.NewLimiterQuotaAdapter(geoSearchLimiter)
}

type handlerDBGeosearchQuotaLimiter struct {
	db       *database.DB
	limit    int
	window   time.Duration
	fallback *geosearch.Limiter
}

func (l handlerDBGeosearchQuotaLimiter) Check(ctx context.Context, userID string) geosearch.QuotaState {
	if l.db != nil && l.db.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := l.db.PeekAgentRateLimit(ctx, userID, "geosearch:external", l.window, l.limit)
			if err == nil {
				status := geosearch.QuotaStatusAvailable
				if !res.Allowed {
					status = geosearch.QuotaStatusRateLimited
				}
				return geosearch.QuotaState{
					Status:       status,
					LimitPerHour: res.Limit,
					Remaining:    res.Remaining,
					ResetAt:      res.ResetAt,
				}
			}
			slog.Warn("ui geosearch quota peek DB failed; falling back to in-memory limiter", "error", err)
		}
	}
	return l.fallback.Check(userID)
}

func (l handlerDBGeosearchQuotaLimiter) Allow(ctx context.Context, userID string) geosearch.QuotaState {
	if ctx != nil && ctx.Err() != nil {
		return geosearch.QuotaState{Status: geosearch.QuotaStatusRateLimited, LimitPerHour: l.limit}
	}
	if l.db != nil && l.db.Pool != nil {
		if _, err := uuid.Parse(userID); err == nil {
			res, err := l.db.AllowAgentRateLimit(ctx, userID, "geosearch:external", l.window, l.limit)
			if err == nil {
				status := geosearch.QuotaStatusAvailable
				if !res.Allowed {
					status = geosearch.QuotaStatusRateLimited
				}
				return geosearch.QuotaState{
					Status:       status,
					LimitPerHour: res.Limit,
					Remaining:    res.Remaining,
					ResetAt:      res.ResetAt,
					Used:         res.Allowed,
				}
			}
			slog.Warn("ui geosearch quota allow DB failed; falling back to in-memory limiter", "error", err)
		}
	}
	return l.fallback.Allow(userID)
}

func geoSearchIncludesExternal(r *http.Request) bool {
	q := r.URL.Query()
	switch strings.ToLower(strings.TrimSpace(q.Get("external"))) {
	case "1", "true", "yes":
		return true
	}
	sources := strings.ToLower(strings.TrimSpace(q.Get("sources")))
	return sources == "all" || sources == "external"
}

// geoSearchOnlineURL is the online place search endpoint of the instance,
// "" when the instance turned online search off.
func (h *Handler) geoSearchOnlineURL() string {
	if h == nil || h.Config == nil {
		return ""
	}
	return h.Config.GeosearchOnlineURL
}

// geoSearchOnlineEnabled reports whether online place search is available on
// the instance and turned on by the user. Without a user, database or
// setting it is off, so a search text never leaves the server by default.
func (h *Handler) geoSearchOnlineEnabled(ctx context.Context, userID string) bool {
	if h.geoSearchOnlineURL() == "" || userID == "" || h.DB == nil || h.DB.Pool == nil {
		return false
	}
	enabled, err := h.DB.GeosearchOnlineEnabled(ctx, userID)
	if err != nil {
		slog.Warn("geosearch online setting lookup failed", "error", err)
		return false
	}
	return enabled
}

// geoSearchLangs are the interface languages; online results are requested
// in the language of the interface.
var geoSearchLangs = map[string]bool{"de": true, "en": true, "fr": true, "it": true, "es": true}

// geoSearchLang returns the language of the request: the lang parameter, or
// the first language of Accept-Language; "" when neither is supported.
func geoSearchLang(r *http.Request) string {
	if lang := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("lang"))); geoSearchLangs[lang] {
		return lang
	}
	first, _, _ := strings.Cut(r.Header.Get("Accept-Language"), ",")
	first, _, _ = strings.Cut(first, ";")
	first, _, _ = strings.Cut(strings.TrimSpace(first), "-")
	if lang := strings.ToLower(first); geoSearchLangs[lang] {
		return lang
	}
	return ""
}

func validLatLng(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsNaN(lng) && lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180
}

// GetDEMStatus returns available DEM data sources and tile counts.
// GET /api/v1/admin/dem-status
func (h *Handler) GetDEMStatus(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyDEMCorrection) {
		return
	}
	type demSource struct {
		Source      string  `json:"source"`
		ResolutionM float64 `json:"resolution_m"`
		TileCount   int     `json:"tile_count"`
	}
	rows, err := h.DB.Pool.Query(r.Context(), `
		SELECT COALESCE(source, 'unknown') AS source,
		       COALESCE(resolution_m, 0) AS resolution_m,
		       COUNT(*) AS tile_count
		FROM dem.raster_tiles
		GROUP BY source, resolution_m
		ORDER BY resolution_m ASC`)
	if err != nil {
		// dem schema might not exist — return empty
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"sources": []demSource{}, "total_tiles": 0})
		return
	}
	defer rows.Close()

	var sources []demSource
	var totalTiles int
	for rows.Next() {
		var s demSource
		if err := rows.Scan(&s.Source, &s.ResolutionM, &s.TileCount); err == nil {
			sources = append(sources, s)
			totalTiles += s.TileCount
		}
	}
	if sources == nil {
		sources = []demSource{}
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{"sources": sources, "total_tiles": totalTiles})
}

// RetryOSMEnrichment re-runs only the enrichment + splitting phases (6+7) on existing osm_ways.
// POST /api/v1/admin/osm-import/retry-enrichment
func (h *Handler) RetryOSMEnrichment(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeature(w, r, capabilities.KeyOSMEnrichment) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		Regions []string `json:"regions"`
	}
	json.NewDecoder(r.Body).Decode(&req)

	// Concurrent-Guard: nur ein Enrichment gleichzeitig
	if running, _ := h.DB.HasRunningJobGlobal(r.Context(), "osm_enrichment"); running {
		httputil.WriteJSON(w, http.StatusOK, adminJobAcceptedResponse("", map[string]any{"status": "already_running"}, adminJobI18n{
			MessageCode: "admin.osm.enrichment.already_running",
			StatusCode:  "already_running",
			EntityKey:   "osm.enrichment",
			Params:      map[string]any{"job_type": "osm_enrichment"},
		}))
		return
	}

	// Ways-Vorprüfung wenn Regionen angegeben
	if len(req.Regions) > 0 {
		var wayCount int
		h.DB.Pool.QueryRow(r.Context(),
			`SELECT count(*) FROM osm_way_regions WHERE region_id = ANY($1)`, req.Regions).Scan(&wayCount)
		if wayCount == 0 {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
				"Keine Ways für die gewählten Regionen vorhanden. Enrichment benötigt importierte Ways.", r.URL.Path)
			return
		}
	}

	entityName := "Enrichment"
	if len(req.Regions) > 0 {
		entityName = "Enrichment: " + strings.Join(req.Regions, ", ")
	}
	jobID, err := h.DB.InsertBackgroundJob(r.Context(), userID, "osm_enrichment", nil, &entityName, 100)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	jobMeta := adminJobI18n{
		MessageCode: "admin.osm.enrichment.started",
		StatusCode:  "started",
		EntityKey:   "osm.enrichment",
		Params:      map[string]any{"region_count": len(req.Regions)},
	}
	h.setBackgroundJobI18nMetadata(r.Context(), jobID, jobMeta)

	regionFilter := strings.Join(req.Regions, ",")
	shutdown.Go(jobID, func(ctx context.Context) {
		defer capabilities.InvalidateCache()
		reporter := &jobReporter{db: h.DB, jobID: jobID}
		pipeline := &osmregions.Pipeline{Pool: h.DB.Pool, DataDir: h.Config.OSMDataDir, DBURL: os.Getenv("DATABASE_URL")}
		pipeline.RunEnrichmentAndSplitting(ctx, regionFilter, reporter)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

// RetryOSMTopology was removed: BadRouter's CSR graph builder computes topology
// from osm_ways directly (routing/graph/topology.go).

// GetOSMSchedule returns current scheduler settings shared across all imported regions.
// GET /api/v1/admin/osm-schedule
func (h *Handler) GetOSMSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	var schedule struct {
		Interval string `json:"interval"`
		Weekday  int    `json:"weekday"`
		Day      int    `json:"day"`
		Hour     int    `json:"hour"`
	}
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT update_interval, update_weekday, update_day, update_hour
		FROM osm_import_regions WHERE status IN ('imported', 'needs_redownload') LIMIT 1`).
		Scan(&schedule.Interval, &schedule.Weekday, &schedule.Day, &schedule.Hour)
	if err != nil {
		// No imported regions yet — return defaults
		schedule.Interval = "manual"
		schedule.Weekday = 1
		schedule.Day = 1
		schedule.Hour = 3
	}
	httputil.WriteJSON(w, http.StatusOK, schedule)
}

// SetOSMSchedule configures the automatic update schedule for all imported regions.
// POST /api/v1/admin/osm-schedule
// Body: { "interval": "weekly"|"monthly"|"manual", "weekday": 1, "day": 1, "hour": 3 }
func (h *Handler) SetOSMSchedule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	var req struct {
		Interval string `json:"interval"`
		Weekday  int    `json:"weekday"`
		Day      int    `json:"day"`
		Hour     int    `json:"hour"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	switch req.Interval {
	case "manual", "weekly", "monthly":
	default:
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "interval must be manual|weekly|monthly", r.URL.Path)
		return
	}

	// Include needs_redownload: schedule is preserved so it automatically resumes
	// after the user re-imports the region (status goes back to 'imported').
	h.DB.Pool.Exec(r.Context(), `
		UPDATE osm_import_regions SET
			update_interval = $1, update_weekday = $2, update_day = $3, update_hour = $4
		WHERE status IN ('imported', 'needs_redownload')`,
		req.Interval, req.Weekday, req.Day, req.Hour)

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// StartOSMUpdateScheduler launches a background goroutine that checks every hour
// whether any imported region has an automatic update due and triggers it.
// Call once from main after the handler is initialised.
func (h *Handler) StartOSMUpdateScheduler(ctx context.Context) {
	if h.featureUnavailableReasonWithContext(ctx, capabilities.KeyOSMImport) != "" {
		slog.Info("OSM update scheduler disabled by deployment capabilities")
		return
	}
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.checkAndRunScheduledUpdates(ctx)
			}
		}
	}()
}

func (h *Handler) checkAndRunScheduledUpdates(ctx context.Context) {
	rows, err := h.DB.Pool.Query(ctx, `
		SELECT region_id, label, update_interval, update_weekday, update_day,
		       update_hour, COALESCE(last_updated_at, imported_at), replication_url, last_sequence_number, pbf_path
		FROM osm_import_regions
		WHERE status = 'imported' AND update_interval != 'manual'
		  AND replication_url IS NOT NULL AND pbf_path IS NOT NULL`)
	if err != nil {
		slog.Warn("osm scheduler: query failed", "error", err)
		return
	}
	defer rows.Close()

	now := time.Now()
	for rows.Next() {
		var (
			regionID, label, interval string
			weekday, day, hour        int
			lastSeq                   int
			lastUpdatedAt             time.Time
			replURL                   string // safe: WHERE replication_url IS NOT NULL
			pbfPath                   string // safe: WHERE pbf_path IS NOT NULL
		)
		if err := rows.Scan(&regionID, &label, &interval, &weekday, &day,
			&hour, &lastUpdatedAt, &replURL, &lastSeq, &pbfPath); err != nil {
			slog.Warn("osm scheduler: scan failed", "error", err)
			continue
		}

		if !isUpdateDue(interval, weekday, day, hour, lastUpdatedAt, now) {
			continue
		}

		slog.Info("osm scheduler: update due", "region", regionID, "label", label, "interval", interval)

		// Guard: no running import or update
		if running, _ := h.DB.HasRunningJobGlobal(ctx, "osm_import"); running {
			slog.Info("osm scheduler: skipping, import already running")
			continue
		}
		if running, _ := h.DB.HasRunningJobGlobal(ctx, "osm_update"); running {
			slog.Info("osm scheduler: skipping, update already running")
			continue
		}

		entityName := "OSM Update: " + label
		jobID, created, err := h.DB.InsertBackgroundJobGuarded(ctx, "system", "osm_update", nil, &entityName, 0)
		if err != nil || !created {
			slog.Info("osm scheduler: osm_update job conflict", "region", regionID, "error", err)
			continue
		}

		// Capture loop variables for goroutine
		rID, rLabel, rReplURL, rPbfPath, rLastSeq := regionID, label, replURL, pbfPath, lastSeq
		shutdown.Go(jobID, func(jobCtx context.Context) {
			h.runRegionUpdate(jobCtx, jobID, rID, rLabel, rReplURL, rPbfPath, rLastSeq)
		})

		// Only one region per scheduler tick (sequential, OOM-safe)
		break
	}
}

// isUpdateDue returns true when the scheduled update window is reached.
// Weekly: at least 6 days since last update, matching weekday and hour.
// Monthly: on the configured day-of-month at the configured hour, at least 1 month after last update.
func isUpdateDue(interval string, weekday, day, hour int, lastUpdatedAt time.Time, now time.Time) bool {
	if lastUpdatedAt.IsZero() {
		return false // Never updated — scheduler cannot decide
	}
	switch interval {
	case "weekly":
		daysSince := now.Sub(lastUpdatedAt).Hours() / 24
		if daysSince < 6 {
			return false
		}
		isoWeekday := (int(now.Weekday())+6)%7 + 1
		return isoWeekday == weekday && now.Hour() == hour
	case "monthly":
		if now.Day() != day {
			return false
		}
		monthsSince := (now.Year()-lastUpdatedAt.Year())*12 + int(now.Month()-lastUpdatedAt.Month())
		return monthsSince >= 1 && now.Hour() == hour
	}
	return false
}

// runRegionUpdate patches a region's PBF and then runs a full reimport via RunPerRegion.
// Called both by the scheduler and by the manual TriggerOSMRegionUpdate endpoint.
// NOTE: jobReporter is defined in osm_import.go (same package).
func (h *Handler) runRegionUpdate(ctx context.Context, jobID, regionID, label, replURL, pbfPath string, lastSeq int) {
	defer capabilities.InvalidateCache()

	slog.Info("osm update: starting", "region", regionID, "seq", lastSeq)

	// Phase 1: Patch PBF (download .osc.gz diffs + osmium apply-changes)
	newSeq, err := osmregions.PatchPBF(ctx, pbfPath, replURL, lastSeq)
	if errors.Is(err, osmregions.ErrTooOld) {
		slog.Warn("osm update: PBF too old for incremental update", "region", regionID)
		// Recovery path: user re-imports the region via the Import Assistant.
		// RunPerRegion uses ON CONFLICT DO UPDATE SET status='importing', which works
		// regardless of the previous status — so 'needs_redownload' is a valid starting point.
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.DB.Pool.Exec(bgCtx, `UPDATE osm_import_regions SET status = 'needs_redownload' WHERE region_id = $1`, regionID)
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update.pbf_too_old",
			StatusCode:  "failed",
			EntityKey:   "osm.update",
			Params:      map[string]any{"region_id": regionID},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, "PBF zu alt für inkrementelles Update — bitte neu herunterladen")
		return
	}
	if err != nil {
		slog.Error("osm update: patchPBF failed", "region", regionID, "error", err)
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update.patch_failed",
			StatusCode:  "failed",
			EntityKey:   "osm.update",
			Params:      map[string]any{"region_id": regionID, "error": err.Error()},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, err.Error())
		return
	}

	// Phase 2: Full reimport from patched PBF (osmium filter → osm2pgsql → merge)
	// RunPerRegion skips PBF download because patched file has fresh ModTime (< 7d threshold).
	// It also updates replication_url, last_sequence_number, data_date from PBF header.
	dataDir := h.Config.OSMDataDir
	reg, ok := osmregions.RegionByID(regionID)
	if !ok {
		slog.Error("osm update: region not in catalog", "region", regionID)
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update.region_not_in_catalog",
			StatusCode:  "failed",
			EntityKey:   "osm.update",
			Params:      map[string]any{"region_id": regionID},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, "Region nicht im Katalog: "+regionID)
		return
	}

	reporter := &jobReporter{db: h.DB, jobID: jobID}
	pipeline := &osmregions.Pipeline{Pool: h.DB.Pool, DataDir: dataDir, DBURL: os.Getenv("DATABASE_URL")}

	// Load categories from DB (what was imported last time)
	var categories []string
	h.DB.Pool.QueryRow(ctx,
		`SELECT categories FROM osm_import_regions WHERE region_id = $1`, regionID).Scan(&categories)
	if len(categories) == 0 {
		// Fallback: use all known categories
		categories = allCategoryIDs()
	}

	config := osmregions.PipelineConfig{Categories: categories}
	success := pipeline.RunPerRegion(ctx, reg, config, reporter)
	if !success {
		slog.Error("osm update: reimport failed", "region", regionID)
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		h.DB.Pool.Exec(bgCtx, `UPDATE osm_import_regions SET status = 'failed' WHERE region_id = $1`, regionID)
		cancel()
		// RunPerRegion already calls reporter.Fail, job status is set via reporter
		return
	}

	// Phase 3: Write newSeq to DB — osmium apply-changes does NOT update PBF header
	// replication fields, so RunPerRegion would write back the old sequence number.
	h.DB.Pool.Exec(ctx, `
		UPDATE osm_import_regions SET last_sequence_number = $1, last_updated_at = now()
		WHERE region_id = $2`, newSeq, regionID)

	// Phase 4: Enrichment (synchronous — OOM-safe, one region at a time).
	// Wrap reporter so RunEnrichmentAndSplitting's internal Complete()/Fail()
	// calls do not prematurely complete or double-notify the parent update job.
	reporter.SetPhase("enrichment")
	enrichReporter := &regionReporter{inner: reporter}
	pipeline.RunEnrichmentAndSplitting(ctx, regionID, enrichReporter)

	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if enrichReporter.failed || ctx.Err() != nil {
		slog.Error("osm update: enrichment failed", "region", regionID, "error", enrichReporter.lastErr)
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update.enrichment_failed",
			StatusCode:  "failed",
			EntityKey:   "osm.update",
			Params:      map[string]any{"region_id": regionID},
		})
		errText := "Reimport OK, Enrichment fehlgeschlagen"
		if enrichReporter.lastErr != "" {
			errText += ": " + enrichReporter.lastErr
		} else if ctx.Err() != nil {
			errText += ": cancelled"
		}
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, errText)
		return
	}

	slog.Info("osm update: completed", "region", regionID, "new_seq", newSeq)
	h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
		MessageCode: "admin.osm.update.completed",
		StatusCode:  "completed",
		EntityKey:   "osm.update",
		Params:      map[string]any{"region_id": regionID, "sequence_number": newSeq},
	})
	h.DB.CompleteBackgroundJob(bgCtx, jobID, false, "")
}

// TriggerOSMRegionUpdate triggers an immediate incremental update for a single region.
// POST /api/v1/admin/osm-regions/{regionID}/update
func (h *Handler) TriggerOSMRegionUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	regionID := chi.URLParam(r, "regionID")
	if regionID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "regionID required", r.URL.Path)
		return
	}

	// Load region data
	var label string
	var replURL, pbfPath *string
	var lastSeq int
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT label, replication_url, pbf_path, last_sequence_number
		FROM osm_import_regions
		WHERE region_id = $1 AND status = 'imported'`, regionID).
		Scan(&label, &replURL, &pbfPath, &lastSeq)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "Region nicht gefunden oder nicht im Status 'imported'", r.URL.Path)
		return
	}
	if replURL == nil || *replURL == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "Region hat keine Replication-URL — inkrementelles Update nicht möglich", r.URL.Path)
		return
	}
	if pbfPath == nil || *pbfPath == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "Region hat keinen PBF-Pfad — bitte neu importieren", r.URL.Path)
		return
	}

	// Guard: no running import or update
	if running, _ := h.DB.HasRunningJobGlobal(r.Context(), "osm_import"); running {
		httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse("Import läuft bereits", adminJobI18n{
			MessageCode: "admin.osm.import.already_running",
			StatusCode:  "already_running",
			EntityKey:   "osm.import",
			Params:      map[string]any{"job_type": "osm_import"},
		}))
		return
	}

	entityName := "OSM Update: " + label
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(r.Context(), userID, "osm_update", nil, &entityName, 0)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse("Update läuft bereits", adminJobI18n{
			MessageCode: "admin.osm.update.already_running",
			StatusCode:  "already_running",
			EntityKey:   "osm.update",
			Params:      map[string]any{"job_type": "osm_update", "region_id": regionID},
		}))
		return
	}
	jobMeta := adminJobI18n{
		MessageCode: "admin.osm.update.started",
		StatusCode:  "started",
		EntityKey:   "osm.update",
		Params:      map[string]any{"region_id": regionID},
	}
	h.setBackgroundJobI18nMetadata(r.Context(), jobID, jobMeta)

	rReplURL, rPbfPath := *replURL, *pbfPath
	shutdown.Go(jobID, func(jobCtx context.Context) {
		h.runRegionUpdate(jobCtx, jobID, regionID, label, rReplURL, rPbfPath, lastSeq)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

// allCategoryIDs returns all known OSM category IDs as fallback for incremental updates.
func allCategoryIDs() []string {
	ids := make([]string, 0, len(osmCategories))
	for id := range osmCategories {
		ids = append(ids, id)
	}
	return ids
}

type patchTarget struct {
	RegionID string
	Label    string
	ReplURL  string
	PBFPath  string
	LastSeq  int
}

// BatchUpdateAllRegions triggers an incremental update for all imported regions.
// PBFs are patched individually, then reimported via per-region RunPerRegion.
// POST /api/v1/admin/osm-regions/update-all
func (h *Handler) BatchUpdateAllRegions(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var req struct {
		RebuildTiles bool `json:"rebuild_tiles"`
	}
	json.NewDecoder(r.Body).Decode(&req)

	// Comprehensive guards — no concurrent OSM/routing jobs
	for _, jt := range []string{"osm_import", "osm_update", "osm_update_all", "osm_enrichment", "tile_build", "coverage_build"} {
		if running, _ := h.DB.HasRunningJobGlobal(r.Context(), jt); running {
			httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse(jt+" is already running", adminJobI18n{
				MessageCode: "admin.jobs.already_running",
				StatusCode:  "already_running",
				EntityKey:   "background_job",
				Params:      map[string]any{"job_type": jt},
			}))
			return
		}
	}

	// Load all patchable regions
	rows, err := h.DB.Pool.Query(r.Context(), `
		SELECT region_id, label, replication_url, last_sequence_number, pbf_path
		FROM osm_import_regions
		WHERE status = 'imported' AND replication_url IS NOT NULL AND pbf_path IS NOT NULL`)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	defer rows.Close()

	var targets []patchTarget
	for rows.Next() {
		var t patchTarget
		if rows.Scan(&t.RegionID, &t.Label, &t.ReplURL, &t.LastSeq, &t.PBFPath) == nil {
			targets = append(targets, t)
		}
	}

	if len(targets) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "Keine Regionen mit Replication-URL vorhanden", r.URL.Path)
		return
	}

	entityName := fmt.Sprintf("Batch Update (%d Regionen)", len(targets))
	jobID, created, err := h.DB.InsertBackgroundJobGuarded(r.Context(), userID, "osm_update_all", nil, &entityName, 0)
	if err != nil || !created {
		httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse("batch update already running", adminJobI18n{
			MessageCode: "admin.osm.update_all.already_running",
			StatusCode:  "already_running",
			EntityKey:   "osm.update_all",
			Params:      map[string]any{"job_type": "osm_update_all"},
		}))
		return
	}
	jobMeta := adminJobI18n{
		MessageCode: "admin.osm.update_all.started",
		StatusCode:  "started",
		EntityKey:   "osm.update_all",
		Params:      map[string]any{"region_count": len(targets)},
	}
	h.setBackgroundJobI18nMetadata(r.Context(), jobID, jobMeta)

	shutdown.Go(jobID, func(ctx context.Context) {
		h.runBatchUpdate(ctx, jobID, targets, req.RebuildTiles)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

func (h *Handler) runBatchUpdate(ctx context.Context, jobID string, targets []patchTarget, rebuildTiles bool) {
	defer capabilities.InvalidateCache()

	reporter := &jobReporter{db: h.DB, jobID: jobID}

	// Phase 1: Patch all PBFs
	reporter.SetPhase("patch")
	var patchedRegions []patchTarget
	var needsRedownload []string

	for i, t := range targets {
		if ctx.Err() != nil {
			break
		}
		slog.Info("batch update: patching", "region", t.RegionID, "index", i+1, "total", len(targets))

		// PBF existence check
		if _, err := os.Stat(t.PBFPath); err != nil {
			slog.Warn("batch update: PBF missing, skipping", "region", t.RegionID, "path", t.PBFPath)
			continue
		}

		newSeq, err := osmregions.PatchPBF(ctx, t.PBFPath, t.ReplURL, t.LastSeq)
		if errors.Is(err, osmregions.ErrTooOld) {
			slog.Warn("batch update: PBF too old", "region", t.RegionID)
			h.DB.Pool.Exec(ctx, `UPDATE osm_import_regions SET status = 'needs_redownload' WHERE region_id = $1`, t.RegionID)
			needsRedownload = append(needsRedownload, t.RegionID)
			continue
		}
		if err != nil {
			slog.Error("batch update: patch failed", "region", t.RegionID, "error", err)
			continue
		}

		t.LastSeq = newSeq // store new seq for DB update later
		patchedRegions = append(patchedRegions, t)
	}

	if len(patchedRegions) == 0 {
		msg := "Keine Regionen konnten gepatcht werden"
		if len(needsRedownload) > 0 {
			msg += ". Neu herunterladen: " + strings.Join(needsRedownload, ", ")
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update_all.no_regions_patched",
			StatusCode:  "failed",
			EntityKey:   "osm.update_all",
			Params:      map[string]any{"needs_redownload": needsRedownload},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, msg)
		return
	}

	// Phase 2: Per-region reimport
	// NOTE: V1 uses per-region RunPerRegion (no osmium merge). This means border-ways
	// may fragment. Full merge requires refactoring RunPerRegion to accept a pre-merged
	// PBF path — planned as follow-up.
	reporter.SetPhase("import")
	pipeline := &osmregions.Pipeline{Pool: h.DB.Pool, DataDir: h.Config.OSMDataDir, DBURL: os.Getenv("DATABASE_URL")}

	// Load categories: union of all patched regions' categories
	catSet := make(map[string]bool)
	for _, t := range patchedRegions {
		var cats []string
		h.DB.Pool.QueryRow(ctx, `SELECT categories FROM osm_import_regions WHERE region_id = $1`, t.RegionID).Scan(&cats)
		for _, c := range cats {
			catSet[c] = true
		}
	}
	var categories []string
	for c := range catSet {
		categories = append(categories, c)
	}
	if len(categories) == 0 {
		categories = allCategoryIDs()
	}

	var succeededTargets []patchTarget
	var failedRegionDetails []string
	for _, t := range patchedRegions {
		if ctx.Err() != nil {
			break
		}
		reg, ok := osmregions.RegionByID(t.RegionID)
		if !ok {
			continue
		}
		config := osmregions.PipelineConfig{Categories: categories}
		regReporter := &regionReporter{inner: reporter}
		if pipeline.RunPerRegion(ctx, reg, config, regReporter) {
			succeededTargets = append(succeededTargets, t)
		} else {
			if regReporter.lastErr != "" {
				failedRegionDetails = append(failedRegionDetails, fmt.Sprintf("%s: %s", t.RegionID, regReporter.lastErr))
			} else {
				failedRegionDetails = append(failedRegionDetails, t.RegionID)
			}
			slog.Error("batch update: region reimport failed", "region", t.RegionID, "error", regReporter.lastErr)
			ctx5s, cancel5s := context.WithTimeout(context.Background(), 5*time.Second)
			h.DB.Pool.Exec(ctx5s, `UPDATE osm_import_regions SET status = 'failed' WHERE region_id = $1`, t.RegionID)
			cancel5s()
		}
	}

	if ctx.Err() != nil {
		slog.Info("batch update: cancelled", "job_id", jobID)
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, "cancelled")
		return
	}
	if len(succeededTargets) == 0 {
		msg := "Batch-Update fehlgeschlagen: " + strings.Join(failedRegionDetails, "; ")
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update_all.failed",
			StatusCode:  "failed",
			EntityKey:   "osm.update_all",
			Params:      map[string]any{"failed_regions": len(failedRegionDetails)},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, msg)
		return
	}

	// Phase 3: Update sequence numbers + timestamps for succeeded regions only
	for _, t := range succeededTargets {
		h.DB.Pool.Exec(ctx, `
			UPDATE osm_import_regions SET last_sequence_number = $1, last_updated_at = now()
			WHERE region_id = $2`, t.LastSeq, t.RegionID)
	}

	// Phase 4: Enrichment — wrap reporter so internal Complete() does not close
	// the parent batch job before optional coverage + tile builds finish.
	reporter.SetPhase("enrichment")
	regionIDs := make([]string, len(succeededTargets))
	for i, t := range succeededTargets {
		regionIDs[i] = t.RegionID
	}
	enrichReporter := &regionReporter{inner: reporter}
	pipeline.RunEnrichmentAndSplitting(ctx, strings.Join(regionIDs, ","), enrichReporter)
	if enrichReporter.failed || ctx.Err() != nil {
		errText := "Enrichment fehlgeschlagen"
		if enrichReporter.lastErr != "" {
			errText += ": " + enrichReporter.lastErr
		} else if ctx.Err() != nil {
			errText += ": cancelled"
		}
		bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
			MessageCode: "admin.osm.update_all.enrichment_failed",
			StatusCode:  "failed",
			EntityKey:   "osm.update_all",
			Params:      map[string]any{"patched_regions": len(succeededTargets)},
		})
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, errText)
		return
	}

	var batchWarnings []string
	if len(failedRegionDetails) > 0 {
		batchWarnings = append(batchWarnings, fmt.Sprintf("%d/%d Regionen aktualisiert. Fehlgeschlagen: %s",
			len(succeededTargets), len(patchedRegions), strings.Join(failedRegionDetails, "; ")))
	}

	// Phase 5: Optional tiles
	if rebuildTiles {
		// DEM guard
		demDir := h.Config.DEMDataDir
		hgtDir := filepath.Join(demDir, "glo30")
		entries, _ := os.ReadDir(hgtDir)
		hasHGT := false
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".hgt") {
				hasHGT = true
				break
			}
		}
		if !hasHGT {
			slog.Warn("batch update: skipping tiles — no DEM data found", "dir", hgtDir)
			batchWarnings = append(batchWarnings, "Import + Enrichment OK. Routing-Tiles übersprungen — DEM-Höhendaten fehlen.")
			bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
				MessageCode: "admin.osm.update_all.completed_tiles_skipped_missing_dem",
				StatusCode:  "completed",
				EntityKey:   "osm.update_all",
				Params:      map[string]any{"patched_regions": len(succeededTargets)},
			})
			h.DB.CompleteBackgroundJob(bgCtx, jobID, false, strings.Join(batchWarnings, "; "))
			return
		}

		// Coverage Build
		reporter.SetPhase("coverage")
		reporter.SetTotal(0)
		reporter.SetProgress(0)
		graphPath := h.Config.RoutingGraphPath
		coverageDir := filepath.Join(filepath.Dir(graphPath), "coverage")
		coverageOpts := coverage.BuildCoverageOptions{
			BaseDir: coverageDir,
			Workers: 2,
		}
		if err := coverage.RunBuildCoverage(ctx, h.DB.Pool, coverageOpts, func(_, _ int64) {}); err != nil {
			slog.Error("batch update: coverage build failed", "error", err)
			batchWarnings = append(batchWarnings, "Coverage-Grids fehlgeschlagen: "+err.Error())
		}

		// Tile Build
		reporter.SetPhase("tiles")
		reporter.SetTotal(0)
		reporter.SetProgress(0)
		tileDir := filepath.Join(filepath.Dir(graphPath), "tiles")
		// Filter HGT dirs to those that actually exist (highest resolution first).
		hgtDirs := []string{}
		for _, dir := range dem.HGTDirsForConfig(h.Config.DEMDataDir) {
			if _, err := os.Stat(dir); err == nil {
				hgtDirs = append(hgtDirs, dir)
			}
		}
		if h.GraphManager != nil {
			if err := h.GraphManager.RebuildTiles(ctx, h.DB.Pool, tileDir, 1_000_000_000,
				hgtDirs, 2, [4]float64{}, true,
				newTileBuildProgressCallback(h.DB, jobID)); err != nil {
				slog.Error("batch update: tile build failed", "error", err)
				batchWarnings = append(batchWarnings, "Routing-Tiles fehlgeschlagen: "+err.Error())
			}
		}
	}

	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		slog.Info("batch update: cancelled during post-processing", "job_id", jobID)
		h.DB.CompleteBackgroundJob(bgCtx, jobID, true, "cancelled")
		return
	}

	slog.Info("batch update: completed", "succeeded", len(succeededTargets), "failed", len(failedRegionDetails), "needs_redownload", len(needsRedownload))
	h.setBackgroundJobI18nMetadata(bgCtx, jobID, adminJobI18n{
		MessageCode: "admin.osm.update_all.completed",
		StatusCode:  "completed",
		EntityKey:   "osm.update_all",
		Params: map[string]any{
			"patched_regions":  len(succeededTargets),
			"needs_redownload": len(needsRedownload),
			"rebuild_tiles":    rebuildTiles,
		},
	})
	h.DB.CompleteBackgroundJob(bgCtx, jobID, false, strings.Join(batchWarnings, "; "))
}
