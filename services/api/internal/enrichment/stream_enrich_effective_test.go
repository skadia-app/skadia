package enrichment

import (
	"context"
	"math"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/climbs"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Synthetic 1 Hz hike at an arbitrary synthetic origin: walking north with
// an east-west wiggle, one stop at a named shelter, a smooth climb to the
// half-way point and a descent.

const (
	seLat0      = -44.3
	seLng0      = -133.9
	seDurationS = 3600
	seStopFrom  = 1500
	seStopS     = 300
	seSpeed     = 1.3
)

var seStart = time.Date(2035, 7, 8, 8, 0, 0, 0, time.UTC)

// sePoints returns the hike. underCount: the device stores half the walked
// distance and a constant 3 m/s speed, also while standing at the shelter;
// otherwise the device values match the walk.
func sePoints(underCount bool) (pts []model.StreamPoint, walked float64, stopLat, stopLng float64) {
	north, total := 0.0, 0.0
	var prevE, prevN float64
	for s := 0; s <= seDurationS; s++ {
		moving := s < seStopFrom || s >= seStopFrom+seStopS
		if s > 0 && moving {
			north += seSpeed
		}
		east := 40 * math.Sin(north/300)
		if s > 0 {
			total += math.Hypot(east-prevE, north-prevN)
		}
		prevE, prevN = east, north
		je := 0.3 * math.Sin(float64(s)*1.7)
		jn := 0.3 * math.Cos(float64(s)*1.3)
		lat := seLat0 + (north+jn)/geo.MetersPerDegreeLat
		lng := seLng0 + (east+je)/(geo.MetersPerDegreeLat*math.Cos(seLat0*math.Pi/180))
		if s == seStopFrom {
			stopLat, stopLng = seLat0+north/geo.MetersPerDegreeLat, seLng0+east/(geo.MetersPerDegreeLat*math.Cos(seLat0*math.Pi/180))
		}
		alt := 800 + 150*(1-math.Cos(2*math.Pi*float64(s)/seDurationS))
		speed, dist := 0.0, total
		if moving {
			speed = seSpeed
		}
		if underCount {
			speed, dist = 3.0, total*0.5
		}
		pts = append(pts, model.StreamPoint{
			Time:         seStart.Add(time.Duration(s) * time.Second),
			Lat:          new(lat),
			Lng:          new(lng),
			AltitudeM:    new(alt),
			SpeedMS:      new(speed),
			DistanceM:    new(dist),
			GpsAccuracyM: new(int16(4)),
			HeartRate:    new(int16(120)),
			PowerW:       new(int16(150)),
			Cadence:      new(int16(55)),
		})
	}
	return pts, total, stopLat, stopLng
}

type seEnv struct {
	t    *testing.T
	ctx  context.Context
	db   *database.DB
	user string
}

func newSEEnv(t *testing.T) *seEnv {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	var user string
	name := "stream-effective-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, name, name+"@example.test").Scan(&user); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	e := &seEnv{t: t, ctx: ctx, db: &database.DB{Pool: pool}, user: user}
	e.exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, true)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = true`, user)
	return e
}

func (e *seEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

// shelter places a named shelter at the stop; it is removed after the test.
func (e *seEnv) shelter(lat, lng float64) {
	e.t.Helper()
	osmID := int64(990_000_000_000) + rand.Int64N(1_000_000_000)
	e.exec(`
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, geom)
		VALUES ($1, 'N', 'Synthetic Shelter', 'shelter', 'amenity', 'shelter', ST_SetSRID(ST_MakePoint($2, $3), 4326))`,
		osmID, lng, lat)
	e.t.Cleanup(func() { _, _ = e.db.Pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, osmID) })
}

// activity stores the hike with its track and applies file totals with the
// given distance; the other totals are the check's own candidates.
func (e *seEnv) activity(pts []model.StreamPoint, fileDistM float64) string {
	e.t.Helper()
	var id string
	if err := e.db.Pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format, has_gps)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit', true) RETURNING id`,
		e.user, seStart, seStart.Add(seDurationS*time.Second), seDurationS).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	if err := e.db.InsertStreams(e.ctx, id, pts); err != nil {
		e.t.Fatalf("insert streams: %v", err)
	}
	if _, err := e.db.RebuildActivityTrack(e.ctx, id); err != nil {
		e.t.Fatalf("rebuild track: %v", err)
	}
	el := float64(seDurationS)
	r := valuecheck.Check(valuecheck.CheckInput{
		Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time,
		ElapsedS: &el,
	})
	cand := func(mr valuecheck.MetricResult, src valuecheck.Source) valuecheck.Candidate {
		for _, c := range mr.Candidates {
			if c.Source == src {
				return c
			}
		}
		e.t.Fatalf("no %s candidate for %s", src, mr.Metric)
		return valuecheck.Candidate{}
	}
	elev := cand(r.Elevation, valuecheck.SourceRecording)
	mt := cand(r.MovingTime, valuecheck.SourceRecording)
	origin := model.OriginDeviceSession
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, database.TotalsOptions{File: &database.FileTotals{
		DistanceM: new(fileDistM), ElevationGainM: new(elev.Value), ElevationLossM: elev.LossValue,
		MovingTimeS: new(mt.Value), AvgSpeedMS: new(fileDistM / mt.Value), MaxSpeedMS: new(3.0),
		Origins: model.TotalsOrigins{Distance: origin, Elevation: origin, MovingTime: origin},
	}}); err != nil {
		e.t.Fatalf("apply totals: %v", err)
	}
	return id
}

