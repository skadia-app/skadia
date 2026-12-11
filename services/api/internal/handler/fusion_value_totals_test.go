package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// fvHRSource inserts a second recording of the wt walk that carries only
// heart rate (no positions, no distance), so the merged GPS and distance
// come from the GPS source alone.
func (e *wtEnv) fvHRSource() string {
	e.t.Helper()
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit')
		RETURNING id`, e.user, wtStart, wtStart.Add(wtDurS*time.Second), wtDurS).Scan(&id); err != nil {
		e.t.Fatalf("insert hr source: %v", err)
	}
	pts := wtPoints()
	hr := make([]model.StreamPoint, len(pts))
	for i, p := range pts {
		hr[i] = model.StreamPoint{Time: p.Time, HeartRate: new(int16(110 + i%20))}
	}
	if err := e.db.InsertStreams(e.ctx, id, hr); err != nil {
		e.t.Fatalf("insert hr streams: %v", err)
	}
	return id
}

func (e *wtEnv) fuse(gpsSource, hrSource string) string {
	e.t.Helper()
	body := mustJSON(FusionMergeRequest{
		Sources:  []string{gpsSource, hrSource},
		FieldMap: map[string]string{"gps": gpsSource, "hr": hrSource},
	})
	req := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.user))
	rr := httptest.NewRecorder()
	e.h.FusionMerge(rr, req)
	if rr.Code != http.StatusCreated {
		e.t.Fatalf("FusionMerge = %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil || resp.ID == "" {
		e.t.Fatalf("decode merge response: %v", err)
	}
	return resp.ID
}

// fvGPSCandidate is the merged activity's gps distance candidate, computed
// with the library on the merged stream.
func (e *wtEnv) fvGPSCandidate(id string) float64 {
	e.t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	ci, _, err := database.LoadValueCheckInputTx(e.ctx, tx, id, valuecheck.FileValues{}, false)
	if err != nil {
		e.t.Fatalf("load check input: %v", err)
	}
	res := valuecheck.Check(ci)
	for _, c := range res.Distance.Candidates {
		if c.Source == valuecheck.SourceGPS {
			return c.Value
		}
	}
	e.t.Fatalf("no gps candidate for %s", id)
	return 0
}

func (e *wtEnv) fvDistance(id string) *float64 {
	e.t.Helper()
	var d *float64
	if err := e.pool.QueryRow(e.ctx, `SELECT distance_m FROM activities WHERE id = $1`, id).Scan(&d); err != nil {
		e.t.Fatalf("read distance: %v", err)
	}
	return d
}

func TestFusionMerge_CarriesGPSSourceDistanceDecision(t *testing.T) {
	e := newWTEnv(t)
	gpsSrc := e.activity()
	e.apply(gpsSrc, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})
	hrSrc := e.fvHRSource()

	merged := e.fuse(gpsSrc, hrSrc)

	d := e.row(merged, "distance")
	if d.source != "gps" || d.origin != "user" {
		t.Fatalf("merged distance decision = %s/%s, want user/gps", d.origin, d.source)
	}
	if d.fileOrigin != "parser_derived" {
		t.Fatalf("merged distance file origin = %q, want parser_derived", d.fileOrigin)
	}
	pts := wtPoints()
	if !wtNear(d.fileValue, *pts[len(pts)-1].DistanceM) {
		t.Fatalf("merged distance file value = %v, want stream distance %.3f", d.fileValue, *pts[len(pts)-1].DistanceM)
	}
	want := e.fvGPSCandidate(merged)
	if got := e.fvDistance(merged); !wtNear(got, want) || !wtNear(d.appliedValue, want) {
		t.Fatalf("merged distance = %v applied %v, want gps candidate %.3f", got, d.appliedValue, want)
	}
	var version int
	var review *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT version, review_state FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, merged).Scan(&version, &review); err != nil {
		t.Fatalf("read version: %v", err)
	}
	if version != 1 || review == nil || *review != "acknowledged" {
		t.Fatalf("merged distance row version %d review %v, want 1 acknowledged", version, review)
	}
	// The source keeps its own decision.
	if s := e.row(gpsSrc, "distance"); s.source != "gps" || s.origin != "user" {
		t.Fatalf("source decision changed: %+v", s)
	}
}

func TestFusionMerge_WithoutDecisionsChecksMergedStream(t *testing.T) {
	e := newWTEnv(t)
	gpsSrc := e.activity()
	hrSrc := e.fvHRSource()

	merged := e.fuse(gpsSrc, hrSrc)

	for _, m := range []string{"distance", "elevation", "moving_time"} {
		r := e.row(merged, m)
		if !r.exists || r.source != "" || r.fileOrigin != "parser_derived" {
			t.Fatalf("merged %s row = %+v, want checked row without decision, parser_derived", m, r)
		}
	}
	var algo *int
	var verdict *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT algorithm_version, verdict FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, merged).Scan(&algo, &verdict); err != nil {
		t.Fatalf("read check result: %v", err)
	}
	if algo == nil || *algo != valuecheck.AlgorithmVersion || verdict == nil {
		t.Fatalf("merged distance not checked: algorithm %v verdict %v", algo, verdict)
	}

	// The sources hidden under the merged activity (legacy fusion, parent_id)
	// are not multisport children: the merged activity stays governed by the
	// write path and is not re-aggregated from its sources.
	var hidden int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activities WHERE parent_id = $1`, merged).Scan(&hidden); err != nil {
		t.Fatalf("count hidden sources: %v", err)
	}
	if hidden != 2 {
		t.Fatalf("hidden sources = %d, want 2 (legacy fusion)", hidden)
	}
	ch, err := e.db.ApplyActivityTotals(e.ctx, merged, database.TotalsOptions{UserDecision: &database.UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}})
	if err != nil {
		t.Fatalf("user decision on merged: %v", err)
	}
	if ch.ParentID != "" {
		t.Fatalf("merged activity reported a parent: %+v", ch)
	}
	if r := e.row(merged, "distance"); r.source != "gps" || r.origin != "user" {
		t.Fatalf("user decision on merged not stored: %+v", r)
	}
	before := e.fvDistance(merged)
	ch, err = e.db.ApplyActivityTotals(e.ctx, gpsSrc, database.TotalsOptions{File: &database.FileTotals{
		DistanceM: new(12345.0), Only: []valuecheck.Metric{valuecheck.MetricDistance},
	}})
	if err != nil {
		t.Fatalf("source totals: %v", err)
	}
	if ch.ParentID != "" {
		t.Fatalf("fusion source reported the merged activity as parent: %+v", ch)
	}
	if after := e.fvDistance(merged); !wtNear(after, *before) {
		t.Fatalf("merged distance %v changed to %v after a source change", *before, after)
	}
}

