package handler

import (
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/edgetags"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
)

// trackSummaryCacheControl: track-summary content depends on enrichment
// progress — `activity_geo_tags` rows are added asynchronously. A long
// max-age would let the browser serve stale "no summits yet" responses for
// hours after enrichment completes. Force revalidation every request; the
// SHA1 ETag short-circuits unchanged payloads to a 304 (no body), so the
// cost is one round-trip per request.
//
// Regression-guarded by TestTrackSummaryCacheControl_RegressionGuard —
// any change here without explicit reasoning will fail that test.
var trackSummaryCacheControl = httpcache.PrivateMustRevalidate

type activityTrackSummaryResponse struct {
	ForestPct       *float64                         `json:"forest_pct"`
	ProtectedPct    *float64                         `json:"protected_pct"`
	ForestRanges    []edgetags.CoordRange            `json:"forest_ranges"`
	ProtectedRanges []edgetags.CoordRange            `json:"protected_ranges"`
	SacRanges       map[string][]edgetags.CoordRange `json:"sac_ranges"`
	MtbRanges       map[string][]edgetags.CoordRange `json:"mtb_ranges"`
	VfRanges        map[string][]edgetags.CoordRange `json:"vf_ranges"`
	VfUnknownRanges []edgetags.CoordRange            `json:"vf_unknown_ranges"`
	VfUnknownPct    *float64                         `json:"vf_unknown_pct,omitempty"`
	SurfaceRanges   map[string][]edgetags.CoordRange `json:"surface_ranges"`
	HighwayRanges   map[string][]edgetags.CoordRange `json:"highway_ranges"`
	Surfaces        []surfaceItem                    `json:"surfaces"`
	Highways        []surfaceItem                    `json:"highways"`
	Summits         []geoTagItem                     `json:"summits"`
	Waters          []waterItem                      `json:"waters"`
	Settlements     []geoTagItem                     `json:"settlements"`
	// GraphSnapUsed indicates which enrichment path was taken for surface/highway data.
	// nil = not yet enriched; true = graph (map-snap) path with range data;
	// false = SQL fallback path (ranges absent). Read from activity_enrichment_meta,
	// written by EnrichTrackAnalysis at enrichment time.
	GraphSnapUsed *bool `json:"graph_snap_used"`
	// ResampleSpacingM is the uniform point spacing used during track resampling.
	// The frontend uses this for stream-index mapping when interpreting range data.
	ResampleSpacingM    float64                              `json:"resample_spacing_m"`
	FeatureCapabilities map[string]capabilities.FeatureState `json:"feature_capabilities,omitempty"`
}

type surfaceItem struct {
	Type       string  `json:"type"`
	Percentage float64 `json:"percentage"`
	LengthM    float64 `json:"length_m"`
}

type geoTagItem struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	Name     string   `json:"name"`
	OSMType  *string  `json:"osm_type"`
	OSMID    *int64   `json:"osm_id"`
	Lat      *float64 `json:"lat"`
	Lng      *float64 `json:"lng"`
	EleM     *float64 `json:"ele_m"`
	DistM    *float64 `json:"dist_m"`
	TrackPos *float64 `json:"track_pos"`
}

type waterItem struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	OSMID    *int64   `json:"osm_id"`
	Lat      *float64 `json:"lat"`
	Lng      *float64 `json:"lng"`
	EleM     *float64 `json:"ele_m"`
	DistM    *float64 `json:"dist_m"`
	TrackPos *float64 `json:"track_pos"`
}

type trackSummaryEnrichmentRow = database.TrackSummaryEnrichmentRow

type trackSummaryGeoTagRow = database.TrackSummaryGeoTagRow

// ActivityTrackSummary returns the consolidated per-track enrichment summary for one activity.
func (h *Handler) ActivityTrackSummary(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	activityID := chi.URLParam(r, "id")
	if activityID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing activity ID", r.URL.Path)
		return
	}

	// Capabilities describe deployment-wide artifacts. Probe before opening
	// the account transaction so a probe never acquires a second connection
	// while that transaction is holding one.
	caps := h.detectCapabilitiesForGate(r.Context())
	readEnrichments, readGeoTags := activityTrackSummaryReadPlan(caps)
	data, err := h.DB.GetOwnedTrackSummary(r.Context(), userID, activityID, readEnrichments, readGeoTags)
	if err != nil {
		writeTrackSummaryReadError(w, r, activityID, err)
		return
	}

	summary, err := buildTrackSummary(data.Enrichments, data.GeoTags, data.EnrichmentPath)
	if err != nil {
		slog.Error("activity track summary: build failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to build track summary", r.URL.Path)
		return
	}
	summary.FeatureCapabilities = activityTrackSummaryFeatureCapabilities(caps)

	body, err := json.Marshal(summary)
	if err != nil {
		slog.Error("activity track summary: marshal failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to encode track summary", r.URL.Path)
		return
	}
	sum := sha1.Sum(body)
	etag := fmt.Sprintf(`"%x"`, sum[:])

	w.Header().Set("Content-Type", "application/json")
	httpcache.Set(w.Header(), trackSummaryCacheControl)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		slog.Error("activity track summary: write failed", "activity_id", activityID, "error", err)
	}
}

