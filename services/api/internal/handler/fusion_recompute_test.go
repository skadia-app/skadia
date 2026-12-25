package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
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
	e.h.ShadowFS = shadowfs.NewUnifiedShadowFS(e.pool, shadowfs.NewLocalBackend(dir), nil, "local", dir, shadowfs.NewSchemaRenderer(), nil, 1, 0, "", "", "")
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}
	e.h.Stage1Deps = &enrichment.Stage1Deps{Weather: &e.weather, Geocoder: fuGeocoder{}}
	return e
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

func (e *fuEnv) startMerge(req FusionMergeRequest) string {
	e.t.Helper()
	rr := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(withUserAndAdmin(e.ctx, e.userID, false), http.MethodPost, "/api/v1/fusion-merge", strings.NewReader(mustJSON(req)))
	r.Header.Set("Content-Type", "application/json")
	e.h.FusionMerge(rr, r)
	var resp fusionMergeResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || rr.Code != http.StatusCreated || len(resp.Warnings) > 0 && !req.FitLevel {
		e.t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	return resp.ID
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