func (e *seEnv) distanceDecision(id string) string {
	e.t.Helper()
	var src, origin *string
	err := e.db.Pool.QueryRow(e.ctx, `
		SELECT source, origin FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'`, id).Scan(&src, &origin)
	if err != nil {
		return "none"
	}
	if src == nil || origin == nil {
		return "none"
	}
	return *origin + "/" + *src
}

func (e *seEnv) stopCount(id string) int {
	e.t.Helper()
	var n int
	if err := e.db.Pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_stops WHERE activity_id = $1`, id).Scan(&n); err != nil {
		e.t.Fatalf("count stops: %v", err)
	}
	return n
}

type seClimb struct{ start, end float64 }

func (e *seEnv) climbs(id string) []seClimb {
	e.t.Helper()
	rows, err := e.db.Pool.Query(e.ctx, `
		SELECT start_distance_m, end_distance_m FROM activity_climbs WHERE activity_id = $1 ORDER BY climb_number`, id)
	if err != nil {
		e.t.Fatalf("load climbs: %v", err)
	}
	defer rows.Close()
	var out []seClimb
	for rows.Next() {
		var c seClimb
		if err := rows.Scan(&c.start, &c.end); err != nil {
			e.t.Fatalf("scan climb: %v", err)
		}
		out = append(out, c)
	}
	return out
}

func seClimbsOf(stream []EnrichmentStreamPoint) []seClimb {
	var out []seClimb
	points := make([]climbs.Point, len(stream))
	for i, p := range stream {
		points[i] = climbs.Point{Time: p.Time, DistanceM: p.DistanceM, AltitudeM: p.AltitudeM}
	}
	for _, c := range climbs.Detect(points, climbs.DefaultThresholds(), "") {
		out = append(out, seClimb{c.StartDistanceM, c.EndDistanceM})
	}
	return out
}

func seStopsAndClimbs() StreamEnrichmentSettings {
	return StreamEnrichmentSettings{EnableStopDetection: true, EnableAscentDetection: true}
}

// An activity with an automatic gps distance: stops and climbs come from
// the effective speed and cumulative distance, not from the device's.
func TestRunStreamEnrichment_EffectiveStream(t *testing.T) {
	e := newSEEnv(t)
	pts, walked, stopLat, stopLng := sePoints(true)
	e.shelter(stopLat, stopLng)
	id := e.activity(pts, walked*0.5)
	if d := e.distanceDecision(id); d != "auto/gps" {
		t.Fatalf("distance decision %s, want auto/gps", d)
	}

	if err := RunStreamEnrichment(e.ctx, e.db, e.user, id, seStopsAndClimbs()); err != nil {
		t.Fatalf("RunStreamEnrichment: %v", err)
	}

	raw, err := getEnrichmentStream(e.ctx, e.db, e.user, id)
	if err != nil {
		t.Fatal(err)
	}
	effPts, meta, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil || meta.Stale || len(meta.DerivedFields) == 0 {
		t.Fatalf("effective stream: meta %+v err %v", meta, err)
	}
	eff := enrichmentPointsFromStream(effPts)
	got, err := effectiveEnrichmentStream(e.ctx, e.db, id, raw)
	if err != nil || !reflect.DeepEqual(got, eff) {
		t.Fatalf("effectiveEnrichmentStream differs from the effective points (err %v)", err)
	}
	// Non-governed fields keep their scanned values.
	if p := eff[10]; p.HeartRate == nil || *p.HeartRate != 120 || p.PowerW == nil || *p.PowerW != 150 || p.Cadence == nil || *p.Cadence != 55 {
		t.Fatalf("converted point %+v", p)
	}

	// The stop exists only in the effective speed: the device claims 3 m/s
	// at the shelter, which rejects it as passing through.
	if n := e.stopCount(id); n != 1 {
		t.Fatalf("stops = %d, want 1 (effective speed)", n)
	}
	if err := enrichStreamStops(e.ctx, e.db, e.user, id, raw); err != nil {
		t.Fatal(err)
	}
	if n := e.stopCount(id); n != 0 {
		t.Fatalf("stops on the device speed = %d, want 0", n)
	}

	// Climb distances lie on the effective cumulative distance.
	climbs := e.climbs(id)
	want := seClimbsOf(eff)
	if len(climbs) == 0 || !reflect.DeepEqual(climbs, want) {
		t.Fatalf("climbs %+v, want %+v (effective)", climbs, want)
	}
	if rawClimbs := seClimbsOf(raw); reflect.DeepEqual(rawClimbs, want) {
		t.Fatalf("raw and effective climbs agree (%+v); the fixture does not tell them apart", rawClimbs)
	}
	// The first climb ends at the summit, half-way along the walk; on the
	// device distance it would end at a quarter.
	if end := climbs[0].end; end < 0.4*walked {
		t.Fatalf("first climb ends at %.0f m, want near %.0f m (effective)", end, 0.5*walked)
	}
}

// A file-only activity: the modules read the stored rows unchanged.
func TestRunStreamEnrichment_FileActivityUnchanged(t *testing.T) {
	e := newSEEnv(t)
	pts, walked, stopLat, stopLng := sePoints(false)
	e.shelter(stopLat, stopLng)
	id := e.activity(pts, walked)
	if d := e.distanceDecision(id); d != "none" {
		t.Fatalf("distance decision %s, want none", d)
	}
	raw, err := getEnrichmentStream(e.ctx, e.db, e.user, id)
	if err != nil {
		t.Fatal(err)
	}
	got, err := effectiveEnrichmentStream(e.ctx, e.db, id, raw)
	if err != nil || !reflect.DeepEqual(got, raw) {
		t.Fatalf("file activity: effective stream differs from the stored rows (err %v)", err)
	}

	if err := RunStreamEnrichment(e.ctx, e.db, e.user, id, seStopsAndClimbs()); err != nil {
		t.Fatalf("RunStreamEnrichment: %v", err)
	}
	if n := e.stopCount(id); n != 1 {
		t.Fatalf("stops = %d, want 1", n)
	}
	climbs := e.climbs(id)
	if want := seClimbsOf(raw); len(climbs) != 1 || !reflect.DeepEqual(climbs, want) {
		t.Fatalf("climbs %+v, want %+v (stored rows, one climb)", climbs, want)
	}
}

// With lift detection, the totals are re-evaluated right after it, before
// the other modules; without decision rows nothing is written.
func TestRunStreamEnrichment_LiftsReevaluateExistingOnly(t *testing.T) {
	e := newSEEnv(t)
	pts, walked, _, _ := sePoints(true)
	id := e.activity(pts, walked*0.5)
	var applied float64
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT applied_value FROM activity_value_decisions WHERE activity_id = $1 AND metric = 'distance'`, id).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	// A stale materialisation the re-evaluation repairs.
	e.exec(`UPDATE activity_value_decisions SET applied_value = applied_value + 50 WHERE activity_id = $1 AND metric = 'distance'`, id)
	e.exec(`UPDATE activities SET distance_m = 1 WHERE id = $1`, id)

	settings := seStopsAndClimbs()
	settings.EnableLiftDetection = true
	settings.ForceDisableOSMSnap = true
	if err := RunStreamEnrichment(e.ctx, e.db, e.user, id, settings); err != nil {
		t.Fatalf("RunStreamEnrichment: %v", err)
	}
	var got, dist float64
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT d.applied_value, a.distance_m FROM activity_value_decisions d JOIN activities a ON a.id = d.activity_id
		WHERE d.activity_id = $1 AND d.metric = 'distance'`, id).Scan(&got, &dist); err != nil {
		t.Fatal(err)
	}
	if math.Abs(got-applied) > 1e-6 || math.Abs(dist-applied) > 1e-6 {
		t.Fatalf("applied %.3f distance %.3f, want %.3f (re-evaluated after lifts)", got, dist, applied)
	}
	// The climbs read the repaired decision (not stale).
	if climbs := e.climbs(id); len(climbs) == 0 || climbs[0].end < 0.4*walked {
		t.Fatalf("climbs %+v, want on the effective distance", climbs)
	}

	// Without decision rows: no rows, no check cache.
	var other string
	if err := e.db.Pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format, distance_m)
		VALUES ($1, 'hiking', $2, $3, $4, 'fit', 777) RETURNING id`,
		e.user, seStart.Add(24*time.Hour), seStart.Add(24*time.Hour+seDurationS*time.Second), seDurationS).Scan(&other); err != nil {
		t.Fatal(err)
	}
	shifted := make([]model.StreamPoint, len(pts))
	for i, p := range pts {
		p.Time = p.Time.Add(24 * time.Hour)
		shifted[i] = p
	}
	if err := e.db.InsertStreams(e.ctx, other, shifted); err != nil {
		t.Fatal(err)
	}
	if err := RunStreamEnrichment(e.ctx, e.db, e.user, other, settings); err != nil {
		t.Fatalf("RunStreamEnrichment without rows: %v", err)
	}
	var rows, cache int
	var d float64
	if err := e.db.Pool.QueryRow(e.ctx, `
		SELECT (SELECT count(*) FROM activity_value_decisions WHERE activity_id = $1),
		       (SELECT count(*) FROM activity_value_check_cache WHERE activity_id = $1),
		       (SELECT distance_m FROM activities WHERE id = $1)`, other).Scan(&rows, &cache, &d); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || cache != 0 || d != 777 {
		t.Fatalf("without rows: %d rows, %d cache, distance %.1f; want nothing written", rows, cache, d)
	}
}

