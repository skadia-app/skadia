package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// mapDataScopes are the parts of a full recompute that read imported map data.
var mapDataScopes = []string{"borders", "forests", "settlements", "stops", "summits", "surfaces", "water"}

// lookupProbe counts the weather and place lookups of a recompute.
type lookupProbe struct{ weather, places atomic.Int32 }

func (p *lookupProbe) FetchReadings(context.Context, []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	p.weather.Add(1)
	return nil, nil
}

func (p *lookupProbe) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	p.places.Add(1)
	return &enrichment.GeoResult{City: "Synthetic City"}, nil
}

// withoutMapData runs h like a server without imported map data, on
// connections that require an account.
func withoutMapData(t *testing.T, h *Handler) *lookupProbe {
	t.Helper()
	var imported bool
	if err := h.DB.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM osm_ways)`).Scan(&imported); err != nil || imported {
		t.Fatalf("map data in the test database = %t, %v", imported, err)
	}
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	probe := &lookupProbe{}
	h.Stage1Deps = &enrichment.Stage1Deps{Weather: probe, Geocoder: probe}
	pool, accounts := strict.Open(t)
	h.DB = &database.DB{Pool: pool, Accounts: accounts}
	return probe
}

func skippedScopes(t *testing.T, response map[string]any) []string {
	t.Helper()
	list, _ := response["skipped_scopes"].([]any)
	var out []string
	for _, v := range list {
		out = append(out, v.(string))
	}
	return out
}

// Without map data the editor applies the trim and both kinds of smoothing,
// recomputes everything else and names the parts it left out. What an earlier
// evaluation found on the map stays.
func TestApplyEditsWithoutMapData(t *testing.T) {
	f := userDataFixture{newEditWindowFixture(t)}
	id := f.importedFile(t, "tcx", buildEditWindowTCX())
	ctx := t.Context()

	spike, outlier := editWindowBase.Add(7*time.Minute), editWindowBase.Add(8*time.Minute)
	f.fs.mu.Lock()
	for file, raw := range f.fs.blobs {
		at := "<Time>" + spike.Format(time.RFC3339) + "</Time>"
		before, after, found := strings.Cut(string(raw), at)
		if !found {
			t.Fatalf("no track point at %s", spike)
		}
		f.fs.blobs[file] = []byte(before + at + strings.Replace(after, "<Value>120</Value>", "<Value>190</Value>", 1))
	}
	f.fs.mu.Unlock()
	if _, err := f.pool.Exec(ctx, `INSERT INTO activity_geo_tags (activity_id, category, name) VALUES ($1, 'summit', 'Synthetic Peak')`, id); err != nil {
		t.Fatal(err)
	}

	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	f.putDraft(t, id, append(draftTrim(from, to),
		editor.Edit{Type: editor.EditTypeHRSpikeSmooth, Method: "interpolate", Timestamps: []string{spike.Format(time.RFC3339)}},
		editor.Edit{Type: editor.EditTypeGPSOutlierSmooth, Method: "remove", Timestamps: []string{outlier.Format(time.RFC3339)}}))

	probe := withoutMapData(t, f.h)
	response := f.request(t, f.h.ApplyActivityEdits, http.MethodPost, "/api/v1/activities/"+id+"/edits/apply", id, "")

	if got := skippedScopes(t, response); !slices.Equal(got, mapDataScopes) {
		t.Errorf("skipped_scopes = %v, want %v", got, mapDataScopes)
	}
	if response["id"] != id {
		t.Errorf("response without the activity: %v", response)
	}
	assertWindow(t, "applied", f.windowState(t, id), from, to)
	var heartRate int
	var removed, applied, summit bool
	if err := f.pool.QueryRow(ctx, `SELECT
			(SELECT heart_rate FROM activity_streams WHERE activity_id = $1 AND time = $2),
			(SELECT lat IS NULL FROM activity_streams WHERE activity_id = $1 AND time = $3),
			(SELECT edits_applied_at IS NOT NULL FROM activities WHERE id = $1),
			EXISTS (SELECT FROM activity_geo_tags WHERE activity_id = $1 AND category = 'summit')`,
		id, spike, outlier).Scan(&heartRate, &removed, &applied, &summit); err != nil {
		t.Fatal(err)
	}
	if heartRate != 120 || !removed || !applied || !summit {
		t.Errorf("heart rate = %d, outlier removed = %t, marked as applied = %t, earlier summit kept = %t",
			heartRate, removed, applied, summit)
	}
	if probe.weather.Load() == 0 || probe.places.Load() == 0 {
		t.Errorf("weather lookups = %d, place lookups = %d, want both", probe.weather.Load(), probe.places.Load())
	}
}

// Recomputing everything of a multisport activity finishes without map data;
// a part that is asked for by name is still refused.
func TestRecomputeMultisportWithoutMapData(t *testing.T) {
	h, userID, parent, children := newRecorderMultisport(t)
	owner := h.DB.Pool
	// One leg with GPS is enough for the notice.
	if _, err := owner.Exec(t.Context(), `UPDATE activities SET has_gps = true WHERE id = $1`, children[1]); err != nil {
		t.Fatal(err)
	}
	withoutMapData(t, h)
	post := func(query string) *httptest.ResponseRecorder {
		ctx := context.WithValue(dbaccount.As(t.Context(), userID), middleware.UserIDKey, userID)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", parent)
		req := httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx),
			http.MethodPost, "/api/v1/activities/"+parent+"/recompute"+query, nil)
		w := httptest.NewRecorder()
		h.RecomputeActivity(w, req)
		return w
	}

	w := post("")
	if w.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	response := decodeBody(t, w.Body.String())
	if got := skippedScopes(t, response); !slices.Equal(got, mapDataScopes) {
		t.Errorf("skipped_scopes = %v, want %v", got, mapDataScopes)
	}
	job, _ := response["job_id"].(string)
	if status := waitForJobEnd(t, owner, job); status != "completed" {
		t.Fatalf("recompute job: %s", status)
	}
	var streams int
	if err := owner.QueryRow(t.Context(), `SELECT count(DISTINCT activity_id) FROM activity_streams WHERE activity_id = ANY($1::uuid[])`,
		children[:]).Scan(&streams); err != nil || streams != len(children) {
		t.Errorf("legs with a recomputed stream = %d, want %d: %v", streams, len(children), err)
	}

	for _, query := range []string{"?scope=surfaces", "?scope=streams&scope=geo"} {
		if w := post(query); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: status %d, want 503: %s", query, w.Code, w.Body)
		}
	}
}
