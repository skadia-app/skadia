package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// The recompute of a merged recording: by the merging process, by the background
// job after that process ended, and next to other changes. The recordings are a
// synthetic run in laps, positions on one device and the rest on another.

const (
	fuSeconds = 2490
	fuLapS    = 400
)

// fuStart is a Monday in UTC and already Tuesday where the run takes place.
var fuStart = time.Date(2024, 5, 6, 23, 30, 0, 0, time.UTC)

type fuEnv struct {
	*rvtEnv
	weather fusionWeatherProbe
}

type fuGeocoder struct{}

func (fuGeocoder) Reverse(context.Context, *database.DB, string, float64, float64) (*enrichment.GeoResult, error) {
	return &enrichment.GeoResult{City: "Synthetic City", Country: "Synthetic Country", CountryCode: "ZZ"}, nil
}

func newFUEnv(t *testing.T) *fuEnv {
	t.Helper()
	e := &fuEnv{rvtEnv: newRVTEnv(t)}
	e.srCleanupJobs()
	t.Cleanup(shutdown.Reset)
	e.setSwitch(false)
	e.exec(`UPDATE user_enrichment_settings SET enable_stop_detection = true, enable_ascent_detection = true, enable_interval_detection = true,
		enable_lap_detection = true, enable_lift_detection = true WHERE user_id = $1`, e.userID)
	e.exec(`INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, threshold_speed_mps) VALUES ($1, 1, 0, 'speed', 3.5)`, e.userID)
	e.exec(`UPDATE users SET ftp_w = 250 WHERE id = $1`, e.userID)
	dir := t.TempDir()
	e.h.ShadowFS = shadowfs.NewUnifiedShadowFS(e.pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 0, "", "", "")
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}
	e.h.Stage1Deps = &enrichment.Stage1Deps{Weather: &e.weather, Geocoder: fuGeocoder{}}
	e.course()
	return e
}

// course puts a segment on the first half of the lap and a summit beside it.
func (e *fuEnv) course() {
	e.t.Helper()
	points := fuPositions()
	var line []string
	for i := 0; i <= fuLapS/2; i += 10 {
		line = append(line, fmtLngLat(*points[i].Lng, *points[i].Lat))
	}
	segment := uuid.NewString()
	e.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type) VALUES ($1, $2, 'Half lap', 'foot', 'standard')`, segment, e.userID)
	e.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from) VALUES ($1, $2, 1, ST_GeomFromText($3, 4326), '2000-01-01')`,
		uuid.NewString(), segment, "LINESTRING("+strings.Join(line, ",")+")")
	summit := 992_000_000_000 + time.Now().UnixNano()%1_000_000_000
	e.exec(`INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom)
		VALUES ($1, 'N', 'Synthetic Peak', 'summit', 'natural', 'peak', 500, ST_SetSRID(ST_MakePoint($2, $3), 4326))`, summit, *points[fuLapS/4].Lng, *points[fuLapS/4].Lat)
	e.t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, summit) })
}

