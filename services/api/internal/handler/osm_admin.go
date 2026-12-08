package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

var validRegionID = regexp.MustCompile(`^[a-z0-9_-]+$`)
var geoSearchCache = geosearch.NewCache(10 * time.Minute)
var geoSearchLimiter = geosearch.NewLimiter(60, time.Hour, time.Now)

// ClearGeoSearchCache drops the cached place search results; called when the
// map data changed (an area's OSM rows were imported, updated or removed).
func ClearGeoSearchCache() { geoSearchCache.Clear() }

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
	if r.stopCode() != "" {
		// A stopped job keeps no failure message of its own (see Fail).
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
		       data_date, replication_url, last_updated_at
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
			&dataDate, &reg.ReplicationURL, &lastUpdatedAt); err != nil {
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

// osmRegionDeleteTimeout bounds the removal of one region's rows.
const osmRegionDeleteTimeout = time.Hour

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

	// The deletion holds the geodata slot through its own job row while it
	// removes the region's rows and files.
	entityName := "OSM Delete: " + regionID
	var jobID string
	busy, err := h.DB.BeginGeodataJob(r.Context(), func(tx pgx.Tx) error {
		var insErr error
		jobID, insErr = h.DB.InsertBackgroundJobTx(r.Context(), tx, database.SystemJobUserID, "osm_delete", &regionID, &entityName, 0)
		return insErr
	})
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if busy {
		httputil.WriteJSON(w, http.StatusConflict, adminJobConflictResponse("geodata job already running", adminJobI18n{
			MessageCode: "admin.jobs.already_running",
			StatusCode:  "already_running",
			EntityKey:   "background_job",
			Params:      map[string]any{"job_type": "osm_delete", "region_id": regionID},
		}))
		return
	}
	finishJob := func(errText string) {
		dbCtx, cancel := shortDBContext()
		defer cancel()
		_ = h.DB.CompleteBackgroundJob(dbCtx, jobID, errText != "", errText)
	}

	// The deletion does not depend on the client staying connected: a
	// disconnect must not abort it halfway and fail the job. It is bounded
	// by its own limit instead.
	delCtx, cancelDel := context.WithTimeout(context.WithoutCancel(r.Context()), osmRegionDeleteTimeout)
	defer cancelDel()

	// Delete OSM data associated with this region
	pipeline := &osmregions.Pipeline{Pool: h.DB.Pool}
	if err := pipeline.ClearRegionData(delCtx, regionID); err != nil {
		slog.Error("delete region: clear data failed", "region", regionID, "error", err)
		finishJob(err.Error())
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}

	// The region's country boundaries are gone; drop their rows from the
	// country boundary index. Lookups never use index rows of deleted rows,
	// so this only reclaims space.
	h.DB.RefreshCountryBoundaryIndexInBackground()

	// Delete tracking entry
	h.DB.Pool.Exec(delCtx,
		`DELETE FROM osm_import_regions WHERE region_id = $1`, regionID)

	// Delete PBF files to reclaim disk space
	dataDir := h.Config.OSMDataDir
	pbfPath := filepath.Join(dataDir, regionID+"-latest.osm.pbf")
	os.Remove(pbfPath)
	os.Remove(strings.TrimSuffix(pbfPath, ".osm.pbf") + "-filtered.osm.pbf")
	capabilities.InvalidateCache()
	finishJob("")

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// SearchAddress searches imported map data and reports optional external lookup status.
// GET /api/v1/geo/search?q=...&type=street|place|all&limit=20&lat=1.2&lng=3.4&external=1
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
	}
	if hasLocation {
		opts.Near = &geosearch.Point{Lat: lat, Lng: lng}
	}

	var local geosearch.LocalSearcher
	if h.DB != nil && h.DB.Pool != nil {
		local = geosearch.NewLocalDBSearcher(h.DB.Pool)
	}
	policy := h.geoSearchExternalPolicy(r.Context(), opts.UserID, opts.IncludeExternal)
	svc := geosearch.NewService(geosearch.ServiceConfig{
		Local:        local,
		Policy:       policy,
		Cache:        geoSearchCache,
		QuotaLimiter: h.geoSearchQuotaLimiter(),
	})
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

