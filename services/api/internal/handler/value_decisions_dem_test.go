package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// The elevation model as an elevation source of the value decision API:
// value_check.elevation.dem_availability and the transitions it gates, on
// the synthetic hike of recompute_value_totals_test.go.

// vddTile inserts a tile of a usable source over the hike's box whose every
// cell is NODATA: its footprint counts as covered on read while the model
// has no value anywhere.
func vddNoDataTile(t *testing.T, e *rvtEnv) {
	t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(60, 60, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, -9999::float8, -9999::float8))
		RETURNING rid`,
		"lidar_vdd_"+uuid.NewString()[:8], rvtLng0-0.01, rvtLat0+0.05).Scan(&rid); err != nil {
		t.Fatalf("insert NODATA raster tile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})
}

// vddFarTile inserts a tile far from the hike, so the capability is
// available while the hike has no coverage.
func vddFarTile(t *testing.T, e *rvtEnv) {
	t.Helper()
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_AddBand(
			ST_MakeEmptyRaster(10, 10, $2::float8, $3::float8, 0.001, -0.001, 0, 0, 4326),
			'32BF'::text, 500::float8, NULL))
		RETURNING rid`,
		"lidar_vdd_"+uuid.NewString()[:8], rvtLng0+20, rvtLat0+10).Scan(&rid); err != nil {
		t.Fatalf("insert far raster tile: %v", err)
	}
	t.Cleanup(func() {
		_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
	})
}

// vddAvailability reads dem_availability from the activity detail with a
// fresh capability state.
func (e *rvtEnv) vddAvailability(id string) database.DEMAvailability {
	e.t.Helper()
	capabilities.InvalidateCache()
	e.t.Cleanup(capabilities.InvalidateCache)
	a := e.detailValueCheck(id).Elevation.DEMAvailability
	if a == nil {
		e.t.Fatal("value_check.elevation without dem_availability")
	}
	return *a
}

// vddReason fails unless dem_availability is unavailable with reason.
func (e *rvtEnv) vddReason(id, what, reason string) database.DEMAvailability {
	e.t.Helper()
	a := e.vddAvailability(id)
	if a.Available || a.Reason != reason {
		e.t.Fatalf("%s: dem_availability %+v, want unavailable %s", what, a, reason)
	}
	return a
}

// vddRefused sends PUT elevation dem and expects 422 dem_unavailable with
// reason and no transition row.
func (e *rvtEnv) vddRefused(id, reason string) {
	e.t.Helper()
	rows := e.vtrCount(`SELECT count(*) FROM activity_value_transitions WHERE activity_id = $1`, id)
	rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"})
	if rec.Code != http.StatusUnprocessableEntity || problemCode(e.t, rec) != valueCodeDEMUnavailable {
		e.t.Fatalf("PUT dem: %d %s, want 422 dem_unavailable", rec.Code, rec.Body.String())
	}
	var p struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || p.Reason != reason {
		e.t.Fatalf("PUT dem problem %s (%v), want reason %s", rec.Body.String(), err, reason)
	}
	if n := e.vtrCount(`SELECT count(*) FROM activity_value_transitions WHERE activity_id = $1`, id); n != rows {
		e.t.Fatalf("refused PUT dem changed the transition rows: %d → %d", rows, n)
	}
}