// source stores a recording of the run. Its training load and its time zone are
// values that the merged activity must not keep.
func (e *fuEnv) source(points []model.StreamPoint) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO activities (id, user_id, title, sport_type, parsed_sport_type, fit_sport_id, started_at, ended_at, elapsed_time_s, moving_time_s,
			distance_m, elevation_gain_m, elevation_loss_m, timezone, computed_tss, tss_method, enrichment_status)
		VALUES ($1, $2, 'Original', 'running', 'running', 1, $3, $4, $5, $5, 7800, 60, 60, 'UTC', 1, 'pace', 'complete')`,
		id, e.userID, fuStart, fuStart.Add((fuSeconds-1)*time.Second), fuSeconds-1)
	if len(points) > 0 {
		insertStreams(e.t, e.h.DB, id, points)
		e.exec(`UPDATE activities SET start_location = ST_SetSRID(ST_MakePoint($2, $3), 4326) WHERE id = $1`, id, points[0].Lng, points[0].Lat)
	}
	return id
}

// fuPositions is what the first device recorded, fuBody what the second did.
func fuPositions() []model.StreamPoint {
	points := lapLoopStream(fuStart, 0, fuSeconds, fuLapS)
	for i := range points {
		points[i].DistanceM = new(float64(i) * 7800 / fuSeconds)
		points[i].SpeedMS = new(7800.0 / fuSeconds)
		points[i].AltitudeM = new(500 + 5*math.Sin(2*math.Pi*float64(i)/(fuLapS+15)))
	}
	return points
}

func fuBody() []model.StreamPoint {
	points := make([]model.StreamPoint, fuSeconds)
	for i := range points {
		watts := int16(130)
		if i >= 60 && (i-60)/50%2 == 0 {
			watts = 310
		}
		points[i] = model.StreamPoint{Time: fuStart.Add(time.Duration(i) * time.Second), HeartRate: new(int16(150)), PowerW: new(watts),
			Cadence: new(int16(85)), GroundContactTimeMs: new(int16(250))}
	}
	return points
}

var fuFields = []string{"hr", "power", "cadence", "gct"}

// request merges the two recordings, with the positions of the first.
func (e *fuEnv) request() FusionMergeRequest {
	e.t.Helper()
	a, b := e.source(fuPositions()), e.source(fuBody())
	req := FusionMergeRequest{Sources: []string{a, b}, FieldMap: map[string]string{"gps": a}}
	for _, field := range fuFields {
		req.FieldMap[field] = b
	}
	return req
}

// fuGate holds the recompute of a merged activity at one stage.
type fuGate struct {
	t       *testing.T
	reached chan string
	resume  chan error
}

func fuHold(t *testing.T, stage string) *fuGate {
	g := &fuGate{t: t, reached: make(chan string), resume: make(chan error)}
	held := false
	srSetHook(t, func(at, id string) error {
		if at != stage || held {
			return nil
		}
		held = true
		g.reached <- id
		return <-g.resume
	})
	return g
}

func (g *fuGate) wait() string {
	g.t.Helper()
	select {
	case id := <-g.reached:
		return id
	case <-time.After(20 * time.Second):
		g.t.Fatal("the recompute did not get to the held stage")
		return ""
	}
}

// interruptFusionCleanup makes the process of the next merge end before it
// recomputes anything. Call the result with the merged activity: it waits for
// that end. postCommitFusionCleanup then runs the work in the test itself.
func interruptFusionCleanup(t *testing.T) func(mergedID string) {
	gate := fuHold(t, "step")
	return func(mergedID string) {
		t.Helper()
		if held := gate.wait(); held != mergedID {
			t.Fatalf("held %s, merged %s", held, mergedID)
		}
		cancelFusionCleanup(mergedID)
		gate.resume <- errors.New("the process ended")
		shutdown.Reset()
		streamRecomputeFaultHook = nil
	}
}

// merge merges the recordings in a process that ends before it recomputes
// anything. The queue row and what the merge itself stored are left.
func (e *fuEnv) merge(req FusionMergeRequest) string {
	e.t.Helper()
	return e.interrupted(func() string { return e.startMerge(req) })
}

func (e *fuEnv) interrupted(merge func() string) string {
	e.t.Helper()
	interrupt := interruptFusionCleanup(e.t)
	id := merge()
	interrupt(id)
	return id
}

func (e *fuEnv) startMerge(req FusionMergeRequest) string {
	e.t.Helper()
	if req.GroupID == "" {
		req.GroupID = mergeTestGroup(e.t, e.h.DB, e.userID, req.Sources)
	}
	return e.startMergeBody(mustJSON(req), req.FitLevel)
}

// startMergeBody sends a request as it stands, also with fields that the
// request type does not have. Only a merge with a file may warn.
func (e *fuEnv) startMergeBody(body string, fitLevel bool) string {
	e.t.Helper()
	rr := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(withUserAndAdmin(e.ctx, e.userID, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	e.h.FusionMerge(rr, r)
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || rr.Code != http.StatusCreated || len(resp.Warnings) > 0 && !fitLevel {
		e.t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	return resp.ID
}

// finish runs the steps of the merging process after the commit.
func (e *fuEnv) finish(id string) {
	e.h.postCommitFusionCleanup(e.ctx, fusionFinalizeParams{userID: e.userID, merged: &model.Activity{ID: id}})
}

// finishFailing is finish with a database that refuses the statements with text.
func (e *fuEnv) finishFailing(id, text string) {
	e.t.Helper()
	db := e.h.DB
	defer func() { e.h.DB = db }()
	e.h.DB = &database.DB{Pool: testdb.OpenFailing(e.t, text)}
	e.finish(id)
}

// due ends the wait that keeps the job back, and runs the job as the sweep does.
func (e *fuEnv) due() {
	e.t.Helper()
	e.exec(`UPDATE activity_derived_recompute_queue SET retry_at = now() - interval '1 second' WHERE user_id = $1 AND retry_at IS NOT NULL`, e.userID)
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	e.srDrain()
}

// jobLeavesAlone runs the jobs that exist, which must not touch the activity.
func (e *fuEnv) jobLeavesAlone(id string) {
	e.t.Helper()
	srSetHook(e.t, func(stage, activityID string) error {
		if activityID == id {
			e.t.Errorf("the job took the merged activity (%s)", stage)
		}
		return nil
	})
	e.srDrain()
	streamRecomputeFaultHook = nil
}

type fuState struct {
	srSnapshot
	Values, Load, Places []string
}

func (e *fuEnv) state(id string) fuState {
	e.t.Helper()
	return fuState{e.srSnapshot(id),
		e.srRows(`SELECT a.timezone, a.distance_m, a.elevation_gain_m, a.avg_power_w, a.normalized_power_w, a.variability_index, a.efficiency_factor, a.aerobic_decoupling,
				a.running_form_tier, a.running_form_duty_factor, a.lift_count, a.start_city, a.visited_country_codes::text, a.sport_type, a.is_indoor, a.is_virtual,
				(SELECT md5(ST_AsEWKB(track_full)) FROM activity_tracks WHERE activity_id = a.id),
				(SELECT count(*) FROM heatmap_lines WHERE activity_id = a.id),
				ARRAY(SELECT k FROM unnest(a.rule_unavailable_sources) k WHERE k NOT IN ('weather', 'lift') ORDER BY k)::text
			FROM activities a WHERE a.id = $1`, id),
		e.srRows(`SELECT date::text, tss FROM pmc_daily WHERE user_id = $1 AND sport_group = '__combined__' AND tss > 0 ORDER BY 1`, e.userID),
		e.srRows(`SELECT category, name FROM activity_geo_tags WHERE activity_id = $1 ORDER BY 1, 2`, id)}
}

// settled checks that the merged run has everything and that another recompute
// finds the same. The sport of the run has no lifts: as after an import, rules do
// not take that for a detection without a result ("lift" stays unavailable).
func (e *fuEnv) settled(id string) fuState {
	e.t.Helper()
	got := e.computed(id)
	if n := e.srQueued(); n != 0 {
		e.t.Errorf("%d queue rows left", n)
	}
	return got
}

// onlySourceChecksLeft expects no queue rows but the checks of the sources,
// which stay members of the group, and a queue that the jobs then empty.
func (e *fuEnv) onlySourceChecksLeft(id string) {
	e.t.Helper()
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue q WHERE q.user_id = $1 AND NOT (q.recheck_totals
		AND EXISTS (SELECT FROM activity_fusion_memberships m WHERE m.merged_id = $2 AND m.source_id = q.activity_id))`, e.userID, id); n != 0 {
		e.t.Errorf("queue rows besides the checks of the sources: %v",
			e.srRows(`SELECT activity_id::text, attempts, last_error FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID))
	}
	e.due()
	if n := e.srQueued(); n != 0 {
		e.t.Errorf("%d queue rows left", n)
	}
}

// computed expects every derived value of the merged activity to be there.
func (e *fuEnv) computed(id string) fuState {
	e.t.Helper()
	got := e.state(id)
	if len(got.Laps) < 4 || len(got.BestEfforts) == 0 || len(got.Efforts) < 4 || !slices.Equal(got.Places, []string{"summit|Synthetic Peak"}) {
		e.t.Errorf("%d laps, %d best efforts, %d segment efforts, places %v", len(got.Laps), len(got.BestEfforts), len(got.Efforts), got.Places)
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND running_form_tier = 1 AND computed_tss > 1 AND timezone = 'Africa/Ndjamena' AND start_city = 'Synthetic City'
		AND rule_unavailable_sources <@ '{weather,lift}'`, id); n != 1 {
		e.t.Errorf("running form, load, time zone, place or available sources missing: %v %v", got.TSS, got.Values)
	}
	if want := e.srRows(`SELECT '2024-05-07', round(computed_tss::numeric, 2)::float8 FROM activities WHERE id = $1`, id); !slices.Equal(got.Load, want) {
		e.t.Errorf("load curve %v, want %v", got.Load, want)
	}
	e.repeats(id, got)
	return got
}

// repeats checks that another recompute finds what is there.
func (e *fuEnv) repeats(id string, got fuState) {
	e.t.Helper()
	e.trQueueRebuild(id)
	e.repeated(id, got)
}

func (e *fuEnv) repeated(id string, got fuState) {
	e.t.Helper()
	e.srDrain()
	if n := e.srQueued(); n != 0 {
		e.t.Errorf("%d queue rows left", n)
	}
	first, again := reflect.ValueOf(got), reflect.ValueOf(e.state(id))
	for _, field := range reflect.VisibleFields(first.Type()) {
		if a, b := fmt.Sprint(first.FieldByIndex(field.Index)), fmt.Sprint(again.FieldByIndex(field.Index)); !field.Anonymous && a != b {
			e.t.Errorf("%s: another recompute gives\n%s, first\n%s", field.Name, b, a)
		}
	}
}

// The process ends right after the merge, or in the middle of the recompute.
// The job waits until the process must be done and then provides every value.
func TestFusionRecompute_ProcessEnds(t *testing.T) {
	e := newFUEnv(t)
	id := e.merge(e.request())
	e.jobLeavesAlone(id)
	if _, err := e.h.DB.EnsureDerivedRecomputeJobs(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.srRunningJobs(); n != 0 {
		t.Fatalf("the sweep started %d jobs for a result that its process still works on", n)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 0 AND rebuild_track_at IS NOT NULL
		AND retry_at BETWEEN now() + interval '9 minutes' AND now() + interval '10 minutes'`, id); n != 1 {
		t.Fatalf("queue row: %v", e.srRows(`SELECT attempts, rebuild_track_at, retry_at - now(), last_error FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
	}

	ctx, cancel := context.WithCancel(e.ctx)
	srSetHook(t, func(stage, _ string) error {
		if stage == "rebuilt" {
			cancel()
		}
		return nil
	})
	e.h.postCommitFusionCleanup(ctx, fusionFinalizeParams{userID: e.userID, merged: &model.Activity{ID: id}})
	streamRecomputeFaultHook = nil
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 0`, id); n != 1 {
		t.Fatal("a process that ended counts as an attempt, or as done")
	}

	e.due()
	e.settled(id)
}

// The process provides every value itself, and light, weather and rules with it.
// The rules see the recomputed values.
func TestFusionRecompute_InTheMergingProcess(t *testing.T) {
	e := newFUEnv(t)
	e.fuRule(`{"field":"detected_lap_count","op":"gt","value":3}`, `{"action":"set_name","params":{"template":"In laps"}}`)
	id := e.merge(e.request())
	e.finish(id)
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND title = 'In laps' AND cardinality(time_of_day) > 0 AND intensity IS NOT NULL
		AND rule_unavailable_sources = '{lift}'`, id); n != 1 || e.weather.calls != 1 {
		t.Errorf("weather calls %d, %v", e.weather.calls, e.srRows(`SELECT title, time_of_day::text, intensity, rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
	}
	e.computed(id)
	e.onlySourceChecksLeft(id)
}

func (e *fuEnv) fuRule(condition, action string) {
	e.t.Helper()
	e.exec(`INSERT INTO automation_rules (user_id, name, trigger_event, is_active, conditions, actions)
		VALUES ($1, $2, 'on_enrichment_complete', true, $3::jsonb, $4::jsonb)`, e.userID, uuid.NewString(), "["+condition+"]", "["+action+"]")
}

// One value cannot be stored. The others, the weather and the rules that do not
// need it are there all the same; the rest follows in the repetition.
func TestFusionRecompute_OneValueFails(t *testing.T) {
	e := newFUEnv(t)
	e.fuRule(`{"field":"detected_lap_count","op":"lt","value":1}`, `{"action":"set_name","params":{"template":"Without laps"}}`)
	e.fuRule(`{"field":"tss","op":"gt","value":1}`, `{"action":"set_description","params":{"template":"Described"}}`)
	id := e.merge(e.request())
	e.finishFailing(id, "INSERT INTO activity_detected_laps")
	got := e.state(id)
	if len(got.Laps) != 0 || len(got.BestEfforts) == 0 {
		t.Errorf("%d laps, %d best efforts", len(got.Laps), len(got.BestEfforts))
	}
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND title = 'Original' AND description = 'Described' AND computed_tss > 1
		AND rule_unavailable_sources = '{laps,lift}'`, id); n != 1 || e.weather.calls != 1 {
		t.Errorf("weather calls %d, %v", e.weather.calls, e.srRows(`SELECT title, description, computed_tss, rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
	}
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 1 AND last_error IS NOT NULL`, id); n != 1 {
		t.Error("the failed recompute is not repeated")
	}
	e.due()
	e.settled(id)
}

// The whole recompute fails, because its first step does or its time is up. That
// counts as an attempt. The steps after it run, but no rule reads the load that is
// still the one of a source.
func TestFusionRecompute_NothingComputed(t *testing.T) {
	for name, finish := range map[string]func(e *fuEnv, id string){
		"track": func(e *fuEnv, id string) { e.finishFailing(id, "INSERT INTO activity_tracks") },
		"time": func(e *fuEnv, id string) {
			budget := fusionRecomputeBudget
			defer func() { fusionRecomputeBudget = budget }()
			fusionRecomputeBudget = 2 * time.Second
			srSetHook(e.t, func(stage, _ string) error {
				if stage == "step" {
					time.Sleep(fusionRecomputeBudget)
				}
				return nil
			})
			e.finish(id)
			streamRecomputeFaultHook = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newFUEnv(t)
			e.fuRule(`{"field":"tss","op":"lt","value":10}`, `{"action":"set_name","params":{"template":"Load of a source"}}`)
			e.fuRule(`{"field":"weather_temp_min_c","op":"eq","value":12}`, `{"action":"set_description","params":{"template":"Mild"}}`)
			id := e.merge(e.request())
			finish(e, id)
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND title = 'Original' AND description = 'Mild' AND computed_tss = 1
				AND NOT rule_unavailable_sources @> '{load}'`, id); n != 1 || e.weather.calls != 1 {
				t.Errorf("weather calls %d, %v", e.weather.calls, e.srRows(`SELECT title, description, computed_tss, rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
			}
			if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 1 AND retry_at IS NULL`, id); n != 1 {
				t.Errorf("queue row: %v", e.srRows(`SELECT attempts, last_error, retry_at FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
			}
			e.due()
			e.settled(id)
		})
	}
}

// Place names of the location set by hand are not lost if the search fails or the
// process ends, but those of a track that the result does not have are.
func TestFusionRecompute_WithoutGPSKeepsManualPlace(t *testing.T) {
	for _, tc := range []struct {
		name            string
		track, gpsOther bool
	}{{name: "location only"}, {name: "track", track: true}, {name: "track, positions chosen from another source", track: true, gpsOther: true}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFUEnv(t)
			a, b := e.source(nil), e.source(nil)
			e.exec(`UPDATE activities SET location_lat = 10, location_lng = 20, location_country_code = 'TD', visited_country_codes = '{TD}', start_city = 'Hall', avg_power_w = NULL,
				variability_index = 1.2, start_location = CASE WHEN $2 THEN ST_SetSRID(ST_MakePoint(5, 5), 4326) END WHERE id = ANY($1::uuid[])`, []string{a, b}, tc.track)
			fields := map[string]string{"hr": a}
			if tc.gpsOther {
				e.exec(`UPDATE activities SET start_location = NULL, start_city = NULL WHERE id = $1`, b)
				e.exec(`UPDATE activities SET tss = 50 WHERE id = $1`, a) // The metadata source.
				fields["gps"] = b
			}
			id := e.merge(FusionMergeRequest{Sources: []string{a, b}, FieldMap: fields})
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND (start_city = 'Hall') IS DISTINCT FROM $2 AND visited_country_codes = '{TD}'`, id, tc.track); n != 1 {
				t.Errorf("places: %v", e.srRows(`SELECT start_city, visited_country_codes::text FROM activities WHERE id = $1`, id))
			}
			e.finish(id)
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND variability_index IS NULL`, id); n != 1 {
				t.Error("power ratio without power")
			}
		})
	}
}

