package handler

import (
	"encoding/xml"
	"math"
	"net/http"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// After a value decision changes the effective distance, every consumer of
// the activity agrees: device laps and splits tile the effective total,
// generated exports carry it, and the recomputed derived results equal the
// direct computation on the effective loaders. Synthetic hike with laps and
// workout splits whose device distances count half the walked path.

// vdcCheck asserts the cross-consumer invariants for the current decision.
func (e *rvtEnv) vdcCheck(id string, derives bool, what string) {
	e.t.Helper()
	e.srDrainAndCompare(id, derives, what)

	want := *e.cols(id).DistanceM
	laps, lapFields, err := e.h.DB.GetEffectiveLaps(e.ctx, id)
	if err != nil || len(laps) != 3 {
		e.t.Fatalf("%s: effective laps %d, err %v", what, len(laps), err)
	}
	splits, _, splitFields, err := e.h.DB.GetEffectiveSplits(e.ctx, id)
	if err != nil || len(splits) != 2 {
		e.t.Fatalf("%s: effective splits %d, err %v", what, len(splits), err)
	}
	var lapSum, splitSum float64
	for _, l := range laps {
		if l.TotalDistanceM != nil {
			lapSum += *l.TotalDistanceM
		}
	}
	for _, s := range splits {
		if s.TotalDistanceM != nil {
			splitSum += *s.TotalDistanceM
		}
	}
	rawLaps, err := e.h.DB.GetLaps(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	if derives {
		if math.Abs(lapSum-want) > 1e-6*want || math.Abs(splitSum-want) > 1e-6*want {
			e.t.Fatalf("%s: lap sum %v, split sum %v, activities.distance_m %v", what, lapSum, splitSum, want)
		}
		if !slices.Contains(lapFields, "distance_m") || !slices.Contains(splitFields, "distance_m") {
			e.t.Fatalf("%s: adjusted fields laps %v splits %v lack distance_m", what, lapFields, splitFields)
		}
	} else {
		if len(lapFields) != 0 || len(splitFields) != 0 {
			e.t.Fatalf("%s: file decision still adjusts laps %v / splits %v", what, lapFields, splitFields)
		}
		for i := range laps {
			if rvtF(laps[i].TotalDistanceM) != rvtF(rawLaps[i].TotalDistanceM) {
				e.t.Fatalf("%s: lap %d distance %v differs from the stored %v", what, i, rvtF(laps[i].TotalDistanceM), rvtF(rawLaps[i].TotalDistanceM))
			}
		}
	}

	// Split intervals carry the effective split speeds.
	rows, err := e.pool.Query(e.ctx, `SELECT avg_speed_ms FROM activity_intervals WHERE activity_id = $1 ORDER BY segment_num`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var ivs []*float64
	for rows.Next() {
		var v *float64
		if err := rows.Scan(&v); err != nil {
			e.t.Fatal(err)
		}
		ivs = append(ivs, v)
	}
	rows.Close()
	if len(ivs) != 2 {
		e.t.Fatalf("%s: %d split intervals, want 2", what, len(ivs))
	}
	for i, s := range splits {
		if s.AvgSpeedMS == nil || !rvtNear(ivs[i], *s.AvgSpeedMS, 1e-9) {
			e.t.Fatalf("%s: interval %d speed %s, effective split speed %s", what, i, rvtF(ivs[i]), rvtF(s.AvgSpeedMS))
		}
	}

	// Generated exports.
	var db tcxDatabase
	if err := xml.Unmarshal(e.exportReq(id, "tcx").Body.Bytes(), &db); err != nil {
		e.t.Fatalf("%s: decode TCX: %v", what, err)
	}
	lap := db.Activities.Activity.Lap
	if n := len(lap.Track.Points); n == 0 || lap.Track.Points[n-1].DistanceMeters == nil ||
		math.Abs(*lap.Track.Points[n-1].DistanceMeters-want) > 0.02 || math.Abs(lap.DistanceMeters-want) > 0.02 {
		var last *float64
		if n := len(lap.Track.Points); n > 0 {
			last = lap.Track.Points[n-1].DistanceMeters
		}
		e.t.Fatalf("%s: TCX last point %s / lap distance %v differ from activities.distance_m %v", what, rvtF(last), lap.DistanceMeters, want)
	}
	recs, sessions := decodeExportFIT(e.t, e.exportReq(id, "fit").Body.Bytes())
	if len(recs) == 0 || len(sessions) != 1 || math.Abs(recs[len(recs)-1].dist-want) > 0.02 ||
		math.Abs(float64(sessions[0].TotalDistance)/100-want) > 0.02 {
		e.t.Fatalf("%s: FIT last record / session distance differ from activities.distance_m %v", what, want)
	}
}

func TestValueDecisionConsumersAgree(t *testing.T) {
	e, _ := newVCEnv(t)
	e.srCleanupJobs()
	e.setSwitch(false)
	e.exec(`UPDATE user_enrichment_settings SET enable_stop_detection = true, enable_ascent_detection = true,
		enable_lap_detection = true, enable_lift_detection = true, enable_interval_detection = true WHERE user_id = $1`, e.userID)
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}

	_, total := rvtTrack()
	id, _ := e.activity(rvtFITDetails(t, rvtRound(total*0.5), 0.5, true))
	e.reprocess(id, "details")
	if d := e.cols(id).DistanceM; !rvtNear(d, rvtRound(total*0.5), 0.01) {
		t.Fatalf("after import: distance %v, want the device session distance %v", rvtF(d), rvtRound(total*0.5))
	}
	e.ecMakeRunner()
	e.ecShelterAt(rvtStopFrom + rvtStopS/2)
	e.ecSegment(300, 1200)
	if err := e.h.DB.EnsureActivityTrack(e.ctx, id); err != nil {
		t.Fatalf("EnsureActivityTrack: %v", err)
	}
	e.srDrain()

	rec := e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "gps"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT gps: %d %s", rec.Code, rec.Body.String())
	}
	if d := decodeValueCheck(t, rec).Distance; d.Decision == nil || d.Decision.Origin != valuecheck.OriginUser || d.EffectiveSource != valuecheck.SourceGPS {
		t.Fatalf("after PUT gps: %+v, want user gps", d)
	}
	e.vdcCheck(id, true, "user gps")

	rec = e.putDecision(id, valuecheck.MetricDistance, "", map[string]string{"source": "file"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT file: %d %s", rec.Code, rec.Body.String())
	}
	e.vdcCheck(id, false, "user file")
	if n := e.srQueued(); n != 0 {
		t.Fatalf("%d queue rows at the end", n)
	}
}