func (e *seEnv) stopTrack(wkt string) string {
	e.t.Helper()
	var id string
	if err := e.db.Pool.QueryRow(e.ctx, `INSERT INTO activities(user_id, sport_type, started_at)
		VALUES ($1,'hiking',$2) RETURNING id`, e.user, seStart).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO activity_tracks(activity_id,track_full,point_count)
		VALUES ($1,ST_GeomFromText($2,4326),2)`, id, wkt)
	return id
}

// At 75 degrees north, 0.0024 degrees east is only about 69 metres.
// The first pass is within the stop radius. The second is over 100 m away.
func TestStreamStopAtHighLatitude(t *testing.T) {
	e := newSEEnv(t)
	id := e.stopTrack("LINESTRING(12 74.999,12 75.001)")
	e.exec(`INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,geom)
		VALUES (9813103,'W','Zznear','pass','natural','saddle',ST_MakeEnvelope(12.0024,74.9998,12.004,75.0002,4326)),
		       (9813104,'W','Zzfar','pass','natural','saddle',ST_MakeEnvelope(12.0036,74.9998,12.005,75.0002,4326))`)
	t.Cleanup(func() { e.exec("DELETE FROM osm_pois WHERE osm_id IN (9813103,9813104)") })
	places, err := fetchPOICandidates(e.ctx, e.db, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(places) != 1 || places[0].OsmID != 9813103 || !places[0].nearby(75, 12) {
		t.Errorf("expected only the nearby pass, got %+v", places)
	}
}

// A stop may be near the edge of a building but far from its marker.
// The stop retains its measured location while the tag describes the POI.
func TestStreamStopAtBuildingEdge(t *testing.T) {
	e := newSEEnv(t)
	id := e.stopTrack("LINESTRING(31 -31,31.004 -31)")
	e.exec(`INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,geom)
		VALUES (-9813101,'R','Zzfork','gastronomy','amenity','restaurant',
		        ST_Multi(ST_MakeEnvelope(31,-31,31.004,-30.999,4326))),
		       (9813102,'N','Zzother','gastronomy','amenity','cafe',ST_Point(31.0039,-31.0004,4326))`)
	t.Cleanup(func() { e.exec("DELETE FROM osm_pois WHERE osm_id IN (-9813101,9813102)") })
	for _, tc := range []struct {
		name     string
		lat, lng float64
	}{
		{"near marker", -30.9994, 31.002},
		{"closer to the edge than to the cafe", -31.0001, 31.0039},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := make([]EnrichmentStreamPoint, 61)
			for i := range stream {
				stream[i] = EnrichmentStreamPoint{Time: seStart.Add(time.Duration(i) * 10 * time.Second), Lat: &tc.lat, Lng: &tc.lng}
			}
			if err := enrichStreamStops(t.Context(), e.db, e.user, id, stream); err != nil {
				t.Fatal(err)
			}
			var pins, stops bool
			err := e.db.Pool.QueryRow(t.Context(), `
				SELECT ST_DWithin(s.location, ST_Point($2,$3,4326),1e-10),
				       ST_DWithin(ST_Point(g.map_point_lon,g.map_point_lat,4326),ST_PointOnSurface(p.geom),1e-10)
				       AND g.lat=g.map_point_lat AND g.lng=g.map_point_lon
				FROM activity_stops s JOIN activity_geo_tags g USING(activity_id)
				JOIN osm_pois p USING(osm_id,osm_type)
				WHERE s.activity_id=$1 AND g.category='gastronomy' AND g.osm_id=-9813101`, id, tc.lng, tc.lat).Scan(&stops, &pins)
			if err != nil || !pins || !stops {
				t.Errorf("stop location %t, POI marker %t, err %v", stops, pins, err)
			}
		})
	}
}
