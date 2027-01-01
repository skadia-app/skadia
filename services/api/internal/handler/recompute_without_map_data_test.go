package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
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
func withoutMapData(t *testing.T, h *Handler, observers ...pgx.QueryTracer) *lookupProbe {
	t.Helper()
	var imported bool
	if err := h.DB.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM osm_ways)`).Scan(&imported); err != nil || imported {
		t.Fatalf("map data in the test database = %t, %v", imported, err)
	}
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	probe := &lookupProbe{}
	h.Stage1Deps = &enrichment.Stage1Deps{Weather: probe, Geocoder: probe}
	pool, accounts := strict.Open(t, observers...)
	h.DB = &database.DB{Pool: pool, Accounts: accounts}
	return probe
}

// seedMapData makes the test server one with map data: a single way far from
// every test track.
func seedMapData(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	t.Cleanup(capabilities.InvalidateCache)
	seedActivityStopsTestWay(t, pool)
	capabilities.InvalidateCache()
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

// mapResults is what an activity has from map data.
type mapResults struct {
	summits, settlements, stops, surfaces int
	open                                  []string // rule sources not calculated yet
}

func (f userDataFixture) mapResults(t *testing.T, id string) (got mapResults) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1 AND category = 'summit'),
			(SELECT count(*) FROM activity_geo_tags WHERE activity_id = $1 AND category = 'settlement'),
			(SELECT count(*) FROM activity_stops WHERE activity_id = $1),
			(SELECT count(*) FROM activity_enrichments WHERE activity_id = $1),
			ARRAY(SELECT s FROM unnest(rule_unavailable_sources) s WHERE s IN ('summits', 'borders', 'stops', 'surfaces') ORDER BY s)
		FROM activities WHERE id = $1`, id).
		Scan(&got.summits, &got.settlements, &got.stops, &got.surfaces, &got.open); err != nil {
		t.Fatal(err)
	}
	return got
}

func (f userDataFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

// withMapResults imports a ride with a heart rate spike and gives it results
// that an earlier evaluation found on the map.
func (f userDataFixture) withMapResults(t *testing.T, spike time.Time) string {
	t.Helper()
	raw := string(buildEditWindowTCX())
	at := "<Time>" + spike.Format(time.RFC3339) + "</Time>"
	before, after, found := strings.Cut(raw, at)
	if !found {
		t.Fatalf("no track point at %s", spike)
	}
	// The second part of the ride is higher, for a title that names a summit.
	after = strings.ReplaceAll(after, "<AltitudeMeters>10<", "<AltitudeMeters>40<")
	id := f.importedFile(t, "tcx", []byte(before+at+strings.Replace(after, "<Value>120</Value>", "<Value>190</Value>", 1)))
	f.exec(t, `UPDATE users SET weather_mountain_threshold_m = 20 WHERE id = $1`, f.userID)
	f.exec(t, `INSERT INTO activity_geo_tags (activity_id, category, name)
		VALUES ($1, 'summit', 'Synthetic Peak'), ($1, 'settlement', 'Synthetic Village')`, id)
	f.exec(t, `INSERT INTO activity_stops (activity_id, started_at, ended_at, duration_s)
		VALUES ($1, $2, $2::timestamptz + interval '10 minutes', 600)`, id, editWindowBase.Add(18*time.Minute))
	f.exec(t, `INSERT INTO activity_enrichments (activity_id, category, type, percentage, length_m, ranges)
		VALUES ($1, 'surface', 'synthetic', 100, 80, '[{"from":1,"to":4}]')`, id)
	// Only what the test itself asks for counts.
	f.exec(t, `DELETE FROM background_jobs WHERE user_id = $1`, f.userID)
	f.exec(t, `DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, f.userID)
	f.exec(t, `UPDATE activities SET rule_unavailable_sources = '{}' WHERE id = $1`, id)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM background_jobs WHERE user_id = $1`, f.userID)
	})
	return id
}

