package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

const (
	wtLat0 = -47.2
	wtLng0 = -128.4
	wtDurS = 3600
)

var wtStart = time.Date(2032, 6, 1, 7, 0, 0, 0, time.UTC)

// wtPoints is a synthetic 1 Hz walk north with a wiggle, a smooth climb and
// descent over the whole duration, and a cumulative device distance equal to
// the path length.
func wtPoints() []model.StreamPoint {
	out := make([]model.StreamPoint, 0, wtDurS+1)
	north, total := 0.0, 0.0
	var prevE, prevN float64
	for s := 0; s <= wtDurS; s++ {
		if s > 0 {
			north += 1.3
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		lat := wtLat0 + north/geo.MetersPerDegreeLat
		lng := wtLng0 + east/(geo.MetersPerDegreeLat*math.Cos(wtLat0*math.Pi/180))
		alt := 800 + 150*(1-math.Cos(2*math.Pi*float64(s)/wtDurS))
		out = append(out, model.StreamPoint{
			Time:         wtStart.Add(time.Duration(s) * time.Second),
			Lat:          new(lat),
			Lng:          new(lng),
			AltitudeM:    new(alt),
			SpeedMS:      new(1.3),
			DistanceM:    new(total),
			GpsAccuracyM: new(int16(4)),
		})
	}
	return out
}

type wtEnv struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	db   *database.DB
	h    *Handler
	user string
	r    chi.Router
}

func newWTEnv(t *testing.T) *wtEnv {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	h := &Handler{DB: db}
	r := chi.NewRouter()
	r.Post("/api/v1/activities/{id}/trim", h.TrimActivity)
	r.Post("/api/v1/activities/{id}/split", h.SplitActivity)
	return &wtEnv{t: t, ctx: ctx, pool: pool, db: db, h: h, user: insertDedupTestUser(t, ctx, pool), r: r}
}

// activity inserts an activity with the full stream and file totals from the
// stream (origin device_session).
func (e *wtEnv) activity() string {
	e.t.Helper()
	pts := wtPoints()
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit')
		RETURNING id`, e.user, wtStart, wtStart.Add(wtDurS*time.Second), wtDurS).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	if err := e.db.InsertStreams(e.ctx, id, pts); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	el := valuecheck.DeriveElevation(valuecheck.Input{Points: pts}, false)
	ft := database.FileTotals{
		DistanceM:      new(*pts[len(pts)-1].DistanceM),
		ElevationGainM: new(el.GainM), ElevationLossM: new(el.LossM),
		MovingTimeS: new(float64(wtDurS)),
	}
	e.apply(id, database.TotalsOptions{File: &ft})
	return id
}

func (e *wtEnv) apply(id string, opt database.TotalsOptions) {
	e.t.Helper()
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, opt); err != nil {
		e.t.Fatalf("ApplyActivityTotals: %v", err)
	}
}

func (e *wtEnv) post(path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.user))
	rec := httptest.NewRecorder()
	e.r.ServeHTTP(rec, req)
	return rec
}

type wtRow struct {
	exists              bool
	source, origin      string
	fileValue, fileLoss *float64
	fileOrigin          string
	appliedValue, loss  *float64
}

func (e *wtEnv) row(id, metric string) wtRow {
	e.t.Helper()
	var r wtRow
	var src, org, fo *string
	err := e.pool.QueryRow(e.ctx, `
		SELECT source, origin, file_value, file_loss_value, file_origin, applied_value, applied_loss_value
		FROM activity_value_decisions WHERE activity_id = $1 AND metric = $2`, id, metric).
		Scan(&src, &org, &r.fileValue, &r.fileLoss, &fo, &r.appliedValue, &r.loss)
	if err != nil {
		return r
	}
	r.exists = true
	if src != nil {
		r.source = *src
	}
	if org != nil {
		r.origin = *org
	}
	if fo != nil {
		r.fileOrigin = *fo
	}
	return r
}

func (e *wtEnv) elevation(id string) (gain, loss *float64) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT elevation_gain_m, elevation_loss_m FROM activities WHERE id = $1`, id).Scan(&gain, &loss); err != nil {
		e.t.Fatalf("read elevation: %v", err)
	}
	return
}

func wtNear(a *float64, want float64) bool { return a != nil && math.Abs(*a-want) < 1e-6 }

func wtWindowElevation(from, to time.Time) valuecheck.ElevationResult {
	return valuecheck.DeriveElevation(valuecheck.Input{Points: editor.FilterStreamsByWindow(wtPoints(), from, to)}, false)
}