func (e *wtEnv) fvGroup(members ...string) string {
	e.t.Helper()
	var gid string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&gid); err != nil {
		e.t.Fatalf("insert group: %v", err)
	}
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO recording_group_members (group_id, activity_id, is_fused)
		SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, gid, members); err != nil {
		e.t.Fatalf("insert group members: %v", err)
	}
	return gid
}

func (e *wtEnv) fvGroupDistanceDecision(own, source string) {
	e.t.Helper()
	e.apply(own, database.TotalsOptions{UserDecision: &database.UserDecision{
		Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: source,
	}})
	var src *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT source_activity_id::text FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, own).Scan(&src); err != nil || src == nil || *src != source {
		e.t.Fatalf("setup: group decision source = %v, %v; want %s", src, err, source)
	}
}

// fvWaitSourceUnavailable runs the queued re-checks and asserts that the
// activity's distance decision turned into the source_unavailable
// fallback.
func (e *wtEnv) fvWaitSourceUnavailable(id string) {
	e.t.Helper()
	drainQueuedRecompute(e.t, e.ctx, e.h, e.user)
	var reason, src *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT reason_code, source_activity_id::text FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, id).Scan(&reason, &src); err != nil {
		e.t.Fatalf("read decision: %v", err)
	}
	if reason == nil || *reason != "source_unavailable" {
		e.t.Fatalf("no re-check: reason %v source activity %v", reason, src)
	}
	if src != nil {
		e.t.Fatalf("fallback still references source activity %s", *src)
	}
}