// runQueuedRecompute runs the job that recomputes what an edit queued. It
// returns the rows still queued afterwards.
func (f userDataFixture) runQueuedRecompute(t *testing.T) (left int) {
	t.Helper()
	f.exec(t, `DELETE FROM background_jobs WHERE user_id = $1 AND job_type = $2`, f.userID, database.JobTypeStreamRecompute)
	owner := &database.DB{Pool: f.pool}
	if started, err := owner.InsertStreamRecomputeJob(t.Context(), f.userID); err != nil || !started {
		t.Fatalf("nothing queued: %t, %v", started, err)
	}
	worker := "test-worker/" + uuid.NewString()
	job, err := owner.ClaimUserLeaseJob(t.Context(), worker, f.userID, []string{database.JobTypeStreamRecompute}, srTTL)
	if err != nil || job == nil {
		t.Fatalf("claim: %v, %v", job, err)
	}
	if err := f.h.runStreamRecomputeJob(dbaccount.As(t.Context(), f.userID), job, worker, srTTL); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_derived_recompute_queue WHERE user_id = $1`, f.userID).Scan(&left); err != nil {
		t.Fatal(err)
	}
	return left
}

// Without map data the editor applies the trim and both kinds of smoothing,
// recomputes everything else and names the parts it left out. What an earlier
// evaluation found on the map stays after smoothing. After a trim it belongs to
// another course: it is gone before the title is built and open for a later
// recompute. The queued job changes neither.
func TestApplyEditsWithoutMapData(t *testing.T) {
	spike, outlier := editWindowBase.Add(7*time.Minute), editWindowBase.Add(8*time.Minute)
	from, to := editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)
	smoothing := []editor.Edit{
		{Type: editor.EditTypeHRSpikeSmooth, Method: "interpolate", Timestamps: []string{spike.Format(time.RFC3339)}},
		{Type: editor.EditTypeGPSOutlierSmooth, Method: "remove", Timestamps: []string{outlier.Format(time.RFC3339)}},
	}
	for name, tc := range map[string]struct {
		edits       []editor.Edit
		from, to    time.Time
		want        mapResults
		summitTitle bool
	}{
		"smoothing": {smoothing, editWindowBase, editWindowBase.Add(30 * time.Minute),
			mapResults{summits: 1, settlements: 1, stops: 1, surfaces: 1, open: []string{}}, true},
		"trim and smoothing": {append(draftTrim(from, to), smoothing...), from, to,
			mapResults{open: []string{"borders", "stops", "summits", "surfaces"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := userDataFixture{newEditWindowFixture(t)}
			id := f.withMapResults(t, spike)
			f.putDraft(t, id, tc.edits)
			probe := withoutMapData(t, f.h)
			response := f.request(t, f.h.ApplyActivityEdits, http.MethodPost, "/api/v1/activities/"+id+"/edits/apply", id, "")

			if got := skippedScopes(t, response); !slices.Equal(got, mapDataScopes) {
				t.Errorf("skipped_scopes = %v, want %v", got, mapDataScopes)
			}
			if response["id"] != id {
				t.Errorf("response without the activity: %v", response)
			}
			assertWindow(t, "applied", f.windowState(t, id), tc.from, tc.to)
			var heartRate int
			var removed, applied bool
			var title string
			if err := f.pool.QueryRow(t.Context(), `SELECT
					(SELECT heart_rate FROM activity_streams WHERE activity_id = $1 AND time = $2),
					(SELECT lat IS NULL FROM activity_streams WHERE activity_id = $1 AND time = $3),
					edits_applied_at IS NOT NULL, COALESCE(title_auto, '') FROM activities WHERE id = $1`,
				id, spike, outlier).Scan(&heartRate, &removed, &applied, &title); err != nil {
				t.Fatal(err)
			}
			if heartRate != 120 || !removed || !applied {
				t.Errorf("heart rate = %d, outlier removed = %t, marked as applied = %t", heartRate, removed, applied)
			}
			if strings.Contains(title, "Synthetic Peak") != tc.summitTitle {
				t.Errorf("title = %q, want the summit in it: %t", title, tc.summitTitle)
			}
			if probe.weather.Load() == 0 || probe.places.Load() == 0 {
				t.Errorf("weather lookups = %d, place lookups = %d, want both", probe.weather.Load(), probe.places.Load())
			}
			if got := f.mapResults(t, id); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("after applying: %+v, want %+v", got, tc.want)
			}

			if left := f.runQueuedRecompute(t); left != 0 {
				t.Errorf("%d rows left in the queue", left)
			}
			if got := f.mapResults(t, id); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("after the queued job: %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The training load counts the heart rate, so smoothing it renews the load, also
// of a recording without a distance, whose totals stay the same.
func TestHeartRateSmoothingRenewsLoad(t *testing.T) {
	f := userDataFixture{newEditWindowFixture(t)}
	spike := editWindowBase.Add(7 * time.Minute)
	raw := regexp.MustCompile(`<Position>.*?</Position>|<DistanceMeters>.*?</DistanceMeters>`).ReplaceAllString(string(buildEditWindowTCX()), "")
	before, after, found := strings.Cut(raw, "<Time>"+spike.Format(time.RFC3339)+"</Time>")
	if !found {
		t.Fatalf("no track point at %s", spike)
	}
	after = strings.Replace(after, "<Value>120</Value>", "<Value>190</Value>", 1)
	id := f.importedFile(t, "tcx", []byte(before+"<Time>"+spike.Format(time.RFC3339)+"</Time>"+after))
	f.exec(t, `DELETE FROM background_jobs WHERE user_id = $1`, f.userID)
	f.exec(t, `DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, f.userID)
	f.putDraft(t, id, []editor.Edit{{Type: editor.EditTypeHRSpikeSmooth, Method: "interpolate", Timestamps: []string{spike.Format(time.RFC3339)}}})
	withoutMapData(t, f.h)
	f.h.PMC = &pmc.Service{DB: f.h.DB}
	load := func() (tss float64) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(computed_tss, 0) FROM activities WHERE id = $1`, id).Scan(&tss); err != nil {
			t.Fatal(err)
		}
		return tss
	}
	f.request(t, f.h.ApplyActivityEdits, http.MethodPost, "/api/v1/activities/"+id+"/edits/apply", id, "")
	withSpike := load()
	if left := f.runQueuedRecompute(t); left != 0 {
		t.Errorf("%d rows left in the queue", left)
	}
	if got := load(); got <= 0 || got >= withSpike {
		t.Errorf("load = %v after smoothing a spike, %v before", got, withSpike)
	}
}

// While the rebuild after a trim is pending, whoever builds a title removes the
// results of the earlier course, but only on a server without map data. With map
// data the rebuild replaces them and does not build the title again, so a title
// built before it must still find them. A failed check removes nothing.
func TestTitleBeforePendingRebuild(t *testing.T) {
	kept := mapResults{summits: 1, settlements: 1, stops: 1, surfaces: 1, open: []string{}}
	removed := mapResults{open: []string{"borders", "stops", "summits", "surfaces"}}
	servers := map[string]struct {
		prepare func(*testing.T, userDataFixture)
		want    mapResults
	}{
		"map data":    {func(t *testing.T, f userDataFixture) { seedMapData(t, f.pool) }, kept},
		"no map data": {func(t *testing.T, f userDataFixture) { withoutMapData(t, f.h) }, removed},
		"failed check": {func(t *testing.T, f userDataFixture) {
			withoutMapData(t, f.h, testdb.FailQueries("FROM osm_ways WHERE highway IS NOT NULL"))
		}, kept},
	}
	recompute := func(scope ...string) func(*testing.T, userDataFixture, string) error {
		return func(t *testing.T, f userDataFixture, id string) error {
			named := map[string]bool{}
			for _, s := range scope {
				named[s] = true
			}
			return f.h.reprocessActivity(dbaccount.As(t.Context(), f.userID), id, f.userID, named, 0, false, nil)
		}
	}
	backfill := func(t *testing.T, f userDataFixture, id string) error {
		return f.h.backfillActivity(dbaccount.As(t.Context(), f.userID), f.userID, id, nil, nil)
	}
	for _, tc := range []struct {
		name, server string
		fileless     bool
		settled      bool // no rebuild is pending
		run          func(*testing.T, userDataFixture, string) error
	}{
		{name: "title", server: "map data", run: recompute("auto_title")},
		{name: "title", server: "no map data", run: recompute("auto_title")},
		{name: "title", server: "failed check", run: recompute("auto_title")},
		{name: "metrics and title", server: "map data", run: recompute("metrics", "auto_title")},
		{name: "metrics and title", server: "no map data", run: recompute("metrics", "auto_title")},
		{name: "metrics and title", server: "failed check", run: recompute("metrics", "auto_title")},
		{name: "without a file", server: "map data", fileless: true, run: recompute("metrics", "auto_title")},
		{name: "without a file", server: "no map data", fileless: true, run: recompute("metrics", "auto_title")},
		// With map data a backfill finds the places again itself.
		{name: "backfill", server: "no map data", run: backfill},
		{name: "backfill without a pending rebuild", server: "no map data", settled: true, run: backfill},
	} {
		t.Run(tc.name+"/"+tc.server, func(t *testing.T) {
			f := userDataFixture{newEditWindowFixture(t)}
			id := f.withMapResults(t, editWindowBase.Add(7*time.Minute))
			want := servers[tc.server].want
			if tc.settled {
				want = kept
			} else {
				f.exec(t, `INSERT INTO activity_derived_recompute_queue (activity_id, user_id, rebuild_track_at) VALUES ($1, $2, clock_timestamp())`, id, f.userID)
			}
			if tc.fileless {
				f.exec(t, `UPDATE activities SET file_id = NULL WHERE id = $1`, id)
			}
			f.exec(t, `UPDATE activities SET title_auto = NULL WHERE id = $1`, id)
			servers[tc.server].prepare(t, f)

			if err := tc.run(t, f, id); err != nil {
				t.Fatal(err)
			}
			if got := f.mapResults(t, id); !reflect.DeepEqual(got, want) {
				t.Errorf("map results = %+v, want %+v", got, want)
			}
			var title string
			if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(title_auto, '') FROM activities WHERE id = $1`, id).Scan(&title); err != nil {
				t.Fatal(err)
			}
			if title == "" || strings.Contains(title, "Synthetic Peak") != (want.summits > 0) {
				t.Errorf("title = %q, want one with the summit in it: %t", title, want.summits > 0)
			}
		})
	}
}