func activityTrackSummaryFeatureCapabilities(caps capabilities.Capabilities) map[string]capabilities.FeatureState {
	out := make(map[string]capabilities.FeatureState, 2)
	for _, key := range []string{capabilities.KeyActivityTrackSummaryGeo, capabilities.KeyActivityTrackSummarySurface} {
		if state, ok := caps.Features[key]; ok {
			out[key] = state
		}
	}
	return out
}

func activityTrackSummaryReadPlan(caps capabilities.Capabilities) (readEnrichments bool, readGeoTags bool) {
	geoAvailable := caps.FeatureEnabled(capabilities.KeyActivityTrackSummaryGeo)
	surfaceAvailable := caps.FeatureEnabled(capabilities.KeyActivityTrackSummarySurface)
	return geoAvailable || surfaceAvailable, geoAvailable
}

func writeTrackSummaryReadError(w http.ResponseWriter, r *http.Request, activityID string, err error) {
	if errors.Is(err, database.ErrActivityNotFound) {
		httpcache.Set(w.Header(), httpcache.NoStore)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	detail := "failed to load activity"
	switch {
	case errors.Is(err, database.ErrTrackSummaryEnrichments):
		detail = "failed to load activity enrichments"
	case errors.Is(err, database.ErrTrackSummaryGeoTags):
		detail = "failed to load activity geo tags"
	case errors.Is(err, database.ErrTrackSummaryMeta):
		detail = "failed to load enrichment meta"
	}
	slog.Error("activity track summary: "+detail, "activity_id", activityID, "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", detail, r.URL.Path)
}

// addTypeRanges records the stretches of one surface, way type or difficulty
// grade. A row stored without stretches is left out, so every key of the map
// holds at least one stretch: the analysis without routing tiles stores only
// the share of a type or grade.
func addTypeRanges(dst *map[string][]edgetags.CoordRange, key string, ranges []edgetags.CoordRange) {
	if len(ranges) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[string][]edgetags.CoordRange)
	}
	(*dst)[key] = ranges
}

func buildTrackSummary(
	enrichments []database.TrackSummaryEnrichmentRow,
	geoTags []trackSummaryGeoTagRow,
	enrichmentPath *string,
) (*activityTrackSummaryResponse, error) {
	out := &activityTrackSummaryResponse{
		ResampleSpacingM: enrichment.TrackResampleSpacingM,
	}

	for _, row := range enrichments {
		switch row.Category {
		case "forest_pct":
			out.ForestPct = &row.Percentage
			out.ForestRanges = row.Ranges
		case "protected_pct":
			out.ProtectedPct = &row.Percentage
			out.ProtectedRanges = row.Ranges
		case "surface":
			out.Surfaces = append(out.Surfaces, surfaceItem{
				Type:       row.Type,
				Percentage: row.Percentage,
				LengthM:    derefFloat64(row.LengthM),
			})
			addTypeRanges(&out.SurfaceRanges, row.Type, row.Ranges)
		case "highway":
			out.Highways = append(out.Highways, surfaceItem{
				Type:       row.Type,
				Percentage: row.Percentage,
				LengthM:    derefFloat64(row.LengthM),
			})
			addTypeRanges(&out.HighwayRanges, row.Type, row.Ranges)
		case "sac_scale":
			addTypeRanges(&out.SacRanges, row.Type, row.Ranges)
		case "mtb_scale":
			addTypeRanges(&out.MtbRanges, row.Type, row.Ranges)
		case "vf_scale":
			addTypeRanges(&out.VfRanges, row.Type, row.Ranges)
		case "vf_unknown":
			out.VfUnknownRanges = row.Ranges
			pct := row.Percentage
			out.VfUnknownPct = &pct
		}
	}

	// Set graph_snap_used from the persisted enrichment path in activity_enrichment_meta.
	// nil = activity not yet enriched via EnrichTrackAnalysis.
	// "graph" = viterbi map-snap path (ranges are coordinate-index aligned).
	// "sql"   = PostGIS lateral-join fallback (ranges absent, percentages only).
	if enrichmentPath != nil {
		usedGraph := *enrichmentPath == "graph"
		out.GraphSnapUsed = &usedGraph
	}
	// enrichmentPath == nil: GraphSnapUsed stays nil (not yet enriched)

	for _, row := range geoTags {
		switch row.Category {
		case "summit", "pass":
			out.Summits = append(out.Summits, geoTagItemFromRow(row))
		case "still_water":
			out.Waters = append(out.Waters, waterItemFromRow(row, "still"))
		case "flowing_water":
			out.Waters = append(out.Waters, waterItemFromRow(row, "flowing"))
		case "settlement":
			out.Settlements = append(out.Settlements, geoTagItemFromRow(row))
		}
	}

	return out, nil
}

func geoTagItemFromRow(row trackSummaryGeoTagRow) geoTagItem {
	return geoTagItem(row)
}

func waterItemFromRow(row trackSummaryGeoTagRow, kind string) waterItem {
	return waterItem{
		ID:       row.ID,
		Category: row.Category,
		Kind:     kind,
		Name:     row.Name,
		OSMID:    row.OSMID,
		Lat:      row.Lat,
		Lng:      row.Lng,
		EleM:     row.EleM,
		DistM:    row.DistM,
		TrackPos: row.TrackPos,
	}
}