// The training load curve is being recalculated for somebody else. That is no
// failure of the merged activity.
func TestFusionRecompute_LoadCurveBusy(t *testing.T) {
	e := newFUEnv(t)
	id := e.merge(e.request())
	unlock, err := e.h.PMC.LockRecalc(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	e.h.PMC.LockWait = 50 * time.Millisecond
	e.finish(id)
	unlock()
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 0 AND retry_at IS NULL`, id); n != 1 || e.weather.calls != 1 {
		t.Errorf("weather calls %d, queue row %v", e.weather.calls, e.srRows(`SELECT attempts, last_error, retry_at FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
	}
	e.due()
	e.settled(id)
}

// A failure of the merged activity counts, also while the curve is busy.
func TestFusionRecompute_LoadCurveBusyAndValueFails(t *testing.T) {
	e := newFUEnv(t)
	id := e.merge(e.request())
	unlock, err := e.h.PMC.LockRecalc(e.ctx, e.userID)
	if err != nil {
		t.Fatal(err)
	}
	e.h.PMC.LockWait = 50 * time.Millisecond
	e.finishFailing(id, "INSERT INTO activity_detected_laps")
	if errs := e.h.refreshCrossActivityResults(e.ctx, e.userID, []string{"no uuid"}, true); len(errs) != 1 || errors.Is(errs[0], pmc.ErrRecalcLockTimeout) {
		t.Errorf("failed counts beside a busy curve: %v", errs)
	}
	unlock()
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 1 AND last_error LIKE '%lap%'`, id); n != 1 {
		t.Errorf("queue row %v", e.srRows(`SELECT attempts, last_error FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
	}
}