func (h *Handler) geoSearchExternalPolicy(ctx context.Context, userID string, requested bool) geosearch.ExternalPolicy {
	if !requested || userID == "" || h.DB == nil {
		return geosearch.ExternalPolicyDisabled
	}
	settings, err := h.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil || settings == nil {
		return geosearch.ExternalPolicyDisabled
	}
	if strings.TrimSpace(settings.GeocodeFallbackProvider) == "" || settings.GeocodeFallbackProvider == "off" {
		return geosearch.ExternalPolicyDisabled
	}
	return geosearch.ExternalPolicyDisabled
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
	// Enrichment writes the OSM tables: it holds the geodata slot, so it
	// cannot run beside an import, an update or another geodata job.
	jobID, busy, err := h.insertGeodataJob(r.Context(), userID, "osm_enrichment", nil, &entityName, 100)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if busy {
		writeGeodataBusy(w, "osm_enrichment")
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
	tasks.GoJob(jobID, func(ctx context.Context) {
		defer capabilities.InvalidateCache()
		reporter := &jobReporter{db: h.DB, jobID: jobID, stop: ctx}
		pipeline := &osmregions.Pipeline{Pool: h.DB.Pool, DataDir: h.Config.OSMDataDir, DBURL: os.Getenv("DATABASE_URL")}
		pipeline.RunEnrichmentAndSplitting(ctx, regionFilter, reporter)
		failStoppedJob(ctx, reporter)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

// RetryOSMTopology was removed: BadRouter's CSR graph builder computes topology
// from osm_ways directly (routing/graph/topology.go).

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
	err := h.DB.Pool.QueryRow(r.Context(), `
		SELECT label, replication_url, pbf_path
		FROM osm_import_regions
		WHERE region_id = $1 AND status = 'imported'`, regionID).
		Scan(&label, &replURL, &pbfPath)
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
	region, err := scanOSMUpdateRegion(h.DB.Pool.QueryRow(r.Context(), `
		SELECT `+osmUpdateRegionColumns+`
		FROM osm_import_regions WHERE region_id = $1`, regionID))
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}

	entityName := "OSM Update: " + label
	var jobID string
	busy, err := h.DB.BeginGeodataJob(r.Context(), func(tx pgx.Tx) error {
		var insErr error
		jobID, insErr = h.DB.InsertBackgroundJobTx(r.Context(), tx, userID, "osm_update", nil, &entityName, 0)
		return insErr
	})
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if busy {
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

	tasks.GoJob(jobID, func(jobCtx context.Context) {
		progress := legacyUpdateProgress{r: &jobReporter{db: h.DB, jobID: jobID, stop: jobCtx}}
		out, _ := h.updateRegion(jobCtx, region, progress)
		h.finishRegionUpdateJob(jobID, out, legacyJobStopCode(jobCtx))
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

// finishRegionUpdateJob ends the legacy job row of a single-region update
// with the outcome's message and status. A job whose context ended (stopCode
// set) and whose region did not finish ends with the stop code and no
// failure message of its own.
func (h *Handler) finishRegionUpdateJob(jobID string, out regionUpdateOutcome, stopCode string) {
	ctx, cancel := shortDBContext()
	defer cancel()
	if out.failed() && stopCode != "" {
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, stopCode)
		return
	}
	if !out.failed() {
		h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{
			MessageCode: out.MessageCode,
			StatusCode:  "completed",
			EntityKey:   "osm.update",
			Params:      out.Params,
		})
		_ = h.DB.CompleteBackgroundJob(ctx, jobID, false, "")
		return
	}
	if out.MessageCode != "" {
		h.setBackgroundJobI18nMetadata(ctx, jobID, adminJobI18n{
			MessageCode: out.MessageCode,
			StatusCode:  "failed",
			EntityKey:   "osm.update",
			Params:      out.Params,
		})
	}
	_ = h.DB.CompleteBackgroundJob(ctx, jobID, true, out.Error)
}

// allCategoryIDs returns all known OSM category IDs as fallback for incremental updates.
func allCategoryIDs() []string {
	ids := make([]string, 0, len(osmCategories))
	for id := range osmCategories {
		ids = append(ids, id)
	}
	return ids
}

// BatchUpdateAllRegions triggers an incremental update for all imported regions.
// Each region is patched, reimported with its own categories and enriched
// before the next one starts.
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

	targets, err := h.loadPatchableOSMRegions(r.Context())
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if len(targets) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "Keine Regionen mit Replication-URL vorhanden", r.URL.Path)
		return
	}

	entityName := fmt.Sprintf("Batch Update (%d Regionen)", len(targets))
	var jobID string
	busy, err := h.DB.BeginGeodataJob(r.Context(), func(tx pgx.Tx) error {
		var insErr error
		jobID, insErr = h.DB.InsertBackgroundJobTx(r.Context(), tx, userID, "osm_update_all", nil, &entityName, 0)
		return insErr
	})
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", err.Error(), r.URL.Path)
		return
	}
	if busy {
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

	tasks.GoJob(jobID, func(ctx context.Context) {
		h.runBatchUpdate(ctx, jobID, targets, req.RebuildTiles)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

// runBatchUpdate runs the "update all" job: updateRegions, then the optional
// coverage and tile rebuild. It ends the job row itself.
func (h *Handler) runBatchUpdate(ctx context.Context, jobID string, targets []osmUpdateRegion, rebuildTiles bool) {
	reporter := &jobReporter{db: h.DB, jobID: jobID, stop: ctx}
	outcomes, _ := h.updateRegions(ctx, targets, legacyUpdateProgress{r: reporter}, updateRegionsOptions{})

	finish := func(failed bool, meta *adminJobI18n, errText string) {
		dbCtx, cancel := shortDBContext()
		defer cancel()
		if meta != nil {
			h.setBackgroundJobI18nMetadata(dbCtx, jobID, *meta)
		}
		_ = h.DB.CompleteBackgroundJob(dbCtx, jobID, failed, errText)
	}

	if code := legacyJobStopCode(ctx); code != "" {
		slog.Info("batch update: stopped", "job_id", jobID, "reason", code)
		finish(true, nil, code)
		return
	}

	var (
		updated             int
		reachedImport       int
		needsRedownload     []string
		failedRegionDetails []string
		enrichmentFailures  int
	)
	for _, o := range outcomes {
		switch o.Result {
		case regionUpdated:
			updated++
			reachedImport++
			continue
		case regionNeedsRedownload:
			needsRedownload = append(needsRedownload, o.RegionID)
		case regionImportFailed:
			reachedImport++
		case regionEnrichmentFailed:
			reachedImport++
			enrichmentFailures++
		}
		failedRegionDetails = append(failedRegionDetails, fmt.Sprintf("%s: %s", o.RegionID, o.Error))
	}

	if updated == 0 {
		switch {
		case reachedImport == 0:
			msg := "Keine Regionen konnten gepatcht werden"
			if len(needsRedownload) > 0 {
				msg += ". Neu herunterladen: " + strings.Join(needsRedownload, ", ")
			}
			finish(true, &adminJobI18n{
				MessageCode: "admin.osm.update_all.no_regions_patched",
				StatusCode:  "failed",
				EntityKey:   "osm.update_all",
				Params:      map[string]any{"needs_redownload": needsRedownload},
			}, msg)
		case enrichmentFailures == reachedImport:
			finish(true, &adminJobI18n{
				MessageCode: "admin.osm.update_all.enrichment_failed",
				StatusCode:  "failed",
				EntityKey:   "osm.update_all",
				Params:      map[string]any{"patched_regions": reachedImport},
			}, "Enrichment fehlgeschlagen: "+strings.Join(failedRegionDetails, "; "))
		default:
			finish(true, &adminJobI18n{
				MessageCode: "admin.osm.update_all.failed",
				StatusCode:  "failed",
				EntityKey:   "osm.update_all",
				Params:      map[string]any{"failed_regions": len(failedRegionDetails)},
			}, "Batch-Update fehlgeschlagen: "+strings.Join(failedRegionDetails, "; "))
		}
		return
	}

	var batchWarnings []string
	if len(failedRegionDetails) > 0 {
		batchWarnings = append(batchWarnings, fmt.Sprintf("%d/%d Regionen aktualisiert. Fehlgeschlagen: %s",
			updated, len(outcomes), strings.Join(failedRegionDetails, "; ")))
	}

	// Optional coverage and tile rebuild.
	if rebuildTiles {
		warnings, demMissing := h.rebuildTilesAfterBatchUpdate(ctx, jobID, reporter)
		batchWarnings = append(batchWarnings, warnings...)
		if demMissing {
			finish(false, &adminJobI18n{
				MessageCode: "admin.osm.update_all.completed_tiles_skipped_missing_dem",
				StatusCode:  "completed",
				EntityKey:   "osm.update_all",
				Params:      map[string]any{"patched_regions": updated},
			}, strings.Join(batchWarnings, "; "))
			return
		}
	}

	if code := legacyJobStopCode(ctx); code != "" {
		slog.Info("batch update: stopped during post-processing", "job_id", jobID, "reason", code)
		finish(true, nil, code)
		return
	}

	slog.Info("batch update: completed", "succeeded", updated, "failed", len(failedRegionDetails), "needs_redownload", len(needsRedownload))
	finish(false, &adminJobI18n{
		MessageCode: "admin.osm.update_all.completed",
		StatusCode:  "completed",
		EntityKey:   "osm.update_all",
		Params: map[string]any{
			"patched_regions":  updated,
			"needs_redownload": len(needsRedownload),
			"rebuild_tiles":    rebuildTiles,
		},
	}, strings.Join(batchWarnings, "; "))
}

// rebuildTilesAfterBatchUpdate rebuilds coverage grids and routing tiles
// after an "update all". demMissing is true when no elevation data exists;
// nothing is rebuilt then.
func (h *Handler) rebuildTilesAfterBatchUpdate(ctx context.Context, jobID string, reporter *jobReporter) (warnings []string, demMissing bool) {
	// DEM guard
	hgtDir := filepath.Join(h.Config.DEMDataDir, "glo30")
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
		return []string{"Import + Enrichment OK. Routing-Tiles übersprungen — DEM-Höhendaten fehlen."}, true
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
		warnings = append(warnings, "Coverage-Grids fehlgeschlagen: "+err.Error())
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
			warnings = append(warnings, "Routing-Tiles fehlgeschlagen: "+err.Error())
		}
	}
	return warnings, false
}
