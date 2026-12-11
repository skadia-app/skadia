package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the correction endpoints (correct-/reset-distance,
// correct-/reset-elevation) as value decisions, on the synthetic hike of
// recompute_value_totals_test.go.

// vcShadowFS records the .meta companions written for the activity files.
type vcShadowFS struct {
	rvtShadowFS
	metaMu *sync.Mutex
	metas  map[string][]byte
}

func (m vcShadowFS) PutCompanion(_ context.Context, _, fileID, suffix string, data []byte) error {
	if suffix == ".meta" {
		m.metaMu.Lock()
		m.metas[fileID] = data
		m.metaMu.Unlock()
	}
	return nil
}

func newVCEnv(t *testing.T) (*rvtEnv, vcShadowFS) {
	t.Helper()
	e := newRVTEnv(t)
	fs := vcShadowFS{rvtShadowFS: e.fs, metaMu: &sync.Mutex{}, metas: map[string][]byte{}}
	e.h.ShadowFS = fs
	return e, fs
}

// metaDecisions returns the value decisions of the last .meta companion
// written for fileID.
func (m vcShadowFS) metaDecisions(t *testing.T, fileID string) []sidecar.MetaValueDecision {
	t.Helper()
	m.metaMu.Lock()
	raw, ok := m.metas[fileID]
	m.metaMu.Unlock()
	if !ok {
		t.Fatalf("no .meta companion written for file %s", fileID)
	}
	var meta sidecar.MetaFile
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("decode .meta: %v", err)
	}
	return meta.ValueDecisions
}

func hasMetaDecision(ds []sidecar.MetaValueDecision, metric valuecheck.Metric, source valuecheck.Source) bool {
	for _, d := range ds {
		if d.Metric == string(metric) && d.Source == string(source) {
			return true
		}
	}
	return false
}