// Another recording of the group asks for a check while the process computes. The
// job takes it as soon as the process is done, not after the whole delay.
func TestFusionRecompute_LeftoverRequestIsDue(t *testing.T) {
	e := newFUEnv(t)
	id := e.merge(e.request())
	srSetHook(t, func(stage, _ string) error {
		if stage == "rebuilt" {
			e.exec(`UPDATE activity_derived_recompute_queue SET requested_at = clock_timestamp(), recheck_totals = true WHERE activity_id = $1`, id)
		}
		return nil
	})
	e.finish(id)
	streamRecomputeFaultHook = nil
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND recheck_totals AND retry_at IS NULL`, id); n != 1 {
		t.Errorf("queue row %v", e.srRows(`SELECT recheck_totals, retry_at FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
	}
	e.due()
	e.settled(id)
}

// The deletion fails after it has stopped the merging process. The job computes
// the activity that stays.
func TestFusionRecompute_FailedDeletion(t *testing.T) {
	e := newFUEnv(t)
	gate := fuHold(t, "rebuilt")
	id := e.startMerge(e.request())
	gate.wait()
	failing := &Handler{DB: &database.DB{Pool: testdb.OpenFailing(t, "DELETE FROM activities")}, ShadowFS: e.h.ShadowFS}
	removed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		removed <- singleDeleteFixture{pool: e.pool, h: failing, user: e.userID}.request(t, e.ctx, id, "keep")
	}()
	select {
	case <-removed:
		t.Error("did not wait for the recompute")
	case <-time.After(200 * time.Millisecond):
	}
	gate.resume <- nil
	if rr := <-removed; rr.Code < 500 {
		t.Fatalf("the deletion did not fail: %d %s", rr.Code, rr.Body)
	}
	shutdown.Reset()
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 0`, id); n != 1 {
		t.Fatal("the request is gone")
	}
	e.due()
	e.settled(id)
}

// The job was faster than the merging process. The steps that only the process
// knows still run.
func TestFusionRecompute_JobWasFaster(t *testing.T) {
	e := newFUEnv(t)
	e.fuRule(`{"field":"weather_temp_min_c","op":"eq","value":12}`, `{"action":"set_name","params":{"template":"Mild"}}`)
	id := e.merge(e.request())
	e.due()
	e.finish(id)
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND title = 'Mild' AND cardinality(time_of_day) > 0`, id); n != 1 || e.weather.calls != 1 {
		t.Errorf("weather calls %d, light or rules missing", e.weather.calls)
	}
	e.settled(id)
}