func TestTrimActivity_AppliesTotalsThroughWritePath(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	full := e.row(id, "elevation")
	if !full.exists || full.fileOrigin != "device_session" {
		t.Fatalf("seeded elevation row = %+v", full)
	}
	// A user decision on the distance must survive the trim.
	e.apply(id, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})

	from, to := wtStart.Add(600*time.Second), wtStart.Add(2400*time.Second)
	rec := e.post("/api/v1/activities/"+id+"/trim", map[string]string{
		"trim_start": from.Format(time.RFC3339), "trim_end": to.Format(time.RFC3339),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("trim status = %d body=%s", rec.Code, rec.Body.String())
	}

	want := wtWindowElevation(from, to)
	if math.Abs(want.GainM-*full.fileValue) < 1 {
		t.Fatalf("test setup: window gain %.1f must differ from full %.1f", want.GainM, *full.fileValue)
	}
	el := e.row(id, "elevation")
	if !wtNear(el.fileValue, want.GainM) || !wtNear(el.fileLoss, want.LossM) || el.fileOrigin != "edited" {
		t.Fatalf("elevation file = %v/%v origin %q, want window %.3f/%.3f edited", el.fileValue, el.fileLoss, el.fileOrigin, want.GainM, want.LossM)
	}
	gain, loss := e.elevation(id)
	if el.source == "" {
		if !wtNear(gain, want.GainM) || !wtNear(loss, want.LossM) {
			t.Fatalf("elevation columns = %v/%v, want window %.3f/%.3f", gain, loss, want.GainM, want.LossM)
		}
	}

	dist := e.row(id, "distance")
	if dist.origin != "user" || dist.source != "gps" || dist.fileOrigin != "edited" {
		t.Fatalf("distance row after trim = %+v, want user/gps decision kept with edited file", dist)
	}
	mt := e.row(id, "moving_time")
	if mt.fileOrigin != "edited" || !wtNear(mt.fileValue, 1800) {
		t.Fatalf("moving time row = %+v, want edited 1800", mt)
	}
	var edits int
	if err := e.pool.QueryRow(e.ctx, `SELECT COUNT(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'trim'`, id).Scan(&edits); err != nil || edits != 1 {
		t.Fatalf("trim audit rows = %d (%v), want 1", edits, err)
	}
}

func TestSplitActivity_AppliesTotalsToBothParts(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	e.apply(id, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})

	at := wtStart.Add(1800 * time.Second)
	rec := e.post("/api/v1/activities/"+id+"/split", map[string]string{"split_at": at.Format(time.RFC3339)})
	if rec.Code != http.StatusCreated {
		t.Fatalf("split status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		NewID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.NewID == "" {
		t.Fatalf("split response: %v %s", err, rec.Body.String())
	}

	p1 := wtWindowElevation(wtStart, at)
	p2 := wtWindowElevation(at, wtStart.Add(wtDurS*time.Second))

	el1 := e.row(id, "elevation")
	if !wtNear(el1.fileValue, p1.GainM) || !wtNear(el1.fileLoss, p1.LossM) || el1.fileOrigin != "edited" {
		t.Fatalf("part 1 elevation = %+v, want %.3f/%.3f edited", el1, p1.GainM, p1.LossM)
	}
	if d := e.row(id, "distance"); d.origin != "user" || d.source != "gps" {
		t.Fatalf("part 1 distance decision = %+v, want user/gps kept", d)
	}

	for _, m := range []string{"distance", "elevation", "moving_time"} {
		r := e.row(resp.NewID, m)
		if !r.exists || r.fileOrigin != "edited" {
			t.Fatalf("part 2 %s row = %+v, want file_origin edited", m, r)
		}
		if r.source != "" {
			t.Fatalf("part 2 %s has decision %q/%q, want none", m, r.source, r.origin)
		}
	}
	el2 := e.row(resp.NewID, "elevation")
	if !wtNear(el2.fileValue, p2.GainM) || !wtNear(el2.fileLoss, p2.LossM) {
		t.Fatalf("part 2 elevation file = %v/%v, want %.3f/%.3f", el2.fileValue, el2.fileLoss, p2.GainM, p2.LossM)
	}
	gain, loss := e.elevation(resp.NewID)
	if !wtNear(gain, p2.GainM) || !wtNear(loss, p2.LossM) {
		t.Fatalf("part 2 elevation columns = %v/%v, want %.3f/%.3f", gain, loss, p2.GainM, p2.LossM)
	}
	var edits int
	if err := e.pool.QueryRow(e.ctx, `SELECT COUNT(*) FROM activity_edits WHERE activity_id = $1 AND edit_type = 'split'`, resp.NewID).Scan(&edits); err != nil || edits != 1 {
		t.Fatalf("part 2 audit rows = %d (%v), want 1", edits, err)
	}
}

func TestRecalcActivityMetricsFromStreams_ReevaluatesAutoDecision(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	pts := wtPoints()
	truth := *pts[len(pts)-1].DistanceM

	// An implausibly short file distance gets an automatic GPS correction.
	bad := database.FileTotals{DistanceM: new(truth * 0.5), Only: []valuecheck.Metric{valuecheck.MetricDistance}}
	e.apply(id, database.TotalsOptions{File: &bad})
	if d := e.row(id, "distance"); d.origin != "auto" {
		t.Fatalf("setup did not produce an auto distance decision: %+v", d)
	}

	// The editor recomputes the distance from the stream: the device
	// cumulative distance now agrees with GPS, so the automatic correction goes.
	if err := e.h.recalcActivityMetricsFromStreams(e.ctx, id, e.user); err != nil {
		t.Fatalf("recalc: %v", err)
	}
	d := e.row(id, "distance")
	if d.source != "" || d.fileOrigin != "edited" || !wtNear(d.fileValue, truth) {
		t.Fatalf("distance row after recalc = %+v, want no decision, edited file %.3f", d, truth)
	}
	// Elevation and moving time keep their file values.
	if el := e.row(id, "elevation"); el.fileOrigin != "device_session" {
		t.Fatalf("elevation file origin = %q, want device_session kept", el.fileOrigin)
	}
}