// postAndRun sends a correction request that must answer 202 and runs the
// started value_transition job to completion.
func (e *rvtEnv) postAndRun(id, path string) {
	e.t.Helper()
	rec := e.postCorrection(id, path)
	if rec.Code != http.StatusAccepted {
		e.t.Fatalf("%s: status %d (%s), want 202", path, rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["job_id"] == "" || body["status"] != "started" {
		e.t.Fatalf("%s: body %s, want job_id and status started", path, rec.Body.String())
	}
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		e.t.Fatalf("%s: run: %v", path, err)
	}
	if jobID != body["job_id"] {
		e.t.Fatalf("%s: ran job %s, the request started %s", path, jobID, body["job_id"])
	}
	if status, processed, failed := e.vtrJob(jobID); status != "completed" || processed != 1 || failed != 0 {
		e.t.Fatalf("%s: job %s processed %d failed %d, want completed 1/0", path, status, processed, failed)
	}
}

// runJob creates a background job and runs fn for it synchronously; it
// returns the job's final status and error text.
func (e *rvtEnv) runJob(jobType, activityID string, fn func(jobID string)) (status, errText string) {
	e.t.Helper()
	jobID, err := e.h.DB.InsertBackgroundJob(e.ctx, e.userID, jobType, &activityID, nil, 1)
	if err != nil {
		e.t.Fatalf("insert job: %v", err)
	}
	fn(jobID)
	return e.jobState(jobID)
}

func (e *rvtEnv) jobState(jobID string) (status, errText string) {
	e.t.Helper()
	var msg *string
	if err := e.pool.QueryRow(e.ctx, `SELECT status, error FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &msg); err != nil {
		e.t.Fatalf("read job: %v", err)
	}
	if msg != nil {
		errText = *msg
	}
	return status, errText
}

// waitJob waits until the background job leaves running (2 min at most).
func (e *rvtEnv) waitJob(jobID string) (status, errText string) {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		status, errText = e.jobState(jobID)
		if status != "running" || time.Now().After(deadline) {
			return status, errText
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (e *rvtEnv) streamsRev(id string) int64 {
	e.t.Helper()
	var rev int64
	if err := e.pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, id).Scan(&rev); err != nil {
		e.t.Fatalf("read streams_rev: %v", err)
	}
	return rev
}

// speeds returns moving_time_s and avg_speed_ms.
func (e *rvtEnv) speeds(id string) (movingS *int, avg *float64) {
	e.t.Helper()
	if err := e.pool.QueryRow(e.ctx, `SELECT moving_time_s, avg_speed_ms FROM activities WHERE id = $1`, id).Scan(&movingS, &avg); err != nil {
		e.t.Fatalf("read speeds: %v", err)
	}
	return movingS, avg
}

// rawHaversineM is the uncleaned sum over the stored GPS points, the value
// correct-distance stored before it became a value decision.
func (e *rvtEnv) rawHaversineM(id string) float64 {
	e.t.Helper()
	pts, err := e.h.DB.GetActivityGPSStream(e.ctx, id)
	if err != nil {
		e.t.Fatalf("load gps stream: %v", err)
	}
	var sum float64
	for i := 1; i < len(pts); i++ {
		sum += geo.DistanceHaversine(pts[i-1].Lat, pts[i-1].Lng, pts[i].Lat, pts[i].Lng)
	}
	return sum
}

// correct-distance stores the user's gps decision with the cleaned GPS
// distance (not the raw sum), derives the speeds and the mirror, and the
// decision survives every reprocess (issue #185). reset-distance then makes
// the file value effective without re-parsing the file.
func TestValueCorrections_CorrectAndResetDistance(t *testing.T) {
	e, fs := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, fileID := e.activity(rvtFIT(t, fileDist))

	e.postAndRun(id, "correct-distance")
	r, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" || rvtStr(r.Review) != "acknowledged" || r.Applied == nil {
		t.Fatalf("decision = %s/%s review %s applied %s, want user gps acknowledged",
			rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Review), rvtF(r.Applied))
	}
	gps := *r.Applied
	if gps < total*0.9 || gps > total*1.1 {
		t.Fatalf("gps candidate %.1f, want near the walked %.1f", gps, total)
	}
	// The cleaned candidate, not the raw sum over the points.
	if raw := e.rawHaversineM(id); raw-gps < 10 {
		t.Fatalf("applied %.1f is not below the raw haversine sum %.1f: the raw sum was applied", gps, raw)
	}
	c := e.cols(id)
	if !rvtNear(c.DistanceM, gps, 1e-6) || rvtStr(c.DistanceSource) != "computed" {
		t.Fatalf("distance %s mirror %s, want %.3f computed", rvtF(c.DistanceM), rvtStr(c.DistanceSource), gps)
	}
	if mt, avg := e.speeds(id); mt == nil || avg == nil || !rvtNear(avg, gps/float64(*mt), 1e-6) {
		t.Fatalf("avg speed %s, want distance / moving time", rvtF(avg))
	}
	if !hasMetaDecision(fs.metaDecisions(t, fileID), valuecheck.MetricDistance, valuecheck.SourceGPS) {
		t.Fatalf(".meta lists %+v, want the gps distance decision", fs.metaDecisions(t, fileID))
	}

	// #185: a metrics reprocess re-parses the file distance and keeps the
	// corrected distance effective.
	for _, scope := range [][]string{{"metrics"}, {"streams", "metrics"}, {"streams", "metrics", "sport_type", "details"}} {
		e.reprocess(id, scope...)
		r, _ := e.row(id, valuecheck.MetricDistance)
		c := e.cols(id)
		if rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "user" || !rvtNear(c.DistanceM, gps, 1e-6) || rvtStr(c.DistanceSource) != "computed" {
			t.Fatalf("after reprocess %v: decision %s/%s distance %s mirror %s, want user gps %.3f computed",
				scope, rvtStr(r.Source), rvtStr(r.Origin), rvtF(c.DistanceM), rvtStr(c.DistanceSource), gps)
		}
		if !rvtNear(r.FileValue, fileDist, 0.01) {
			t.Fatalf("after reprocess %v: file value %s, want %.2f", scope, rvtF(r.FileValue), fileDist)
		}
	}

	// reset-distance: the file value is known, so no re-parse and no job:
	// the decision is stored at once.
	rev := e.streamsRev(id)
	jobs := e.jobCount(id)
	if rec := e.postCorrection(id, "reset-distance"); rec.Code != http.StatusOK {
		t.Fatalf("reset-distance: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if got := e.jobCount(id); got != jobs {
		t.Fatalf("reset-distance with a known file value created jobs: %d → %d", jobs, got)
	}
	if got := e.streamsRev(id); got != rev {
		t.Fatalf("reset-distance rewrote the stream (streams_rev %d → %d) although the file value is known", rev, got)
	}
	r, _ = e.row(id, valuecheck.MetricDistance)
	c = e.cols(id)
	if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" || !rvtNear(c.DistanceM, fileDist, 0.01) || rvtStr(c.DistanceSource) != "device" {
		t.Fatalf("after reset: decision %s/%s distance %s mirror %s, want user file %.2f device",
			rvtStr(r.Source), rvtStr(r.Origin), rvtF(c.DistanceM), rvtStr(c.DistanceSource), fileDist)
	}
	if ds := fs.metaDecisions(t, fileID); !hasMetaDecision(ds, valuecheck.MetricDistance, valuecheck.SourceFile) {
		t.Fatalf(".meta lists %+v after reset, want the file distance decision", ds)
	}
	// The reset decision also survives a reprocess.
	e.reprocess(id, "streams", "metrics")
	if c := e.cols(id); !rvtNear(c.DistanceM, fileDist, 0.01) || rvtStr(c.DistanceSource) != "device" {
		t.Fatalf("reset after reprocess: distance %s mirror %s, want file %.2f device", rvtF(c.DistanceM), rvtStr(c.DistanceSource), fileDist)
	}
}

// reset-distance on a correction carried over by the migration (file value
// unknown) re-parses the file first, then applies the file value.
func TestValueCorrections_ResetDistanceMigrated(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	fileDist := rvtRound(total * 0.5)
	id, _ := e.activity(rvtFIT(t, fileDist))

	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
	e.exec(`UPDATE activities SET distance_m = $2, distance_source = 'computed' WHERE id = $1`, id, total)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			applied_value, reason_code, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'distance', 'gps', 'user', $3, 'migrated', 1, 'acknowledged', now())`,
		id, e.userID, total)

	rev := e.streamsRev(id)
	e.postAndRun(id, "reset-distance")
	if got := e.streamsRev(id); got == rev {
		t.Fatalf("reset-distance did not re-parse the file for an unknown file value")
	}
	r, _ := e.row(id, valuecheck.MetricDistance)
	if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" || !rvtNear(r.FileValue, fileDist, 0.01) || rvtStr(r.FileOrigin) != "device_session" {
		t.Fatalf("decision %s/%s file %s origin %s, want user file %.2f device_session",
			rvtStr(r.Source), rvtStr(r.Origin), rvtF(r.FileValue), rvtStr(r.FileOrigin), fileDist)
	}
	if c := e.cols(id); !rvtNear(c.DistanceM, fileDist, 0.01) || rvtStr(c.DistanceSource) != "device" {
		t.Fatalf("distance %s mirror %s, want file %.2f device", rvtF(c.DistanceM), rvtStr(c.DistanceSource), fileDist)
	}
}