// Without GPS, and also without a single point, nothing fails. Intervals come
// from the points; time zone and place names from the location set by hand.
func TestFusionRecompute_WithoutGPS(t *testing.T) {
	for name, points := range map[string][]model.StreamPoint{"with points": fuBody(), "without points": nil} {
		t.Run(name, func(t *testing.T) {
			e := newFUEnv(t)
			a, b := e.source(points), e.source(nil)
			for _, id := range []string{a, b} {
				e.exec(`UPDATE activities SET sport_type = 'cycling', fit_sport_id = 2, is_indoor = true, location_lat = 10, location_lng = 20, location_country_code = 'TD',
					start_location = ST_SetSRID(ST_MakePoint(5, 5), 4326), end_city = 'Elsewhere', visited_country_codes = '{YY}', nec_lat = 5, gps_accuracy_m = 3,
					avg_heart_rate = 100, avg_power_w = 150, normalized_power_w = 150, variability_index = 1, efficiency_factor = 1.5 WHERE id = $1`, id)
			}
			e.exec(`UPDATE activities SET avg_power_w = 200, normalized_power_w = 220 WHERE id = $1`, b)
			id := e.merge(FusionMergeRequest{Sources: []string{a, b}, FieldMap: map[string]string{"power": map[bool]string{true: a, false: b}[points != nil], "hr": a}})
			e.finish(id)
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND start_location IS NULL AND end_city IS NULL AND nec_lat IS NULL AND gps_accuracy_m IS NULL
				AND visited_country_codes = '{TD,ZZ}'`, id); n != 1 {
				t.Errorf("places of a source without its track, or without the location set by hand: %v", e.srRows(`SELECT end_city, nec_lat, visited_country_codes::text FROM activities WHERE id = $1`, id))
			}
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND abs(variability_index - normalized_power_w::float8 / avg_power_w) < 0.001 AND variability_index > 1.05`, id); points == nil && n != 1 {
				t.Errorf("power ratios of another recording: %v", e.srRows(`SELECT avg_power_w, normalized_power_w, variability_index, efficiency_factor FROM activities WHERE id = $1`, id))
			}
			e.onlySourceChecksLeft(id)
			if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND NOT has_gps AND start_city = 'Synthetic City' AND timezone = 'Africa/Ndjamena'
				AND rule_unavailable_sources = '{}'`, id); n != 1 {
				t.Errorf("place, time zone or sources: %v", e.srRows(`SELECT start_city, timezone, rule_unavailable_sources::text FROM activities WHERE id = $1`, id))
			}
			if got := e.srSnapshot(id); (len(got.Intervals) > 0) != (points != nil) || len(got.Laps)+len(got.Stops) > 0 {
				t.Errorf("detected %+v", got)
			}
		})
	}
}

// A merge into a recording group asks for a check of its members, whose job
// starts at once. It leaves the merged activity to the merging process, also
// after a change of the totals.
func TestFusionRecompute_GroupJobDoesNotStartIt(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	member := e.source(nil)
	group, err := e.h.DB.CreateRecordingGroup(e.ctx, e.userID, append(slices.Clone(req.Sources), member), req.Sources[0], "running")
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM activity_derived_recompute_queue WHERE user_id = $1`, e.userID)
	req.GroupID, req.FitLevel = group.ID, true
	id := e.merge(req)
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND recheck_totals AND retry_at IS NULL`, member); n != 1 {
		t.Error("the member of the group is not checked")
	}
	if e.srRunningJobs() != 1 {
		t.Error("no job for the member of the group")
	}
	e.jobLeavesAlone(id)
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND recheck_totals AND recompute_derived AND rebuild_track_at IS NOT NULL
		AND retry_at > now() + interval '9 minutes'`, id); n != 1 {
		t.Errorf("queue row of the merged activity: %v", e.srRows(`SELECT recheck_totals, recompute_derived, rebuild_track_at, retry_at - now() FROM activity_derived_recompute_queue WHERE activity_id = $1`, id))
	}
	e.finish(id)
	e.settled(id)
}