func TestFusionMerge_GroupModeRechecksOtherMembers(t *testing.T) {
	e := newWTEnv(t)
	gpsSrc := e.activity()
	hrSrc := e.fvHRSource()
	other := e.activity()
	sib := e.activity()
	gid := e.fvGroup(gpsSrc, hrSrc, other, sib)
	e.fvGroupDistanceDecision(other, sib)

	// Removed without the delete hooks, so only the fusion re-check can
	// notice that other's group source is gone.
	if _, err := e.pool.Exec(e.ctx, `DELETE FROM activities WHERE id = $1`, sib); err != nil {
		t.Fatalf("raw delete sibling: %v", err)
	}

	body := mustJSON(FusionMergeRequest{
		Sources:  []string{gpsSrc, hrSrc},
		FieldMap: map[string]string{"gps": gpsSrc, "hr": hrSrc},
		GroupID:  &gid,
	})
	req := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.user))
	rr := httptest.NewRecorder()
	e.h.FusionMerge(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge = %d: %s", rr.Code, rr.Body.String())
	}
	e.fvWaitSourceUnavailable(other)
}

// An ad-hoc fusion takes its sources out of their recording group: the
// members that stay are re-checked, and one whose group source was a
// fusion source falls back to its file value.
func TestFusionMerge_AdHocModeRechecksRemainingMembers(t *testing.T) {
	e := newWTEnv(t)
	gpsSrc := e.activity()
	hrSrc := e.fvHRSource()
	other := e.activity()
	keep := e.activity()
	e.fvGroup(gpsSrc, hrSrc, other, keep)
	e.fvGroupDistanceDecision(other, gpsSrc)

	body := mustJSON(FusionMergeRequest{
		Sources:  []string{gpsSrc, hrSrc},
		FieldMap: map[string]string{"gps": gpsSrc, "hr": hrSrc},
	})
	req := httptest.NewRequest(http.MethodPost, "/fusion-merge", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.user))
	rr := httptest.NewRecorder()
	e.h.FusionMerge(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("FusionMerge = %d: %s", rr.Code, rr.Body.String())
	}
	var queued bool
	if err := e.pool.QueryRow(e.ctx, `
		SELECT recheck_totals FROM activity_derived_recompute_queue WHERE activity_id = $1`, other).Scan(&queued); err != nil || !queued {
		t.Fatalf("remaining member not queued for a re-check: %v, %v", queued, err)
	}
	drainQueuedRecompute(e.t, e.ctx, e.h, e.user)
	var reason *string
	if err := e.pool.QueryRow(e.ctx, `
		SELECT reason_code FROM activity_value_decisions
		WHERE activity_id = $1 AND metric = 'distance'`, other).Scan(&reason); err != nil {
		t.Fatalf("read decision: %v", err)
	}
	if reason == nil || *reason != "source_unavailable" {
		t.Fatalf("remaining member not re-checked: reason %v", reason)
	}
}

func TestRevertFusion_RechecksDependentsOfFusionResult(t *testing.T) {
	e := newWTEnv(t)
	merged := e.fuse(e.activity(), e.fvHRSource())
	other := e.activity()
	keep := e.activity()
	e.fvGroup(other, merged, keep)
	e.fvGroupDistanceDecision(other, merged)

	req := httptest.NewRequest(http.MethodDelete, "/activities/"+merged+"/fusion", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", merged)
	req = req.WithContext(context.WithValue(
		context.WithValue(req.Context(), chi.RouteCtxKey, rctx), middleware.UserIDKey, e.user))
	rr := httptest.NewRecorder()
	e.h.RevertFusion(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("RevertFusion = %d: %s", rr.Code, rr.Body.String())
	}
	e.fvWaitSourceUnavailable(other)
}