// correct-elevation requests the elevation model transition (202); the
// value_transition job rewrites the altitude from the model and stores the
// dem decision with its totals and mirror, silently. A second request
// answers 200 with the value check. reset-elevation requests the switch-back
// (202): the job restores the recorded altitude from the original file and
// stores the file decision, although the tiles are still there.
func TestValueCorrections_CorrectAndResetElevation(t *testing.T) {
	e, fs := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, fileID := e.activity(rvtFIT(t, rvtRound(total)))
	const demElev = 830.0

	rvtDEMTile(t, e, demElev)
	rec := e.postCorrectElevation(id)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("correct-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["job_id"] == "" || body["status"] != "started" {
		t.Fatalf("correct-elevation: body %s, want job_id and status started", rec.Body.String())
	}
	if st, ok := e.vtrState(id, valuecheck.MetricElevation); !ok || st.State != database.ValueTransitionPending || st.Target != valuecheck.SourceDEM {
		t.Fatalf("transition %+v (exists %t), want pending dem", st, ok)
	}
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if jobID != body["job_id"] {
		t.Fatalf("ran job %s, the request started %s", jobID, body["job_id"])
	}
	if status, processed, failed := e.vtrJob(jobID); status != "completed" || processed != 1 || failed != 0 {
		t.Fatalf("job %s processed %d failed %d, want completed 1/0", status, processed, failed)
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		t.Fatal("applied transition kept its row")
	}
	if n := e.vtrCount(`SELECT count(*) FROM notifications WHERE user_id = $1`, e.userID); n != 0 {
		t.Fatalf("notifications after a successful run = %d, want 0", n)
	}
	if alt := e.firstAltitude(id); alt != demElev {
		t.Fatalf("stored altitude %.2f, want DEM %.2f", alt, demElev)
	}
	r, ok := e.row(id, valuecheck.MetricElevation)
	if !ok || rvtStr(r.Source) != "dem" || rvtStr(r.Origin) != "user" || r.Applied == nil {
		t.Fatalf("decision %s/%s applied %s, want user dem", rvtStr(r.Source), rvtStr(r.Origin), rvtF(r.Applied))
	}
	c := e.cols(id)
	if !rvtNear(c.GainM, *r.Applied, 1e-6) || !rvtNear(c.LossM, *r.AppliedLoss, 1e-6) || rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("gain %s loss %s mirror %s, want applied %s/%s dem",
			rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource), rvtF(r.Applied), rvtF(r.AppliedLoss))
	}
	if rvtNear(c.GainM, 300, 1) {
		t.Fatalf("dem gain %s equals the file gain", rvtF(c.GainM))
	}
	if !rvtNear(r.FileValue, 300, 1e-6) {
		t.Fatalf("file value %s, want the file gain 300", rvtF(r.FileValue))
	}
	if !hasMetaDecision(fs.metaDecisions(t, fileID), valuecheck.MetricElevation, valuecheck.SourceDEM) {
		t.Fatalf(".meta lists %+v, want the dem elevation decision", fs.metaDecisions(t, fileID))
	}
	demGain := *r.Applied

	// Already DEM: 200 with the value check, no transition, no job.
	rec = e.postCorrectElevation(id)
	if rec.Code != http.StatusOK {
		t.Fatalf("correct-elevation on DEM altitude: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var vc database.ActivityValueCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &vc); err != nil {
		t.Fatalf("decode value check: %v (%s)", err, rec.Body.String())
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok || e.vtrRunningJobs() != 0 {
		t.Fatalf("correct-elevation on DEM altitude queued work")
	}

	// A reprocess keeps DEM: totals and mirror.
	e.reprocess(id, "streams", "metrics")
	if c := e.cols(id); !rvtNear(c.GainM, demGain, 1e-6) || rvtStr(c.ElevationSource) != "dem" {
		t.Fatalf("after reprocess: gain %s mirror %s, want DEM %.3f dem", rvtF(c.GainM), rvtStr(c.ElevationSource), demGain)
	}

	// reset-elevation: the tile is still there, yet the recorded altitude
	// comes back from the original file.
	e.vcResetElevation(id)
	if alt := e.firstAltitude(id); alt != 800 {
		t.Fatalf("stored altitude %.2f after reset, want recorded 800", alt)
	}
	r, _ = e.row(id, valuecheck.MetricElevation)
	c = e.cols(id)
	if rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" || !rvtNear(c.GainM, 300, 1e-6) || !rvtNear(c.LossM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("after reset: decision %s/%s gain %s loss %s mirror %s, want user file 300/300 device",
			rvtStr(r.Source), rvtStr(r.Origin), rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource))
	}
	if ds := fs.metaDecisions(t, fileID); !hasMetaDecision(ds, valuecheck.MetricElevation, valuecheck.SourceFile) {
		t.Fatalf(".meta lists %+v after reset, want the file elevation decision", ds)
	}
}