// A deletion or revert stops the work of the process and waits for the job.
// Nothing of the merged activity comes back.
func TestFusionRecompute_RemovedMeanwhile(t *testing.T) {
	for how, remove := range map[string]func(e *fuEnv, id string) *httptest.ResponseRecorder{
		"revert": func(e *fuEnv, id string) *httptest.ResponseRecorder {
			return revertFixture{pool: e.pool, h: e.h, user: e.userID}.revertID(e.ctx, id)
		},
		"delete": func(e *fuEnv, id string) *httptest.ResponseRecorder {
			return singleDeleteFixture{pool: e.pool, h: e.h, user: e.userID}.request(e.t, e.ctx, id, "keep")
		},
		"bulk delete": func(e *fuEnv, id string) *httptest.ResponseRecorder {
			return bulkDeleteFixture{pool: e.pool, h: e.h, user: e.userID}.request(e.t, e.ctx, id)
		},
	} {
		for _, while := range []string{"waiting", "process", "job"} {
			t.Run(how+", "+while, func(t *testing.T) {
				e := newFUEnv(t)
				req, id := e.request(), ""
				done := make(chan struct{})
				var gate *fuGate
				switch while {
				case "waiting":
					id = e.merge(req)
					close(done)
				case "process":
					gate = fuHold(t, "rebuilt")
					id = e.startMerge(req)
					close(done)
				case "job":
					id = e.merge(req)
					gate = fuHold(t, "rebuilt")
					go func() { defer close(done); e.due() }()
				}
				removed := make(chan *httptest.ResponseRecorder, 1)
				if gate != nil {
					gate.wait()
					go func() { removed <- remove(e, id) }()
					select {
					case <-removed:
						t.Error("did not wait for the recompute")
					case <-time.After(200 * time.Millisecond):
					}
					gate.resume <- nil
				} else {
					removed <- remove(e, id)
				}
				select {
				case rr := <-removed:
					if rr.Code >= 300 {
						t.Fatalf("%d %s", rr.Code, rr.Body)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("the removal does not end")
				}
				<-done
				shutdown.Reset()
				if n := e.srCount(`SELECT (SELECT count(*) FROM activities WHERE id = $1) + (SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1)
					+ (SELECT count(*) FROM activity_streams WHERE activity_id = $1) + (SELECT count(*) FROM activity_tracks WHERE activity_id = $1)
					+ (SELECT count(*) FROM heatmap_lines WHERE activity_id = $1) + (SELECT count(*) FROM activity_detected_laps WHERE activity_id = $1)
					+ (SELECT count(*) FROM best_efforts WHERE activity_id = $1)`, id); n != 0 {
					t.Errorf("%d rows of the merged activity left", n)
				}
			})
		}
	}
}

// fuEndlessWeather answers only when its caller gives up.
type fuEndlessWeather struct{ started chan struct{} }

func (w fuEndlessWeather) FetchReadings(ctx context.Context, _ []enrichment.WeatherRequest) ([]model.WeatherReading, error) {
	close(w.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

// A bulk deletion does not wait until the merging process is done with a long
// step.
func TestFusionRecompute_BulkDeleteStopsTheProcess(t *testing.T) {
	e := newFUEnv(t)
	weather := fuEndlessWeather{make(chan struct{})}
	e.h.Stage1Deps.Weather = weather
	id := e.startMerge(e.request())
	select {
	case <-weather.started:
	case <-time.After(30 * time.Second):
		t.Fatal("the process does not get to the weather")
	}
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	rr := bulkDeleteFixture{pool: e.pool, h: e.h, user: e.userID}.request(t, ctx, id)
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1`, id); rr.Code >= 300 || n != 0 {
		t.Errorf("%d %s, %d activities left", rr.Code, rr.Body, n)
	}
	shutdown.Reset()
}

// A trim comes between the start of the recompute and its lock. All values belong
// to the new part, and the request of the trim is carried out as well.
func TestFusionRecompute_TrimmedMeanwhile(t *testing.T) {
	e := newFUEnv(t)
	id := e.merge(e.request())
	gate := fuHold(t, "step")
	done := make(chan struct{})
	go func() { defer close(done); e.finish(id) }()
	gate.wait()
	from, to := fuStart.Add(400*time.Second), fuStart.Add(2200*time.Second)
	if ok, err := e.h.recordTrim(e.ctx, id, e.userID, &from, &to, activityedit.TrimReplace); err != nil || !ok {
		t.Fatalf("trim: %v, %v", ok, err)
	}
	gate.resume <- nil
	<-done
	inside := func(when string) {
		t.Helper()
		if n := e.srCount(`SELECT count(*) FROM activity_detected_laps WHERE activity_id = $1 AND start_time >= $2 AND end_time <= $3`, id, from, to); n < 2 {
			t.Errorf("%s: %d laps in the shown part", when, n)
		}
		if n := e.srCount(`SELECT count(*) FROM activity_detected_laps WHERE activity_id = $1 AND NOT (start_time >= $2 AND end_time <= $3)`, id, from, to); n != 0 {
			t.Errorf("%s: %d laps outside the shown part", when, n)
		}
		if n := e.srCount(`SELECT ST_NPoints(track_full) FROM activity_tracks WHERE activity_id = $1`, id); n != 1801 {
			t.Errorf("%s: track with %d points, want 1801", when, n)
		}
	}
	inside("merging process")
	if n := e.srCount(`SELECT count(*) FROM activity_derived_recompute_queue WHERE activity_id = $1 AND attempts = 0 AND retry_at IS NULL`, id); n != 1 {
		t.Error("the request of the trim is gone")
	}
	e.due()
	inside("job")
	e.repeats(id, e.state(id))
}

// A merged activity is merged again before it is computed. It counts nowhere.
func TestFusionRecompute_MergedAgain(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	other := e.source(fuBody())
	req.GroupID = mergeTestGroup(t, e.h.DB, e.userID, append(slices.Clone(req.Sources), other))
	inner := e.merge(req)
	outer := e.merge(FusionMergeRequest{GroupID: req.GroupID, Sources: []string{inner, other}, FieldMap: map[string]string{"gps": inner, "power": inner, "cadence": inner, "gct": inner, "hr": other}})
	e.due()
	if n := e.srCount(`SELECT count(*) FROM heatmap_lines h JOIN skadia_map_recordings($1,ARRAY(SELECT activity_id FROM heatmap_lines WHERE user_id = $1)) USING (activity_id) WHERE permitted AND h.user_id = $1 AND activity_id <> $2`, e.userID, outer); n != 0 {
		t.Errorf("%d activities below the merged one in the heatmap", n)
	}
	e.settled(outer)
	below, err := e.h.DB.GetActivitySegmentEfforts(t.Context(), e.userID, inner)
	if err != nil {
		t.Fatal(err)
	}
	for _, effort := range below {
		if effort.OwnBestTimeS != nil || effort.PersonalRank != nil {
			t.Errorf("segment rank of the activity below: %+v", effort)
		}
	}
}

// A lift the user rejected in a recording stays rejected.
func TestFusionRecompute_RejectedLiftStaysRejected(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
			e := newFUEnv(t)
			points := fuPositions()
			// Straight up between two descents.
			for i := range points {
				climb := float64(min(max(i-600, 0), 600))
				down := float64(min(i, 600)) + float64(max(i-1200, 0))
				points[i].Lat, points[i].Lng = new(10+climb*3/111_000), new(20+down*8/111_000)
				points[i].AltitudeM = new(1500 + climb - down*0.5)
				points[i].SpeedMS = new(3.0)
				if i <= 600 || i >= 1200 {
					points[i].SpeedMS = new(8.0)
				}
				points[i].DistanceM = new(climb*3 + down*8)
			}
			a, b := e.source(points), e.source(fuBody())
			for _, id := range []string{a, b} {
				e.exec(`UPDATE activities SET sport_type = 'alpine_skiing', fit_sport_id = 13 WHERE id = $1`, id)
			}
			if rejected {
				e.exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m, confidence, confirmed, rejected_by_user)
					VALUES ($1, $2, $3, 600, 600, 0, 1800, 'high', false, true)`, a, fuStart.Add(600*time.Second), fuStart.Add(1200*time.Second))
			}
			id := e.merge(FusionMergeRequest{Sources: []string{a, b}, FieldMap: map[string]string{"gps": a, "hr": b}})
			e.finish(id)
			lifts := e.srCount(`SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND NOT rejected_by_user
				AND started_at < $2 AND ended_at > $3`, id, fuStart.Add(1100*time.Second), fuStart.Add(700*time.Second))
			kept := e.srCount(`SELECT count(*) FROM activity_lift_candidates WHERE activity_id = $1 AND rejected_by_user`, id)
			if (lifts == 0) != rejected || (kept == 1) != rejected {
				t.Errorf("%d lifts, %d rejected: %v", lifts, kept, e.srRows(`SELECT started_at, ended_at, confidence, confirmed, rejected_by_user FROM activity_lift_candidates WHERE activity_id = $1`, id))
			}
		})
	}
}

