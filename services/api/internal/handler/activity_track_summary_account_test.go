package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func trackSummaryContractGET(t *testing.T, router chi.Router, account, id, etag string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if account != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, account)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/activities/"+id+"/track-summary", nil).WithContext(ctx)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestTrackSummaryAccountHTTPContract(t *testing.T) {
	fixture := testdb.Open(t)
	a, b := effectiveRequestUser(t, fixture), effectiveRequestUser(t, fixture)
	own, foreign := effectiveRequestActivity(t, fixture, a), effectiveRequestActivity(t, fixture, b)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_enrichment_meta
  (activity_id, path, resample_spacing_m) VALUES ($1,'graph',5),($2,'sql',5)`, own, foreign)
	h := &Handler{DB: &database.DB{Pool: fixture}, Config: &HandlerConfig{DeploymentProfile: "core"}}
	router := chi.NewRouter()
	router.Get("/api/v1/activities/{id}/track-summary", h.ActivityTrackSummary)

	t.Run("access", func(t *testing.T) {
		effectiveRequestProblem(t, trackSummaryContractGET(t, router, "", own, ""),
			http.StatusUnauthorized, "no user ID in context")
		effectiveRequestProblem(t, trackSummaryContractGET(t, router, a, "not-a-uuid", ""),
			http.StatusInternalServerError, "failed to load activity")
		unknown := uuid.NewString()
		checkTrackSummaryNotFound(t, trackSummaryContractGET(t, router, a, foreign, ""), foreign)
		checkTrackSummaryNotFound(t, trackSummaryContractGET(t, router, a, unknown, ""), unknown)
	})

	t.Run("track-summary-cache-and-capabilities", func(t *testing.T) {
		first := trackSummaryContractGET(t, router, a, own, "")
		tag := first.Header().Get("ETag")
		const cache = "private, no-cache, must-revalidate"
		if first.Code != http.StatusOK || tag == "" || first.Header().Get("Cache-Control") != cache {
			t.Fatalf("unexpected initial response: HTTP %d, headers %v, %s", first.Code, first.Header(), first.Body)
		}
		var body struct {
			GraphSnapUsed *bool                                `json:"graph_snap_used"`
			Features      map[string]capabilities.FeatureState `json:"feature_capabilities"`
		}
		if err := json.Unmarshal(first.Body.Bytes(), &body); err != nil || body.GraphSnapUsed == nil || !*body.GraphSnapUsed {
			t.Fatalf("expected persisted graph path: %v, %s", err, first.Body)
		}
		for _, key := range []string{capabilities.KeyActivityTrackSummaryGeo, capabilities.KeyActivityTrackSummarySurface} {
			state, ok := body.Features[key]
			if !ok || state.Available {
				t.Fatalf("core profile feature %q missing or available: %+v", key, body.Features)
			}
		}

		cached := trackSummaryContractGET(t, router, a, own, tag)
		if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 ||
			cached.Header().Get("ETag") != tag || cached.Header().Get("Cache-Control") != cache {
			t.Fatalf("unexpected conditional response: HTTP %d, headers %v, %s", cached.Code, cached.Header(), cached.Body)
		}
		checkTrackSummaryNotFound(t, trackSummaryContractGET(t, router, b, own, tag), own)
		unknown := uuid.NewString()
		checkTrackSummaryNotFound(t, trackSummaryContractGET(t, router, b, unknown, tag), unknown)

		effectiveRequestExec(t, fixture, "UPDATE activity_enrichment_meta SET path='sql' WHERE activity_id=$1", own)
		changed := trackSummaryContractGET(t, router, a, own, tag)
		if changed.Code != http.StatusOK || changed.Header().Get("Cache-Control") != cache ||
			changed.Header().Get("ETag") == "" || changed.Header().Get("ETag") == tag ||
			json.Unmarshal(changed.Body.Bytes(), &body) != nil || body.GraphSnapUsed == nil || *body.GraphSnapUsed {
			t.Fatalf("expected conditional revalidation after persisted path changes: HTTP %d, %s", changed.Code, changed.Body)
		}
	})

}

func checkTrackSummaryNotFound(t *testing.T, rec *httptest.ResponseRecorder, id string) {
	t.Helper()
	if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("ETag") != "" || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("unexpected not-found response: HTTP %d, headers %v, %s", rec.Code, rec.Header(), rec.Body)
	}
	var got map[string]any
	want := map[string]any{
		"type":     "https://skadia.io/errors/Not-Found",
		"title":    "Not Found",
		"status":   float64(http.StatusNotFound),
		"detail":   "activity not found",
		"instance": "/api/v1/activities/" + id + "/track-summary",
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("not-found problem = %v, want %v (decode error: %v)", got, want, err)
	}
}

func TestTrackSummaryAccountFullProfile(t *testing.T) {
	fixture := testdb.Open(t)
	account := effectiveRequestUser(t, fixture)
	activity := effectiveRequestActivity(t, fixture, account)
	osmID := seedActivityStopsTestWay(t, fixture)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_tracks (activity_id, track_full)
   VALUES ($1, ST_GeomFromText('LINESTRING(0 0.25,1 0.25)',4326))`, activity)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, lat, lng)
   VALUES ($1,'summit','Synthetic summit','N',$2,0.25,0.5)`, activity, osmID)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges)
   VALUES ($1,'surface','asphalt',100,80,'[{"from":1,"to":4}]')`, activity)
	effectiveRequestExec(t, fixture, `INSERT INTO activity_enrichment_meta (activity_id, path, resample_spacing_m)
   VALUES ($1,'graph',5)`, activity)

	pool, readonly := activityStopsTestRestrictedStart(t, fixture)
	h := &Handler{DB: &database.DB{Pool: pool}, Config: &HandlerConfig{
		DeploymentProfile: "full",
		RoutingGraphPath:  filepath.Join(t.TempDir(), "graph.bin"),
	}}
	router := chi.NewRouter()
	router.Get("/api/v1/activities/{id}/track-summary", h.ActivityTrackSummary)

	rec := trackSummaryContractGET(t, router, account, activity, "")
	var out activityTrackSummaryResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("Full track summary: HTTP %d: %s", rec.Code, rec.Body)
	}
	for _, key := range []string{capabilities.KeyActivityTrackSummaryGeo, capabilities.KeyActivityTrackSummarySurface} {
		feature, ok := out.FeatureCapabilities[key]
		if !ok || !feature.Available {
			t.Fatalf("Full track summary feature %q missing or unavailable: %+v", key, out.FeatureCapabilities)
		}
	}
	if out.GraphSnapUsed == nil || !*out.GraphSnapUsed || len(out.Surfaces) != 1 ||
		out.Surfaces[0] != (surfaceItem{Type: "asphalt", Percentage: 100, LengthM: 80}) {
		t.Fatalf("unexpected stored surface/path: %s", rec.Body)
	}
	if ranges := out.SurfaceRanges["asphalt"]; len(ranges) != 1 || ranges[0].From != 1 || ranges[0].To != 4 {
		t.Fatalf("unexpected graph surface ranges: %v", ranges)
	}
	if len(out.Summits) != 1 || out.Summits[0].Name != "Synthetic summit" ||
		out.Summits[0].TrackPos == nil || *out.Summits[0].TrackPos != 0.5 {
		t.Fatalf("unexpected projected summit: %s", rec.Body)
	}
	var role, bound string
	if err := pool.QueryRow(t.Context(), `SELECT current_user, COALESCE(current_setting('app.current_user_id', true), '')`).Scan(&role, &bound); err != nil || role != readonly || bound != "" {
		t.Fatalf("pool binding = %q/%q (%v), want readonly and unset account", role, bound, err)
	}
}
