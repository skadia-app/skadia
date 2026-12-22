package handler

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// Cross-consumer consistency (the hike of recompute_value_totals_test.go with
// a distance channel that counts half the walked path): every consumer of
// effective stream values agrees with the effective stream the API serves.

const ecRunSport = 1 // FIT sport id "running"

func (e *rvtEnv) ecMakeRunner() {
	e.t.Helper()
	e.exec(`UPDATE activities SET sport_type = 'running', parsed_sport_type = 'running', fit_sport_id = 1 WHERE user_id = $1`, e.userID)
	e.exec(`INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, threshold_speed_mps) VALUES ($1, 1, 0, 'speed', 3.5)`, e.userID)
}

func (e *rvtEnv) ecShelterAt(second int) {
	e.t.Helper()
	pts, _ := rvtTrack()
	osmID := int64(991_000_000_000) + int64(time.Now().UnixNano()%1_000_000_000)
	e.exec(`
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, geom)
		VALUES ($1, 'N', 'Synthetic Shelter', 'shelter', 'amenity', 'shelter', ST_SetSRID(ST_MakePoint($2, $3), 4326))`,
		osmID, pts[second].lng, pts[second].lat)
	e.t.Cleanup(func() { _, _ = e.pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, osmID) })
}

func (e *rvtEnv) ecSegment(fromS, toS int) string {
	e.t.Helper()
	pts, _ := rvtTrack()
	wkt := "LINESTRING("
	for s := fromS; s <= toS; s += 60 {
		if s > fromS {
			wkt += ","
		}
		wkt += fmtLngLat(pts[s].lng, pts[s].lat)
	}
	wkt += ")"
	segID := uuid.New().String()
	e.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type) VALUES ($1, $2, 'consistency-test', 'foot', 'standard')`, segID, e.userID)
	e.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from)
		VALUES ($1, $2, 1, ST_GeomFromText($3, 4326), '2000-01-01')`, uuid.New().String(), segID, wkt)
	if err := e.h.DB.RebuildSegmentCourseEligibilityProjection(e.ctx, segID); err != nil {
		e.t.Fatalf("rebuild eligibility: %v", err)
	}
	return segID
}