// As long as nobody knows whether there is map data, nothing is applied,
// recomputed or removed; the queued job tries again.
func TestRecomputeWithFailedMapDataCheck(t *testing.T) {
	f := userDataFixture{newEditWindowFixture(t)}
	id := f.withMapResults(t, editWindowBase.Add(7*time.Minute))
	f.putDraft(t, id, draftTrim(editWindowBase.Add(5*time.Minute), editWindowBase.Add(15*time.Minute)))
	withoutMapData(t, f.h, testdb.FailQueries("FROM osm_ways WHERE highway IS NOT NULL"))
	before, window := f.mapResults(t, id), f.windowState(t, id)

	for name, serve := range map[string]http.HandlerFunc{"apply": f.h.ApplyActivityEdits, "recompute": f.h.RecomputeActivity} {
		ctx := context.WithValue(dbaccount.As(t.Context(), f.userID), middleware.UserIDKey, f.userID)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", id)
		w := httptest.NewRecorder()
		serve(w, httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx), http.MethodPost, "/", nil))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), capabilities.ReasonCheckFailed) {
			t.Errorf("%s: status %d: %s", name, w.Code, w.Body)
		}
	}
	if n := f.trimRecords(t, id); n != 0 || !reflect.DeepEqual(f.windowState(t, id), window) {
		t.Errorf("%d trims recorded, window %+v, want none and %+v", n, f.windowState(t, id), window)
	}

	f.exec(t, `INSERT INTO activity_derived_recompute_queue (activity_id, user_id, rebuild_track_at) VALUES ($1, $2, clock_timestamp())`, id, f.userID)
	if left := f.runQueuedRecompute(t); left != 1 {
		t.Errorf("%d rows left in the queue, want the failed one", left)
	}
	if got := f.mapResults(t, id); !reflect.DeepEqual(got, before) {
		t.Errorf("map results = %+v, want unchanged %+v", got, before)
	}

	reporter := &recordingReporter{}
	err := f.h.runRecomputeTask(dbaccount.As(t.Context(), f.userID), tasks.RunContext{
		JobID: uuid.NewString(), UserID: f.userID, Params: json.RawMessage(`{}`), Event: json.RawMessage(`{}`), Reporter: reporter})
	if err == nil || tasks.IsPermanent(err) {
		t.Errorf("bulk run = %v, want an error that is tried again", err)
	}
}

