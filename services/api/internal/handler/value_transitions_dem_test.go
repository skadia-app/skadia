package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Elevation model transitions (correct-elevation) through the
// value_transition worker, on the synthetic hike of
// recompute_value_totals_test.go.

// vtdHalfDEMTile inserts a tile like rvtDEMTile that covers only the
// northern part of the hike (from 0.02° north of the start).
func vtdHalfDEMTile(t *testing.T, e *rvtEnv, elevation float64) {
	t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(60, 30, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, $4::float8, NULL))
		RETURNING rid`,
		"lidar_vtd_"+uuid.NewString()[:8], rvtLng0-0.01, rvtLat0+0.05, elevation).Scan(&rid); err != nil {
		t.Fatalf("insert synthetic raster tile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})
}

// vtdRequest posts correct-elevation for a new hike and expects 202.
func (e *rvtEnv) vtdRequest(id string) {
	e.t.Helper()
	if rec := e.postCorrectElevation(id); rec.Code != http.StatusAccepted {
		e.t.Fatalf("correct-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
}

// vtdUnchanged fails unless the activity still has its recorded altitude,
// streams_rev and no elevation decision.
func (e *rvtEnv) vtdUnchanged(id string, rev int64) {
	e.t.Helper()
	if alt := e.firstAltitude(id); alt != 800 {
		e.t.Fatalf("stored altitude %.2f, want the recorded 800", alt)
	}
	if got := e.streamsRev(id); got != rev {
		e.t.Fatalf("streams_rev %d → %d", rev, got)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); r.Source != nil {
		e.t.Fatalf("decision %s stored", rvtStr(r.Source))
	}
	if c := e.cols(id); rvtStr(c.ElevationSource) == "dem" {
		e.t.Fatal("mirror dem without the rewrite")
	}
}

// A GPS point outside the tiles: nothing is written, the transition stays
// failed with coverage_partial and the facts it was measured on, and the
// job ends failed with a notification. The request side refuses such an
// activity up front (dem_availability), so the transition is enqueued
// directly: it stands for a request made while the coverage looked
// complete.
func TestDEMTransition_CoveragePartial(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	vtdHalfDEMTile(t, e, 830)
	rev := e.streamsRev(id)

	if rec := e.postCorrectElevation(id); rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeDEMUnavailable {
		t.Fatalf("correct-elevation with half coverage: %d %s, want 422 dem_unavailable", rec.Code, rec.Body.String())
	}
	if err := e.h.DB.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) error {
		return database.EnqueueValueTransitionTx(e.ctx, tx, id, e.userID, valuecheck.MetricElevation, valuecheck.SourceDEM)
	}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := e.h.startValueTransitionJob(e.ctx, e.userID); err != nil {
		t.Fatal(err)
	}
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	e.vtdUnchanged(id, rev)
	st, ok := e.vtrState(id, valuecheck.MetricElevation)
	if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != valueTransitionCodeCoverage {
		t.Fatalf("transition %+v (exists %t), want failed coverage_partial", st, ok)
	}
	if st.FailedCoveragePct == nil || *st.FailedCoveragePct <= 0 || *st.FailedCoveragePct >= 100 ||
		st.FailedStreamsRev == nil || *st.FailedStreamsRev != rev || st.FailedDEMTiles == "" {
		t.Fatalf("failure facts pct %v rev %v tiles %q, want a partial pct, streams_rev %d and the tile fingerprint",
			st.FailedCoveragePct, st.FailedStreamsRev, st.FailedDEMTiles, rev)
	}
	if status, processed, failed := e.vtrJob(jobID); status != "failed" || processed != 1 || failed != 1 {
		t.Fatalf("job %s processed %d failed %d, want failed 1/1", status, processed, failed)
	}
	if n := e.vtrCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID); n != 1 {
		t.Fatalf("notifications = %d, want 1", n)
	}
}

// A request cancelled after the claim (a later synchronous decision, under
// the stream lock) is superseded: the worker writes nothing and the row
// stays deleted.
func TestDEMTransition_CancelledAfterClaim(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)
	rev := e.streamsRev(id)

	e.vtdRequest(id)
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, valueTransitionBatch, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %d items, %v; want 1", len(items), err)
	}
	if err := e.h.DB.WithActivityStreamsLock(e.ctx, id, func(tx pgx.Tx) error {
		return database.CancelValueTransitionTx(e.ctx, tx, id, valuecheck.MetricElevation)
	}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	res := e.h.runValueTransition(e.ctx, items[0])
	if !res.Superseded {
		t.Fatalf("result %+v, want superseded", res)
	}
	if failed, err := e.h.DB.FinishValueTransition(e.ctx, items[0], res); err != nil || failed {
		t.Fatalf("finish = %t, %v", failed, err)
	}
	e.vtdUnchanged(id, rev)
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("cancelled transition came back")
	}
}

// A re-request while the claimed item runs supersedes the item; the next
// loop claims the row again and applies it.
func TestDEMTransition_RerequestDuringRun(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)
	rev := e.streamsRev(id)

	e.vtdRequest(id)
	items, err := e.h.DB.ClaimValueTransitions(e.ctx, e.userID, valueTransitionBatch, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim = %d items, %v; want 1", len(items), err)
	}
	e.vtdRequest(id)
	res := e.h.runValueTransition(e.ctx, items[0])
	if !res.Superseded {
		t.Fatalf("result %+v, want superseded", res)
	}
	if _, err := e.h.DB.FinishValueTransition(e.ctx, items[0], res); err != nil {
		t.Fatalf("finish: %v", err)
	}
	e.vtdUnchanged(id, rev)
	if st, ok := e.vtrState(id, valuecheck.MetricElevation); !ok || st.State != database.ValueTransitionPending {
		t.Fatalf("re-requested transition %+v (exists %t), want pending", st, ok)
	}

	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" || rvtStr(r.Origin) != "user" {
		t.Fatalf("decision %s/%s, want user dem", rvtStr(r.Source), rvtStr(r.Origin))
	}
	if alt := e.firstAltitude(id); alt != 830 {
		t.Fatalf("stored altitude %.2f, want the model's 830", alt)
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("applied transition kept its row")
	}
}