func TestEffectiveConsumersAgree(t *testing.T) {
	e := newRVTEnv(t)
	e.setSwitch(true)
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}

	_, total := rvtTrack()
	id, _ := e.activity(rvtFITScaled(t, rvtRound(total*0.5), 0.5))
	if r, _ := e.row(id, "distance"); rvtStr(r.Source) != "gps" {
		t.Fatalf("distance source %s, want gps", rvtStr(r.Source))
	}
	e.ecMakeRunner()

	// Totals and the streams API.
	c := e.cols(id)
	if c.DistanceM == nil {
		t.Fatal("activity without distance")
	}
	effAPI := decodeStreams(t, e.streamsReq(e.userID, id, ""))
	if d := lastDistance(t, effAPI); !rvtNear(&d, *c.DistanceM, 0.01) {
		t.Fatalf("API last distance %v, activities.distance_m %v", d, *c.DistanceM)
	}
	effPts, meta, err := e.h.DB.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil || meta.Stale || !meta.Sources.Derives() {
		t.Fatalf("effective points: meta %+v, err %v", meta, err)
	}
	if len(effPts) != len(effAPI) {
		t.Fatalf("effective points %d, API rows %d", len(effPts), len(effAPI))
	}
	for i := range effPts {
		if !rvtNear(effAPI[i].DistanceM, *effPts[i].DistanceM, 1e-9) || !rvtNear(effAPI[i].SpeedMS, *effPts[i].SpeedMS, 1e-9) {
			t.Fatalf("row %d: API %v/%v, effective points %v/%v", i,
				rvtF(effAPI[i].DistanceM), rvtF(effAPI[i].SpeedMS), *effPts[i].DistanceM, *effPts[i].SpeedMS)
		}
	}

	// values=stored equals the stored rows.
	stored := decodeStreams(t, e.streamsReq(e.userID, id, "?values=stored"))
	rows, err := e.pool.Query(e.ctx, `
		SELECT time, speed_ms, distance_m, grade_pct FROM activity_streams WHERE activity_id = $1 ORDER BY time ASC`, id)
	if err != nil {
		t.Fatalf("load stored rows: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var ts time.Time
		var speed, dist, grade *float64
		if err := rows.Scan(&ts, &speed, &dist, &grade); err != nil {
			t.Fatalf("scan stored row: %v", err)
		}
		if n >= len(stored) {
			t.Fatalf("stored rows exceed the %d API rows", len(stored))
		}
		s := stored[n]
		if !s.Time.Equal(ts) || rvtF(s.SpeedMS) != rvtF(speed) || rvtF(s.DistanceM) != rvtF(dist) || rvtF(s.GradePct) != rvtF(grade) {
			t.Fatalf("row %d: values=stored %v/%v/%v, table %v/%v/%v", n,
				rvtF(s.SpeedMS), rvtF(s.DistanceM), rvtF(s.GradePct), rvtF(speed), rvtF(dist), rvtF(grade))
		}
		n++
	}
	if rows.Err() != nil || n != len(stored) {
		t.Fatalf("stored rows %d, API rows %d, err %v", n, len(stored), rows.Err())
	}
	if d := lastDistance(t, stored); d >= 0.75**c.DistanceM {
		t.Fatalf("stored last distance %v is not far below the effective %v; the fixture does not tell them apart", d, *c.DistanceM)
	}

	// Best efforts.
	if err := e.h.recomputeBestEffortsAndRunningForm(e.ctx, e.userID, id, "running", true, false); err != nil {
		t.Fatalf("recompute best efforts: %v", err)
	}
	group := bestefforts.DetermineSportGroup("running", "", false, false, false)
	checked := 0
	for _, cat := range bestefforts.CategoriesFor(group) {
		if cat.DistanceM <= 0 {
			continue
		}
		want := bestefforts.ComputeDistanceBestEffort(effPts, cat)
		var got *int
		err := e.pool.QueryRow(e.ctx, `SELECT elapsed_time_s FROM best_efforts WHERE activity_id = $1 AND category = $2 AND sport_group = $3`,
			id, cat.Key, group).Scan(&got)
		if want == nil {
			if err == nil {
				t.Fatalf("best effort %s stored but not reachable on the effective stream", cat.Key)
			}
			continue
		}
		if err != nil || got == nil || *got != want.ElapsedTimeS {
			t.Fatalf("best effort %s: stored %v (err %v), effective stream gives %d", cat.Key, got, err, want.ElapsedTimeS)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no distance best effort was compared")
	}

	// Segment effort average speed.
	segID := e.ecSegment(300, 1200)
	if err := e.h.DB.EnsureActivityTrack(e.ctx, id); err != nil {
		t.Fatalf("EnsureActivityTrack: %v", err)
	}
	if err := MatchActivitySegments(e.ctx, e.h.DB, id, e.userID, "running", "", nil, rvtStart); err != nil {
		t.Fatalf("match segments: %v", err)
	}
	var avg *float64
	var effStart time.Time
	var elapsed float64
	if err := e.pool.QueryRow(e.ctx, `
		SELECT avg_speed_ms, started_at, elapsed_time_s FROM segment_efforts
		WHERE segment_id = $1 AND activity_id = $2 AND superseded_at IS NULL`, segID, id).Scan(&avg, &effStart, &elapsed); err != nil {
		t.Fatalf("read segment effort: %v", err)
	}
	var sum float64
	var cnt int
	end := effStart.Add(time.Duration(elapsed * float64(time.Second)))
	for _, p := range effPts {
		if p.SpeedMS != nil && !p.Time.Before(effStart) && !p.Time.After(end) {
			sum += *p.SpeedMS
			cnt++
		}
	}
	if avg == nil || cnt == 0 || math.Abs(*avg-sum/float64(cnt)) > 0.05 {
		t.Fatalf("segment effort avg speed %v, mean effective speed %v over %d points", rvtF(avg), sum/math.Max(float64(cnt), 1), cnt)
	}

	// Stops and climbs.
	e.ecShelterAt(rvtStopFrom + rvtStopS/2)
	if err := enrichment.RunStreamEnrichment(e.ctx, e.h.DB, e.userID, id,
		enrichment.StreamEnrichmentSettings{EnableStopDetection: true, EnableAscentDetection: true}); err != nil {
		t.Fatalf("RunStreamEnrichment: %v", err)
	}
	var stops int
	var stopFrom, stopTo time.Time
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*), COALESCE(min(started_at), 'epoch'), COALESCE(max(ended_at), 'epoch') FROM activity_stops WHERE activity_id = $1`, id).
		Scan(&stops, &stopFrom, &stopTo); err != nil || stops != 1 {
		t.Fatalf("stops = %d (err %v), want 1", stops, err)
	}
	// The stop covers the standstill of the hike, where the effective speed
	// is near zero on average.
	standFrom := rvtStart.Add(rvtStopFrom * time.Second)
	standTo := standFrom.Add(rvtStopS * time.Second)
	if stopFrom.After(standFrom) || stopTo.Before(standTo) {
		t.Fatalf("stop %v..%v does not cover the standstill %v..%v", stopFrom, stopTo, standFrom, standTo)
	}
	var speedSum float64
	var speedN int
	for _, p := range effPts {
		if p.SpeedMS != nil && !p.Time.Before(stopFrom) && !p.Time.After(stopTo) {
			speedSum += *p.SpeedMS
			speedN++
		}
	}
	if speedN == 0 || speedSum/float64(speedN) > 0.5 {
		t.Fatalf("mean effective speed in the stop = %.2f over %d points, want near zero", speedSum/math.Max(float64(speedN), 1), speedN)
	}
	effDist := map[float64]bool{}
	storedDist := map[float64]bool{}
	for _, p := range effPts {
		effDist[*p.DistanceM] = true
	}
	storedPts, err := e.h.DB.GetStreamPoints(e.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range storedPts {
		if p.DistanceM != nil {
			storedDist[*p.DistanceM] = true
		}
	}
	crows, err := e.pool.Query(e.ctx, `SELECT start_distance_m, end_distance_m FROM activity_climbs WHERE activity_id = $1`, id)
	if err != nil {
		t.Fatalf("load climbs: %v", err)
	}
	defer crows.Close()
	climbs := 0
	for crows.Next() {
		var s, en float64
		if err := crows.Scan(&s, &en); err != nil {
			t.Fatal(err)
		}
		climbs++
		for _, d := range []float64{s, en} {
			if !effDist[d] {
				t.Fatalf("climb distance %v is not on the effective stream", d)
			}
			if d > 0 && storedDist[d] {
				t.Fatalf("climb distance %v is on the stored rows too; the fixture does not tell them apart", d)
			}
		}
	}
	if climbs == 0 {
		t.Fatal("no climb detected")
	}

	// Training load.
	moving := 0
	if err := e.pool.QueryRow(e.ctx, `SELECT COALESCE(moving_time_s, 0) FROM activities WHERE id = $1`, id).Scan(&moving); err != nil || moving == 0 {
		t.Fatalf("moving time %d, err %v", moving, err)
	}
	if err := e.h.PMC.ComputeActivityTSS(e.ctx, e.userID, id, ecRunSport, 0, moving, nil, nil, c.DistanceM, rvtStart); err != nil {
		t.Fatalf("ComputeActivityTSS: %v", err)
	}
	th, err := pmc.EffectiveThresholds(e.ctx, e.h.DB, e.userID, ecRunSport, 0, rvtStart)
	if err != nil {
		t.Fatal(err)
	}
	dedup := pmc.DeduplicateStreamsByTimestamp(effPts)
	power, _ := pmc.ExtractPowerStream(effPts, ecRunSport, moving)
	wantTSS := pmc.ComputeTSS(ecRunSport, 0, moving, nil, nil, c.DistanceM,
		power, pmc.ExtractHRStream(dedup),
		pmc.ExtractSpeedStream(dedup), pmc.ExtractGradeStream(dedup), pmc.ExtractGAPStream(dedup), th)
	var gotTSS, gotNGP *float64
	if err := e.pool.QueryRow(e.ctx, `SELECT computed_tss, computed_ngp_mps FROM activities WHERE id = $1`, id).Scan(&gotTSS, &gotNGP); err != nil {
		t.Fatal(err)
	}
	if wantTSS.ComputedTSS == nil || gotTSS == nil || math.Abs(*gotTSS-*wantTSS.ComputedTSS) > 1e-6 {
		t.Fatalf("computed_tss %v, effective stream gives %v", rvtF(gotTSS), rvtF(wantTSS.ComputedTSS))
	}
	if wantTSS.ComputedNGPMps == nil || gotNGP == nil || math.Abs(*gotNGP-*wantTSS.ComputedNGPMps) > 1e-6 {
		t.Fatalf("computed_ngp_mps %v, effective stream gives %v", rvtF(gotNGP), rvtF(wantTSS.ComputedNGPMps))
	}
}