// Every read-side reason of dem_availability, in the order they apply.
func TestValueDecisionAPI_DEMAvailabilityReasons(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))

	// No coverage over the hike, the capability available through a far tile.
	vddFarTile(t, e)
	e.vddReason(id, "no tile over the hike", database.DEMReasonCoverageNone)
	e.vddRefused(id, database.DEMReasonCoverageNone)

	vtdHalfDEMTile(t, e, 830)
	a := e.vddReason(id, "half covered", database.DEMReasonCoveragePartial)
	if a.CoveragePct == nil || *a.CoveragePct <= 0 || *a.CoveragePct >= 100 || a.Applied {
		t.Fatalf("half covered: dem_availability %+v, want a partial coverage_pct", a)
	}
	e.vddRefused(id, database.DEMReasonCoveragePartial)

	rvtDEMTile(t, e, 830)
	if a := e.vddAvailability(id); !a.Available || a.Reason != "" || a.CoveragePct != nil || a.Applied {
		t.Fatalf("covered: dem_availability %+v, want available", a)
	}

	// The capability comes first.
	e.h.Config = &HandlerConfig{DeploymentProfile: "core"}
	e.vddReason(id, "core profile", database.DEMReasonCapabilityUnavailable)
	e.vddRefused(id, database.DEMReasonCapabilityUnavailable)
	e.h.Config = nil

	// Originals without stream points, or none.
	for _, format := range []string{"manual", "strava_csv"} {
		e.exec(`UPDATE activities SET original_file_format = $2 WHERE id = $1`, id, format)
		e.vddReason(id, "original "+format, database.DEMReasonNoOriginalFile)
	}
	e.vddRefused(id, database.DEMReasonNoOriginalFile)
	e.exec(`UPDATE activities SET original_file_format = 'fit', file_id = NULL WHERE id = $1`, id)
	e.vddReason(id, "no file", database.DEMReasonNoOriginalFile)

	// Indoor: elevation is not checked, which precedes the missing file.
	e.exec(`UPDATE activities SET is_indoor = true WHERE id = $1`, id)
	e.vddReason(id, "indoor", database.DEMReasonNotChecked)

	// Too little GPS: distance is not checked while elevation still is.
	gpsID, _ := e.activity(rvtFIT(t, rvtRound(total)))
	e.exec(`UPDATE activity_streams SET lat = NULL, lng = NULL WHERE activity_id = $1 AND time > $2`,
		gpsID, rvtStart.Add(600e9))
	e.exec(`UPDATE activities SET streams_rev = streams_rev + 1 WHERE id = $1`, gpsID)
	vc := e.detailValueCheck(gpsID)
	if el := vc.Elevation.Eligibility; el == nil || el.Status == valuecheck.EligibilityUnknown {
		t.Fatalf("low GPS: elevation eligibility %+v, want checked", el)
	}
	e.vddReason(gpsID, "low GPS coverage", database.DEMReasonNoGPS)
}

// The verdict of a failed dem job wins over the read-side estimate while
// the stored stream and the tiles are those it was measured on: the
// detail reports it, a new request is refused, and a new tile makes the
// read side decide again.
func TestValueDecisionAPI_DEMJobFailureIsCurrent(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	vddNoDataTile(t, e)

	if a := e.vddAvailability(id); !a.Available {
		t.Fatalf("NODATA tile: dem_availability %+v, want available on read", a)
	}
	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	vc := e.detailValueCheck(id)
	tr := vc.Elevation.Transition
	if tr == nil || tr.State != database.ValueTransitionFailed || tr.FailedCode == nil || *tr.FailedCode != valueTransitionCodeCoverage {
		t.Fatalf("transition %+v, want failed coverage_partial", tr)
	}
	if alt := e.firstAltitude(id); alt != 800 {
		t.Fatalf("stored altitude %.2f, want the recorded 800", alt)
	}
	a := e.vddReason(id, "failed job", database.DEMReasonCoveragePartial)
	if a.CoveragePct == nil {
		t.Fatalf("failed job: dem_availability %+v without coverage_pct", a)
	}
	e.vddRefused(id, database.DEMReasonCoveragePartial)
	if rec := e.postCorrectElevation(id); rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueCodeDEMUnavailable {
		t.Fatalf("correct-elevation after the failure: %d %s, want 422 dem_unavailable", rec.Code, rec.Body.String())
	}
	if tr := e.detailValueCheck(id).Elevation.Transition; tr == nil || tr.State != database.ValueTransitionFailed {
		t.Fatalf("refused requests changed the failed row: %+v", tr)
	}

	// A new tile: the failure is no longer current.
	rvtDEMTile(t, e, 830)
	if a := e.vddAvailability(id); !a.Available || a.Reason != "" {
		t.Fatalf("after a new tile: dem_availability %+v, want available", a)
	}
	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))
	if tr := e.detailValueCheck(id).Elevation.Transition; tr == nil || tr.State != database.ValueTransitionPending {
		t.Fatalf("transition %+v, want pending again", tr)
	}
}

