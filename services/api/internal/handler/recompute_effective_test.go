package handler

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Stream writers and lift detection re-evaluate the totals of an activity
// with decision rows. Each case loads the hike with an automatic gps
// distance, makes the stored decision stale (applied value and column
// off), runs one path and expects the decision to match the current
// stream again.

// staleAutoGPS loads the hike with an under-counted file distance and
// returns the applied gps value after making the stored state stale.
func (e *rvtEnv) staleAutoGPS() (id string, applied float64) {
	e.t.Helper()
	e.setSwitch(true)
	_, total := rvtTrack()
	id, _ = e.activity(rvtFIT(e.t, rvtRound(total*0.5)))
	r, ok := e.row(id, valuecheck.MetricDistance)
	if !ok || rvtStr(r.Source) != "gps" || rvtStr(r.Origin) != "auto" || r.Applied == nil {
		e.t.Fatalf("after load: decision %s/%s, want auto gps", rvtStr(r.Source), rvtStr(r.Origin))
	}
	e.makeStale(id)
	return id, *r.Applied
}

func (e *rvtEnv) makeStale(id string) {
	e.t.Helper()
	e.exec(`UPDATE activity_value_decisions SET applied_value = applied_value + 50 WHERE activity_id = $1 AND metric = 'distance'`, id)
	e.exec(`UPDATE activities SET distance_m = 1 WHERE id = $1`, id)
}

// assertReevaluated: the decision and the column carry the gps value of
// the current stream again.
func (e *rvtEnv) assertReevaluated(id string, applied float64, what string) {
	e.t.Helper()
	r, _ := e.row(id, valuecheck.MetricDistance)
	c := e.cols(id)
	if rvtStr(r.Source) != "gps" || !rvtNear(r.Applied, applied, 1e-6) || !rvtNear(c.DistanceM, applied, 1e-6) {
		e.t.Fatalf("%s: decision %s applied %s distance %s, want gps %.3f", what, rvtStr(r.Source), rvtF(r.Applied), rvtF(c.DistanceM), applied)
	}
}

func (e *rvtEnv) assertStillStale(id string, what string) {
	e.t.Helper()
	if c := e.cols(id); !rvtNear(c.DistanceM, 1, 1e-9) {
		e.t.Fatalf("%s: distance %s, want the stale column untouched", what, rvtF(c.DistanceM))
	}
}

func TestReprocessEffective_LiftsScopeReevaluates(t *testing.T) {
	e := newRVTEnv(t)
	id, applied := e.staleAutoGPS()

	// A stream scope without lift detection does not re-evaluate.
	e.reprocess(id, "ascents")
	e.assertStillStale(id, "ascents scope")

	e.reprocess(id, "lifts")
	e.assertReevaluated(id, applied, "lifts scope")
}

func TestReprocessEffective_SpeedSmoothingReevaluates(t *testing.T) {
	e := newRVTEnv(t)
	id, applied := e.staleAutoGPS()
	var revBefore int64
	if err := e.pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, id).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}

	e.reprocess(id, "speed_smooth")
	var revAfter int64
	if err := e.pool.QueryRow(e.ctx, `SELECT streams_rev FROM activities WHERE id = $1`, id).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if revAfter == revBefore {
		t.Fatal("speed smoothing did not rewrite the stream")
	}
	e.assertReevaluated(id, applied, "speed smoothing")
}

func TestStreamDedupApply_Reevaluates(t *testing.T) {
	e := newRVTEnv(t)
	id, applied := e.staleAutoGPS()
	// Without lift detection the derived recompute does not re-evaluate;
	// only the dedup path itself does.
	e.exec(`UPDATE user_enrichment_settings SET enable_lift_detection = false WHERE user_id = $1`, e.userID)
	// An exact duplicate row the dedup removes.
	e.exec(`
		INSERT INTO activity_streams SELECT * FROM activity_streams
		WHERE activity_id = $1 AND time = $2`, id, rvtStart.Add(600*time.Second))

	cand := database.StreamDedupCandidate{ActivityID: id, UserID: e.userID, SportType: "hiking", HasGPS: true}
	var report StreamDedupReport
	rewritten, ok := e.h.applyStreamDedupActivity(e.ctx, "synthetic-job", cand, activityutil.ConflictSkip, &report, nil)
	if !rewritten || !ok {
		t.Fatalf("dedup apply: rewritten %v ok %v report %+v", rewritten, ok, report)
	}
	e.assertReevaluated(id, applied, "dedup apply")
}
