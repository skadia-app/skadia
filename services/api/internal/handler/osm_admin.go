package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/geocoding"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
	"github.com/skadia-app/skadia/services/api/internal/geosearch/geoareas"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	osmregions "github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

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
	maps.Copy(resp, legacy)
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
	writeJobMetadata(ctx, h.DB, jobID, meta)
}

func writeJobMetadata(ctx context.Context, db *database.DB, jobID string, meta adminJobI18n) {
	raw, err := json.Marshal(meta)
	if err != nil {
		slog.Warn("background job i18n metadata marshal failed", "job_id", jobID, "error", err)
		return
	}
	if _, err := db.Pool.Exec(dbaccount.System(ctx, dbaccount.Jobs), `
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	writeJobMetadata(ctx, r.db, r.jobID, meta)
}

type osmStatusCounts struct {
	ways, lifts, pistes, pisteAreas, waterways, forests       int64
	glaciers, wetlands, routes, boundaries, landuse, railways int64
}

type osmTableCount struct {
	table string
	ptr   *int64
}

func (c *osmStatusCounts) tables() []osmTableCount {
	return []osmTableCount{
		{"osm_ways", &c.ways}, {"osm_lifts", &c.lifts}, {"osm_pistes", &c.pistes},
		{"osm_piste_areas", &c.pisteAreas},
		{"osm_waterways", &c.waterways}, {"osm_forests", &c.forests},
		{"osm_glaciers", &c.glaciers}, {"osm_wetlands", &c.wetlands},
		{"osm_routes", &c.routes}, {"osm_boundaries", &c.boundaries},
		{"osm_landuse", &c.landuse}, {"osm_railways", &c.railways},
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
	var counts osmStatusCounts
	for _, tc := range counts.tables() {
		if err := h.DB.Pool.QueryRow(ctx,
			`SELECT COALESCE(reltuples, 0)::bigint FROM pg_class WHERE relname = $1`,
			tc.table).Scan(tc.ptr); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("osm status: approximate row count failed", "table", tc.table, "error", err)
		}
	}

	hasData := len(categories) > 0 || counts.ways > 0 || counts.lifts > 0 || counts.routes > 0

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"categories": categories,
		"ways":       counts.ways,
		"lifts":      counts.lifts,
		"pistes":     counts.pistes + counts.pisteAreas,
		"waterways":  counts.waterways,
		"forests":    counts.forests,
		"glaciers":   counts.glaciers,
		"wetlands":   counts.wetlands,
		"routes":     counts.routes,
		"boundaries": counts.boundaries,
		"landuse":    counts.landuse,
		"railways":   counts.railways,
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
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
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

var osmDiskTables = []string{
	"osm_pois", "osm_ways", "osm_lifts", "osm_waterways", "osm_waters",
	"osm_forests", "osm_glaciers", "osm_wetlands", "osm_boundaries",
	"osm_pistes", "osm_piste_areas", "osm_routes", "osm_import_regions",
	"osm_landuse", "osm_railways",
	"enrichment.raster_tiles",
	// Importer staging tables may still be present after an import.
	"planet_osm_ways", "planet_osm_nodes", "planet_osm_rels",
}

// GetOSMDiskUsage returns estimated disk usage of OSM tables.
// Uses direct query instead of view for robustness (view may not exist or have permission issues).
// GET /api/v1/admin/osm-disk-usage
func (h *Handler) GetOSMDiskUsage(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyOSMImport) {
		return
	}
	type tableSize struct {
		Tablename  string `json:"tablename"`
		TotalBytes int64  `json:"total_bytes"`
	}
	var tables []tableSize
	var totalBytes int64

	for _, tbl := range osmDiskTables {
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
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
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
	if !ok || !h.requireAdminWork(w, r) {
		return
	}

	var req struct {
		Regions []string `json:"regions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid request body", r.URL.Path)
		return
	}

	// Concurrent-Guard: nur ein Enrichment gleichzeitig
	if running, _ := h.DB.HasRunningJobGlobal(dbaccount.System(r.Context(), dbaccount.Jobs), "osm_enrichment"); running {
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
		if err := h.DB.Pool.QueryRow(dbaccount.System(r.Context(), dbaccount.Maps),
			`SELECT count(*) FROM osm_way_regions WHERE region_id = ANY($1)`, req.Regions).Scan(&wayCount); err != nil {
			slog.Error("osm enrichment: way pre-check failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "way pre-check failed", r.URL.Path)
			return
		}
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
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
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
	h.goLegacyJob(context.Background(), jobID, "osm_enrichment", "", func(ctx context.Context) {
		h.runOSMEnrichment(ctx, jobID, regionFilter)
	})

	httputil.WriteJSON(w, http.StatusAccepted, adminJobAcceptedResponse(jobID, nil, jobMeta))
}

func (h *Handler) runOSMEnrichment(ctx context.Context, jobID, regionFilter string) {
	defer capabilities.InvalidateCache()
	reporter := &jobReporter{db: h.DB, jobID: jobID, stop: ctx}
	maps := h.DB.MapPool()
	pipeline := &osmregions.Pipeline{Pool: maps, DataDir: h.Config.OSMDataDir, DBURL: h.Config.MapDatabaseURL}
	pipeline.RunEnrichmentAndSplitting(ctx, regionFilter, reporter)
	h.recordGeodataChange(maps, geodataChange{kinds: []geodata.ReloadKind{geodata.ReloadOSM}})
	failStoppedJob(ctx, reporter)
}

// RetryOSMTopology was removed: BadRouter's CSR graph builder computes topology
// from osm_ways directly (routing/graph/topology.go).