// The positions of a virtual activity are simulated and say nothing about the
// time zone.
func TestFusionRecompute_VirtualKeepsTimeZone(t *testing.T) {
	e := newFUEnv(t)
	req := e.request()
	e.exec(`UPDATE activities SET is_virtual = true, timezone = 'Asia/Tokyo' WHERE id = ANY($1::uuid[])`, req.Sources)
	id := e.merge(req)
	e.finish(id)
	e.trQueueRebuild(id)
	e.srDrain()
	if got := e.srRows(`SELECT timezone FROM activities WHERE id = $1`, id); !slices.Equal(got, []string{"Asia/Tokyo"}) {
		t.Errorf("time zone %v", got)
	}
}

// The sport of a new result counts as chosen: a rule that sets a sport leaves it
// alone, one that only sets an add-on still applies.
func TestFusionRecompute_RulesOnTheChosenSport(t *testing.T) {
	e := newFUEnv(t)
	running := `{"field":"sport_type","op":"eq","value":"running"}`
	e.fuRule(running, `{"action":"set_sport_type","params":{"sport_type":"hiking"}}`)
	e.fuRule(running, `{"action":"set_indoor","params":{"indoor":true}}`)
	id := e.merge(e.request())
	e.finish(id)
	if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND sport_type = 'running' AND sport_type_is_manual AND is_indoor`, id); n != 1 {
		t.Errorf("sport of the result: %v", e.srRows(`SELECT sport_type, sub_type, sport_type_is_manual, is_indoor FROM activities WHERE id = $1`, id))
	}
}

// A rule of the merge changes what the recompute depends on. The new request is
// not ended with the one the process has computed.
func TestFusionRecompute_RuleChangesInputs(t *testing.T) {
	for name, tc := range map[string]struct{ action, want string }{
		"sport":   {`{"action":"set_sport_type","params":{"sport_type":"hiking"}}`, `sport_type = 'hiking'`},
		"indoor":  {`{"action":"set_indoor","params":{"indoor":true}}`, `is_indoor`},
		"virtual": {`{"action":"set_virtual","params":{"virtual":true}}`, `is_virtual`},
	} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, failed=%t", name, failed), func(t *testing.T) {
				e := newFUEnv(t)
				e.fuRule(`{"field":"sport_type","op":"eq","value":"running"}`, tc.action)
				id := e.merge(e.request())
				// A result of an older merge without a recording group could
				// have a sport that was not stored as chosen, which a rule may
				// replace. Set this result up as one of those.
				if name == "sport" {
					e.exec(`UPDATE activities SET sport_type_is_manual = false WHERE id = $1`, id)
				}
				if failed {
					e.finishFailing(id, "INSERT INTO activity_detected_laps")
				} else {
					e.finish(id)
				}
				if n := e.srCount(`SELECT count(*) FROM activities WHERE id = $1 AND `+tc.want, id); n != 1 {
					t.Fatal("the rule did not apply")
				}
				e.due()
				got := e.state(id)
				if len(got.Laps) == 0 {
					t.Error("no laps")
				}
				// The places of an activity that became virtual stay without a new
				// request for the track.
				e.exec(`INSERT INTO activity_derived_recompute_queue (activity_id, user_id) VALUES ($1, $2)`, id, e.userID)
				if _, err := e.h.DB.InsertStreamRecomputeJob(e.ctx, e.userID); err != nil {
					t.Fatal(err)
				}
				e.repeated(id, got)
			})
		}
	}
}