// reset-elevation on a correction carried over by the migration (dem
// decision, file value unknown) restores the recorded altitude and the file
// values.
func TestValueCorrections_ResetElevationMigrated(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total)))
	rvtDEMTile(t, e, 830)

	e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'elevation'`, id)
	e.exec(`UPDATE activities SET elevation_source = 'dem', elevation_gain_m = 42, elevation_loss_m = 42 WHERE id = $1`, id)
	e.exec(`
		INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
			applied_value, applied_loss_value, reason_code, algorithm_version, review_state, acknowledged_at)
		VALUES ($1, $2, 'elevation', 'dem', 'user', 42, 42, 'migrated', 1, 'acknowledged', now())`,
		id, e.userID)

	e.vcResetElevation(id)
	r, _ := e.row(id, valuecheck.MetricElevation)
	c := e.cols(id)
	if rvtStr(r.Source) != "file" || !rvtNear(r.FileValue, 300, 1e-6) || !rvtNear(c.GainM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		t.Fatalf("decision %s file %s gain %s mirror %s, want file 300 300 device",
			rvtStr(r.Source), rvtF(r.FileValue), rvtF(c.GainM), rvtStr(c.ElevationSource))
	}
	if alt := e.firstAltitude(id); alt != 800 {
		t.Fatalf("stored altitude %.2f, want recorded 800", alt)
	}
}

// vcResetElevation posts reset-elevation for an activity with elevation
// model altitude, expects 202 and runs the value_transition job to
// completion.
func (e *rvtEnv) vcResetElevation(id string) {
	e.t.Helper()
	rec := e.postCorrection(id, "reset-elevation")
	if rec.Code != http.StatusAccepted {
		e.t.Fatalf("reset-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["job_id"] == "" || body["status"] != "started" {
		e.t.Fatalf("reset-elevation: body %s, want job_id and status started", rec.Body.String())
	}
	jobID, err := e.vtrRun(vtrTTL)
	if err != nil {
		e.t.Fatalf("run: %v", err)
	}
	if status, processed, failed := e.vtrJob(jobID); status != "completed" || processed != 1 || failed != 0 {
		e.t.Fatalf("reset-elevation job %s processed %d failed %d, want completed 1/0", status, processed, failed)
	}
	if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok {
		e.t.Fatal("switch-back kept its transition row")
	}
}

// correct-distance answers 202 {job_id, status} and its job stores the gps
// decision; reset-distance with a known file value stores the file decision
// at once (200 with the value check). reset-elevation without elevation
// model altitude does the same.
func TestValueCorrections_EndpointContract(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	e.setSwitch(false)
	_, total := rvtTrack()
	id, _ := e.activity(rvtFIT(t, rvtRound(total*0.5)))

	r := chi.NewRouter()
	r.Post("/api/v1/activities/{id}/reset-elevation", e.h.ResetActivityElevation)
	e.postAndRun(id, "correct-distance")
	if row, _ := e.row(id, valuecheck.MetricDistance); rvtStr(row.Source) != "gps" {
		t.Fatalf("correct-distance: distance decision %s, want gps", rvtStr(row.Source))
	}
	rec := e.postCorrection(id, "reset-distance")
	if rec.Code != http.StatusOK {
		t.Fatalf("reset-distance: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if row, _ := e.row(id, valuecheck.MetricDistance); rvtStr(row.Source) != "file" || rvtStr(row.Origin) != "user" {
		t.Fatalf("reset-distance: distance decision %s/%s, want user file", rvtStr(row.Source), rvtStr(row.Origin))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+id+"/reset-elevation", nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset-elevation: status %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var vc database.ActivityValueCheck
	if err := json.Unmarshal(rec.Body.Bytes(), &vc); err != nil || vc.Metric(valuecheck.MetricElevation).Version == 0 {
		t.Fatalf("reset-elevation: body %s, want the value check with the elevation decision", rec.Body.String())
	}
	if row, _ := e.row(id, valuecheck.MetricElevation); rvtStr(row.Source) != "file" || rvtStr(row.Origin) != "user" {
		t.Fatalf("reset-elevation: elevation decision %s/%s, want user file", rvtStr(row.Source), rvtStr(row.Origin))
	}
}

// post sends a correction request through the endpoint routes.
func (e *rvtEnv) postCorrection(id, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := chi.NewRouter()
	r.Post("/api/v1/activities/{id}/correct-distance", e.h.CorrectActivityDistance)
	r.Post("/api/v1/activities/{id}/reset-distance", e.h.ResetActivityDistance)
	r.Post("/api/v1/activities/{id}/reset-elevation", e.h.ResetActivityElevation)
	r.Post("/api/v1/activities/{id}/correct-elevation", e.h.CorrectActivityElevation)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/activities/"+id+"/"+path, nil)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, e.userID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// postCorrectElevation sends correct-elevation once the capability cache
// sees the current tiles.
func (e *rvtEnv) postCorrectElevation(id string) *httptest.ResponseRecorder {
	e.t.Helper()
	capabilities.InvalidateCache()
	e.t.Cleanup(capabilities.InvalidateCache)
	return e.postCorrection(id, "correct-elevation")
}

func (e *rvtEnv) jobCount(id string) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM background_jobs WHERE entity_id = $1`, id).Scan(&n); err != nil {
		e.t.Fatalf("count jobs: %v", err)
	}
	return n
}