// A request for the elevation model after a switch-back was queued cancels
// the switch-back (the latest request wins): the job finds nothing and the
// altitude stays the model's.
func TestValueDecisionAPI_DEMCancelsQueuedSwitchBack(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)

	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	if alt := e.firstAltitude(id); alt != 830 {
		t.Fatalf("stored altitude %.2f, want the model's 830", alt)
	}
	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}))
	if rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT dem after the queued switch-back: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if tr := e.detailValueCheck(id).Elevation.Transition; tr != nil {
		t.Fatalf("switch-back %+v kept, want cancelled", tr)
	}
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, processed, _ := e.vtrJob(jobID); processed != 0 {
		t.Fatalf("job processed %d transitions, want none", processed)
	}
	if alt := e.firstAltitude(id); alt != 830 {
		t.Fatalf("stored altitude %.2f after the cancelled switch-back, want the model's 830", alt)
	}
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" {
		t.Fatalf("decision %s, want dem", rvtStr(r.Source))
	}
}

// A synchronous elevation decision while a dem request is pending (the
// stored altitude still the recorded one) is applied at once and cancels
// the pending request; a stale If-Match on a request that would queue
// returns 409 and queues nothing.
func TestValueDecisionAPI_DEMPendingAndStaleVersion(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)

	r0, _ := e.row(id, valuecheck.MetricElevation)
	stale := quoted(r0.Version + 5)
	rec := e.putDecision(id, valuecheck.MetricElevation, stale, map[string]string{"source": "dem"})
	if rec.Code != http.StatusConflict || problemCode(t, rec) != valueCodeVersionConflict {
		t.Fatalf("PUT dem with a stale If-Match: %d %s, want 409", rec.Code, rec.Body.String())
	}
	if n := e.vtrCount(`SELECT count(*) FROM activity_value_transitions WHERE activity_id = $1`, id); n != 0 {
		t.Fatalf("stale PUT queued %d transitions", n)
	}

	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, quoted(r0.Version), map[string]string{"source": "dem"}))
	rec = e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "recording"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT recording with a pending dem request: %d %s, want 200", rec.Code, rec.Body.String())
	}
	vc := decodeValueCheck(t, rec)
	if vc.Elevation.Transition != nil {
		t.Fatalf("pending dem request %+v kept, want cancelled", vc.Elevation.Transition)
	}
	if vc.Elevation.Decision == nil || vc.Elevation.Decision.Source != valuecheck.SourceRecording {
		t.Fatalf("decision %+v, want recording", vc.Elevation.Decision)
	}
	if vc.Elevation.DEMAvailability == nil || !vc.Elevation.DEMAvailability.Available {
		t.Fatalf("200 value_check dem_availability %+v, want available", vc.Elevation.DEMAvailability)
	}
	if alt := e.firstAltitude(id); alt != 800 {
		t.Fatalf("stored altitude %.2f, want the recorded 800", alt)
	}
}

// The legacy elevation endpoints answer through the same request path:
// correct-elevation 202 / 200 while applied, reset-elevation 202 while
// applied and 422 no_original_file without an original with stream points.
func TestValueDecisionAPI_DEMLegacyEndpoints(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)

	vdAccepted(t, e.postCorrectElevation(id))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	if rec := e.postCorrectElevation(id); rec.Code != http.StatusOK {
		t.Fatalf("correct-elevation while applied: %d %s, want 200", rec.Code, rec.Body.String())
	}
	e.exec(`UPDATE activities SET original_file_format = 'manual' WHERE id = $1`, id)
	rec := e.postCorrection(id, "reset-elevation")
	if rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueTransitionCodeNoOriginal {
		t.Fatalf("reset-elevation without an original with points: %d %s, want 422 no_original_file", rec.Code, rec.Body.String())
	}
	rec = e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"})
	if rec.Code != http.StatusUnprocessableEntity || problemCode(t, rec) != valueTransitionCodeNoOriginal {
		t.Fatalf("PUT file without an original with points: %d %s, want 422 no_original_file", rec.Code, rec.Body.String())
	}
	e.exec(`UPDATE activities SET original_file_format = 'fit' WHERE id = $1`, id)
	vdAccepted(t, e.postCorrection(id, "reset-elevation"))
}