// A bulk run says in its result what it left out, unless no activity has GPS.
func TestBulkRecomputeNamesLeftOutParts(t *testing.T) {
	f := userDataFixture{newEditWindowFixture(t)}
	id := f.withMapResults(t, editWindowBase.Add(7*time.Minute))
	withoutMapData(t, f.h)
	ctx := dbaccount.As(t.Context(), f.userID)
	for _, gps := range []bool{true, false} {
		if !gps {
			f.fs.mu.Lock()
			for file, raw := range f.fs.blobs {
				f.fs.blobs[file] = regexp.MustCompile(`<Position>.*?</Position>`).ReplaceAll(raw, nil)
			}
			f.fs.mu.Unlock()
		}
		reporter := &recordingReporter{}
		processed, failed, err := f.h.runBulkRecompute(ctx, f.userID, database.ReprocessFilter{IDs: []string{id}}, planForTest(t, f.h, nil), reporter)
		if err != nil || processed != 1 || failed != 0 {
			t.Fatalf("GPS %t: processed %d, failed %d: %v", gps, processed, failed, err)
		}
		_, params := reporter.message(t)
		var want []string
		if gps {
			want = mapDataScopes
		}
		if got := skippedScopes(t, params); !slices.Equal(got, want) {
			t.Errorf("GPS %t: skipped_scopes = %v, want %v", gps, got, want)
		}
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