// The resets that need the original file refuse an activity whose file is
// not stored or cannot be read: 422, no job, no decision change. A distance
// reset with a known file value needs no file and still stores its decision.
// reset-elevation checks only that an original with stream points is
// stored; an unreadable one is found by its job, whose transition then
// fails with no_original_file and changes nothing.
func TestValueCorrections_ResetRefusedWithoutOriginalFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(e *rvtEnv, id, fileID string)
		// elevationQueued: reset-elevation answers 202 and its job fails.
		elevationQueued bool
	}{
		{"no file", func(e *rvtEnv, id, _ string) {
			e.exec(`UPDATE activities SET file_id = NULL WHERE id = $1`, id)
		}, false},
		{"unreadable file", func(e *rvtEnv, _, fileID string) {
			e.fs.mu.Lock()
			delete(e.fs.blobs, fileID)
			e.fs.mu.Unlock()
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newVCEnv(t)
			e.vtrCleanupJobs()
			e.setSwitch(false)
			_, total := rvtTrack()
			id, fileID := e.activity(rvtFIT(t, rvtRound(total*0.5)))

			// A dem decision over DEM altitude and a migrated distance
			// correction without a file value.
			e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1`, id)
			e.exec(`UPDATE activities SET elevation_source = 'dem', distance_m = $2, distance_source = 'computed' WHERE id = $1`, id, total)
			e.exec(`
				INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin,
					applied_value, applied_loss_value, reason_code, algorithm_version, review_state, acknowledged_at)
				VALUES ($1, $2, 'elevation', 'dem', 'user', 300, 300, 'migrated', 1, 'acknowledged', now()),
				       ($1, $2, 'distance', 'gps', 'user', $3, NULL, 'migrated', 1, 'acknowledged', now())`,
				id, e.userID, total)
			tc.remove(e, id, fileID)
			jobs := e.jobCount(id)
			rev := e.streamsRev(id)

			rec := e.postCorrection(id, "reset-distance")
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("reset-distance: status %d (%s), want 422", rec.Code, rec.Body.String())
			}
			rec = e.postCorrection(id, "reset-elevation")
			if tc.elevationQueued {
				if rec.Code != http.StatusAccepted {
					t.Fatalf("reset-elevation: status %d (%s), want 202", rec.Code, rec.Body.String())
				}
				if _, err := e.vtrRun(vtrTTL); err != nil {
					t.Fatalf("run: %v", err)
				}
				st, ok := e.vtrState(id, valuecheck.MetricElevation)
				if !ok || st.State != database.ValueTransitionFailed || st.FailedCode != valueTransitionCodeNoOriginal {
					t.Fatalf("transition %+v (exists %t), want failed no_original_file", st, ok)
				}
			} else {
				if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), valueTransitionCodeNoOriginal) {
					t.Fatalf("reset-elevation: status %d (%s), want 422 no_original_file", rec.Code, rec.Body.String())
				}
				if _, ok := e.vtrState(id, valuecheck.MetricElevation); ok || e.vtrRunningJobs() != 0 {
					t.Fatal("refused reset-elevation queued work")
				}
			}
			if got := e.jobCount(id); got != jobs {
				t.Fatalf("refused resets created jobs: %d → %d", jobs, got)
			}
			if got := e.streamsRev(id); got != rev {
				t.Fatalf("streams_rev %d → %d", rev, got)
			}
			// A queued switch-back bumps the version; a refused one does not.
			wantVersion := 1
			if tc.elevationQueued {
				wantVersion = 2
			}
			if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "dem" || r.Version != wantVersion {
				t.Fatalf("elevation decision changed: %s version %d, want dem version %d", rvtStr(r.Source), r.Version, wantVersion)
			}
			if r, _ := e.row(id, valuecheck.MetricDistance); rvtStr(r.Source) != "gps" || r.Version != 1 {
				t.Fatalf("distance decision changed: %s version %d", rvtStr(r.Source), r.Version)
			}
			if c := e.cols(id); rvtStr(c.ElevationSource) != "dem" || rvtStr(c.DistanceSource) != "computed" {
				t.Fatalf("mirrors changed: %s %s", rvtStr(c.ElevationSource), rvtStr(c.DistanceSource))
			}

			// With a known file value the distance reset needs no file.
			e.exec(`UPDATE activity_value_decisions SET file_value = $2, file_origin = 'device_session'
				WHERE activity_id = $1 AND metric = 'distance'`, id, rvtRound(total*0.5))
			rec = e.postCorrection(id, "reset-distance")
			if rec.Code != http.StatusOK {
				t.Fatalf("reset-distance with known file value: status %d (%s), want 200", rec.Code, rec.Body.String())
			}
			if c := e.cols(id); !rvtNear(c.DistanceM, rvtRound(total*0.5), 0.01) || rvtStr(c.DistanceSource) != "device" {
				t.Fatalf("after reset: distance %s mirror %s, want file device", rvtF(c.DistanceM), rvtStr(c.DistanceSource))
			}
		})
	}
}
