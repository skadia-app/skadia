package handler

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Every consumer of an activity agrees after the elevation source changes
// between the recorded altitude and the elevation model: the totals, the
// effective stream, device laps, derived results, the detail and the
// generated exports. Synthetic hike of recompute_value_totals_test.go with
// barometric altitude, three device laps and one GPS dropout, over one
// synthetic tile whose surface rises and falls more gently than the
// recorded altitude (model gain ≠ device gain).

const (
	dcsDropFrom = 2400 // first second of the GPS dropout
	dcsDropS    = 60   // seconds without a position
	dcsLaps     = 3
)

// dcsRecordedAtNorth approximates the recorded altitude of the hike at
// north metres from its start (rvtTrack walks north at 1.3 m/s with one
// stop).
func dcsRecordedAtNorth(north float64) float64 {
	const speed = 1.3
	north = max(0, min(north, speed*(rvtDurationS-rvtStopS)))
	s := north / speed
	if s >= rvtStopFrom {
		s += rvtStopS
	}
	return 800 + 150*(1-math.Cos(2*math.Pi*s/rvtDurationS))
}

// dcsTile inserts a tile over the hike, 60 columns of 0.001° and 600 rows
// of 0.0001° (about 11 m), whose rows carry 820 + 0.85 × (recorded
// altitude − 800) at their centre: within the rewrite's 50 m deviation
// limit everywhere, with about 255 m of climb instead of the device's
// 300 m. It returns a function that removes it.
func dcsTile(t *testing.T, e *rvtEnv) func() {
	t.Helper()
	const cols, rows = 60, 600
	vals := make([][]float64, rows)
	for y := range rows {
		north := (0.05 - (float64(y)+0.5)*0.0001) * geo.MetersPerDegreeLat
		v := 820 + 0.85*(dcsRecordedAtNorth(north)-800)
		vals[y] = make([]float64, cols)
		for x := range cols {
			vals[y][x] = v
		}
	}
	var rid int
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO dem.raster_tiles (source, resolution_m, rast)
		VALUES ($1, 1, ST_SetValues(ST_AddBand(
			ST_MakeEmptyRaster(60, 600, $2::float8, $3::float8, 0.001, -0.0001, 0, 0, 4326),
			'32BF'::text, 0::float8, NULL), 1, 1, 1, $4::float8[][]))
		RETURNING rid`,
		"lidar_dcs_"+uuid.NewString()[:8], rvtLng0-0.01, rvtLat0+0.05, vals).Scan(&rid); err != nil {
		t.Fatalf("insert sloped raster tile: %v", err)
	}
	removed := false
	remove := func() {
		if !removed {
			removed = true
			_, _ = e.pool.Exec(context.Background(), `DELETE FROM dem.raster_tiles WHERE rid = $1`, rid)
		}
	}
	t.Cleanup(remove)
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	return remove
}

// dcsFIT encodes the hike with its session distance, device vertical
// speeds, three tiling laps of 100 m ascent each and no position during
// the dropout.
func dcsFIT(t *testing.T) []byte {
	t.Helper()
	pts, total := rvtTrack()
	fileID := mesgdef.NewFileId(nil)
	fileID.Type = typedef.FileActivity
	fileID.Manufacturer = typedef.ManufacturerDevelopment
	fileID.TimeCreated = rvtStart
	msgs := []proto.Message{fileID.ToMesg(nil)}
	for i, p := range pts {
		rec := mesgdef.NewRecord(nil)
		rec.Timestamp = p.t
		if i < dcsDropFrom || i >= dcsDropFrom+dcsDropS {
			rec.SetPositionLatDegrees(p.lat)
			rec.SetPositionLongDegrees(p.lng)
		}
		rec.SetEnhancedAltitudeScaled(p.alt)
		rec.SetDistanceScaled(p.dist)
		rec.SetEnhancedSpeedScaled(p.speed)
		vs := 150 * 2 * math.Pi / rvtDurationS * math.Sin(2*math.Pi*float64(i)/rvtDurationS)
		rec.VerticalSpeed = int16(math.Round(vs * 1000))
		rec.GpsAccuracy = 4
		msgs = append(msgs, rec.ToMesg(nil))
	}
	const lapS = rvtDurationS / dcsLaps
	for i := range dcsLaps {
		a, b := pts[i*lapS], pts[(i+1)*lapS]
		l := mesgdef.NewLap(nil)
		l.SetMessageIndex(typedef.MessageIndex(i))
		l.StartTime = a.t
		l.Timestamp = b.t
		l.SetTotalElapsedTimeScaled(lapS)
		l.SetTotalTimerTimeScaled(lapS)
		l.SetTotalDistanceScaled(b.dist - a.dist)
		l.SetEnhancedAvgSpeedScaled((b.dist - a.dist) / lapS)
		l.SetTotalAscent(100)
		l.SetTotalDescent(100)
		msgs = append(msgs, l.ToMesg(nil))
	}
	s := mesgdef.NewSession(nil)
	s.StartTime = rvtStart
	s.Timestamp = rvtStart.Add(rvtDurationS * time.Second)
	s.Sport = typedef.SportHiking
	s.SetTotalElapsedTimeScaled(rvtDurationS)
	s.SetTotalTimerTimeScaled(rvtDurationS - rvtStopS)
	s.SetTotalDistanceScaled(rvtRound(total))
	s.SetTotalAscent(300)
	s.SetTotalDescent(300)
	msgs = append(msgs, s.ToMesg(nil))
	buf := new(bytes.Buffer)
	if err := encoder.New(buf).Encode(&proto.FIT{Messages: msgs}); err != nil {
		t.Fatalf("encode synthetic FIT: %v", err)
	}
	return buf.Bytes()
}

// dcsSetup prepares the user (no automatic decisions, derived results with
// training load, a shelter at the stop, with segment a segment over the
// first part) and imports the hike with its derived results; it returns
// the activity id.
func (e *rvtEnv) dcsSetup(segment bool) string {
	e.t.Helper()
	e.srCleanupJobs()
	e.setSwitch(false)
	e.exec(`UPDATE user_enrichment_settings SET enable_stop_detection = true, enable_ascent_detection = true,
		enable_lap_detection = true WHERE user_id = $1`, e.userID)
	e.h.PMC = &pmc.Service{DB: e.h.DB}
	e.h.BestEfforts = &bestefforts.Service{Store: e.h.DB}
	id, _ := e.activity(dcsFIT(e.t))
	e.reprocess(id, "details")
	if laps, err := e.h.DB.GetLaps(e.ctx, id); err != nil || len(laps) != dcsLaps {
		e.t.Fatalf("fixture: %d device laps (%v), want %d", len(laps), err, dcsLaps)
	}
	e.ecMakeRunner()
	e.ecShelterAt(rvtStopFrom + rvtStopS/2)
	if segment {
		e.ecSegment(300, 1200)
	}
	if err := e.h.DB.EnsureActivityTrack(e.ctx, id); err != nil {
		e.t.Fatalf("EnsureActivityTrack: %v", err)
	}
	e.srDrain()
	e.srDirect(id)
	if n := e.srCount(`SELECT count(*) FROM activity_events WHERE activity_id = $1`, id); n != 0 {
		e.t.Fatalf("fixture: %d events (the direct computations below assume no timer pauses)", n)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NULL AND altitude_m IS NOT NULL`, id); n != dcsDropS {
		e.t.Fatalf("fixture: %d rows without a position but with altitude, want %d", n, dcsDropS)
	}
	return id
}

// dcsInput loads the stored stream as the effective loaders read it: the
// activity window, in loader order, without timer pauses (none stored).
func (e *rvtEnv) dcsInput(id string) valuecheck.Input {
	e.t.Helper()
	var in valuecheck.Input
	var end *time.Time
	if err := e.pool.QueryRow(e.ctx, `SELECT started_at, ended_at FROM activities WHERE id = $1`, id).Scan(&in.Start, &end); err != nil {
		e.t.Fatalf("load window: %v", err)
	}
	if end != nil {
		in.End = *end
	}
	rows, err := e.pool.Query(e.ctx, `
		SELECT time, lat, lng, speed_ms, altitude_m, distance_m, gps_accuracy_m FROM activity_streams
		WHERE activity_id = $1 AND time >= $2 AND ($3::timestamptz IS NULL OR time <= $3)
		ORDER BY time ASC, distance_m ASC NULLS LAST`, id, in.Start, end)
	if err != nil {
		e.t.Fatalf("load stream: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p model.StreamPoint
		if err := rows.Scan(&p.Time, &p.Lat, &p.Lng, &p.SpeedMS, &p.AltitudeM, &p.DistanceM, &p.GpsAccuracyM); err != nil {
			e.t.Fatalf("scan stream: %v", err)
		}
		in.Points = append(in.Points, p)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("load stream: %v", err)
	}
	return in
}

func dcsFloat(p *float64) string {
	if p == nil {
		return "<nil>"
	}
	return strconv.FormatFloat(*p, 'g', -1, 64)
}

func dcsInt(p *int) string {
	if p == nil {
		return "<nil>"
	}
	return strconv.Itoa(*p)
}

// dcsState is every value a consumer reads, as strings, comparable across
// activities of the same file.
type dcsState struct {
	Rows       []string // stored time, position, altitude, device vertical speed
	Effective  []string // effective grade and vertical speed per point
	Laps       []string // effective lap distance, ascent, descent, adjusted fields
	Totals     string   // elevation gain, loss and mirror
	GradeStats string   // session grade statistics of the detail
	Climbs     []string
	Stops      []string
	TSS        []string
	GPX        []string // trackpoint time and elevation
}

func (e *rvtEnv) dcsState(id string) dcsState {
	e.t.Helper()
	var s dcsState
	s.Rows = e.srRows(`SELECT time, lat, lng, altitude_m, vertical_speed_ms FROM activity_streams
		WHERE activity_id = $1 ORDER BY time`, id)
	streams, _, err := e.h.DB.GetEffectiveStreams(e.ctx, id)
	if err != nil {
		e.t.Fatalf("effective streams: %v", err)
	}
	for _, p := range streams {
		s.Effective = append(s.Effective, dcsFloat(p.GradePct)+"|"+dcsFloat(p.VerticalSpeedMs))
	}
	laps, fields, err := e.h.DB.GetEffectiveLaps(e.ctx, id)
	if err != nil {
		e.t.Fatalf("effective laps: %v", err)
	}
	for _, l := range laps {
		s.Laps = append(s.Laps, fmt.Sprintf("%s|%s|%s", dcsFloat(l.TotalDistanceM), dcsInt(l.TotalAscentM), dcsInt(l.TotalDescentM)))
	}
	s.Laps = append(s.Laps, fmt.Sprint(fields))
	c := e.cols(id)
	s.Totals = dcsFloat(c.GainM) + "|" + dcsFloat(c.LossM) + "|" + rvtStr(c.ElevationSource)
	d := e.detailGrades(id)
	s.GradeStats = dcsFloat(d.AvgGradePct) + "|" + dcsFloat(d.MaxPosGradePct)
	s.Climbs = e.srRows(`SELECT climb_number, start_distance_m, end_distance_m, elevation_gain_m, avg_gradient_pct, max_gradient_pct
		FROM activity_climbs WHERE activity_id = $1 ORDER BY climb_number`, id)
	s.Stops = e.srRows(`SELECT started_at, ended_at FROM activity_stops WHERE activity_id = $1 ORDER BY 1`, id)
	s.TSS = e.srRows(`SELECT computed_tss, tss_method FROM activities WHERE id = $1`, id)
	var g gpxRoot
	if err := xml.Unmarshal(e.exportReq(id, "gpx").Body.Bytes(), &g); err != nil {
		e.t.Fatalf("decode GPX: %v", err)
	}
	for _, p := range g.Trk.Seg.Points {
		ele := "<nil>"
		if p.Ele != nil {
			ele = *p.Ele
		}
		s.GPX = append(s.GPX, p.Time+"|"+ele)
	}
	return s
}

// dcsSame fails unless two states are equal field by field.
func dcsSame(t *testing.T, what string, got, want dcsState) {
	t.Helper()
	cmp := func(name string, g, w []string) {
		t.Helper()
		if len(g) != len(w) {
			t.Fatalf("%s: %s has %d entries, want %d", what, name, len(g), len(w))
		}
		for i := range g {
			if g[i] != w[i] {
				t.Fatalf("%s: %s[%d] = %s, want %s", what, name, i, g[i], w[i])
			}
		}
	}
	cmp("stored rows", got.Rows, want.Rows)
	cmp("effective stream", got.Effective, want.Effective)
	cmp("laps", got.Laps, want.Laps)
	cmp("totals", []string{got.Totals}, []string{want.Totals})
	cmp("grade statistics", []string{got.GradeStats}, []string{want.GradeStats})
	cmp("climbs", got.Climbs, want.Climbs)
	cmp("stops", got.Stops, want.Stops)
	cmp("training load", got.TSS, want.TSS)
	cmp("GPX", got.GPX, want.GPX)
}

// dcsModelAltitude fails unless every row with a position stores the
// tile's value at that position and every row without one stores no
// altitude (a recorded altitude there would mix with model altitude).
func (e *rvtEnv) dcsModelAltitude(id, what string) {
	e.t.Helper()
	if n := e.srCount(`
		SELECT count(*) FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL
		  AND altitude_m IS DISTINCT FROM dem.get_elevation(ST_SetSRID(ST_MakePoint(lng, lat), 4326))`, id); n != 0 {
		e.t.Fatalf("%s: %d rows with a position do not store the model's altitude", what, n)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NULL AND altitude_m IS NOT NULL`, id); n != 0 {
		e.t.Fatalf("%s: %d rows without a position keep an altitude", what, n)
	}
	if n := e.srCount(`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND lat IS NULL`, id); n != dcsDropS {
		e.t.Fatalf("%s: %d rows without a position, want %d", what, n, dcsDropS)
	}
}

// dcsDEMDecision fails unless the elevation decision is the user's dem
// without the fallback and the totals are the dem candidate over the
// stored altitude; it returns the gain.
func (e *rvtEnv) dcsDEMDecision(id, what string) float64 {
	e.t.Helper()
	r, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(r.Source) != "dem" || rvtStr(r.Origin) != "user" || rvtStr(r.Reason) == "dem_unavailable" {
		e.t.Fatalf("%s: decision %s/%s reason %s, want user dem", what, rvtStr(r.Source), rvtStr(r.Origin), rvtStr(r.Reason))
	}
	c := e.cols(id)
	if r.Applied == nil || r.AppliedLoss == nil || !rvtNear(c.GainM, *r.Applied, 1e-9) || !rvtNear(c.LossM, *r.AppliedLoss, 1e-9) ||
		rvtStr(c.ElevationSource) != "dem" {
		e.t.Fatalf("%s: gain %s loss %s mirror %s, want the applied %s/%s dem", what,
			rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource), rvtF(r.Applied), rvtF(r.AppliedLoss))
	}
	er := valuecheck.DeriveElevation(e.dcsInput(id), true)
	if !er.Available || !rvtNear(c.GainM, er.GainM, 1e-6) || !rvtNear(c.LossM, er.LossM, 1e-6) {
		e.t.Fatalf("%s: gain %s loss %s, want the dem candidate over the stored altitude %.3f/%.3f",
			what, rvtF(c.GainM), rvtF(c.LossM), er.GainM, er.LossM)
	}
	if rvtNear(c.GainM, 300, 10) {
		e.t.Fatalf("%s: dem gain %s is the device gain (the tile is not sloped as intended)", what, rvtF(c.GainM))
	}
	return *c.GainM
}

// dcsFileTotals fails unless the effective elevation is the file value
// with the device mirror.
func (e *rvtEnv) dcsFileTotals(id, what string) {
	e.t.Helper()
	c := e.cols(id)
	if !rvtNear(c.GainM, 300, 1e-6) || !rvtNear(c.LossM, 300, 1e-6) || rvtStr(c.ElevationSource) != "device" {
		e.t.Fatalf("%s: gain %s loss %s mirror %s, want the file 300/300 device", what, rvtF(c.GainM), rvtF(c.LossM), rvtStr(c.ElevationSource))
	}
}

// dcsConsumersOnModel checks the consumers that read model altitude
// directly against the pure derivations over the stored stream.
func (e *rvtEnv) dcsConsumersOnModel(id string, gain float64, file dcsState) {
	e.t.Helper()
	in := e.dcsInput(id)

	// Per-point grade: the grade rule over the model altitude and the
	// device distance (the distance stays the file value); no device
	// vertical speed.
	streams, meta, err := e.h.DB.GetEffectiveStreams(e.ctx, id)
	if err != nil || !meta.Sources.ElevationDEM || !slices.Contains(meta.DerivedFields, "grade_pct") ||
		!slices.Contains(meta.DerivedFields, "vertical_speed_ms") {
		e.t.Fatalf("effective streams: meta %+v, err %v; want elevation model sources", meta, err)
	}
	want := valuecheck.DeriveEffective(in, valuecheck.EffectiveOptions{
		Distance: valuecheck.SourceFile, AltitudeIsDEM: true, DeriveGrade: true,
	})
	if len(streams) != len(in.Points) || len(want.GradePct) != len(in.Points) {
		e.t.Fatalf("effective streams %d points, grades %d, stored %d", len(streams), len(want.GradePct), len(in.Points))
	}
	graded := 0
	for i, p := range streams {
		if !p.Time.Equal(in.Points[i].Time) || dcsFloat(p.GradePct) != dcsFloat(want.GradePct[i]) {
			e.t.Fatalf("point %d (%s): grade %s, want %s over the model altitude",
				i, p.Time.Format(time.RFC3339), dcsFloat(p.GradePct), dcsFloat(want.GradePct[i]))
		}
		if p.VerticalSpeedMs != nil {
			e.t.Fatalf("point %d: device vertical speed %v served over model altitude", i, *p.VerticalSpeedMs)
		}
		if p.GradePct != nil {
			graded++
		}
	}
	if graded < len(streams)/2 {
		e.t.Fatalf("only %d of %d points have a grade", graded, len(streams))
	}
	if slices.Equal(e.dcsState(id).Effective, file.Effective) {
		e.t.Fatal("the effective grade over model altitude equals the one of the file state")
	}
	if n := e.srCount(`SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND vertical_speed_ms IS NOT NULL`, id); n == 0 {
		e.t.Fatal("fixture: no stored device vertical speed to drop")
	}

	// Device laps: ascent and descent are the range totals of the model
	// altitude, and the laps that tile the activity sum to its gain.
	raw, err := e.h.DB.GetLaps(e.ctx, id)
	if err != nil || len(raw) != dcsLaps {
		e.t.Fatalf("laps %d, err %v", len(raw), err)
	}
	ranges := make([]valuecheck.TimeRange, len(raw))
	for i, l := range raw {
		if l.StartTime == nil || l.EndTime == nil {
			e.t.Fatalf("lap %d without a range", i)
		}
		ranges[i] = valuecheck.TimeRange{Start: *l.StartTime, End: *l.EndTime}
	}
	totals := valuecheck.RangeTotals(in, valuecheck.RangeOptions{Elevation: true, AltitudeIsDEM: true}, ranges)
	laps, fields, err := e.h.DB.GetEffectiveLaps(e.ctx, id)
	if err != nil || !slices.Contains(fields, "total_ascent_m") || !slices.Contains(fields, "total_descent_m") {
		e.t.Fatalf("effective laps: fields %v, err %v; want ascent and descent adjusted", fields, err)
	}
	sum := 0
	for i, l := range laps {
		tg, tl := totals[i].GainM, totals[i].LossM
		if tg == nil || tl == nil || l.TotalAscentM == nil || l.TotalDescentM == nil ||
			*l.TotalAscentM != int(math.Round(*tg)) || *l.TotalDescentM != int(math.Round(*tl)) {
			e.t.Fatalf("lap %d: ascent %s descent %s, want the range totals %s/%s",
				i, dcsInt(l.TotalAscentM), dcsInt(l.TotalDescentM), dcsFloat(tg), dcsFloat(tl))
		}
		sum += *l.TotalAscentM
	}
	if math.Abs(float64(sum)-gain) > float64(dcsLaps)/2 {
		e.t.Fatalf("lap ascents sum to %d, activity gain %.3f", sum, gain)
	}

	// Detail: the session grade statistics of the effective grade.
	srcs, err := database.LoadEffectiveStreamSources(e.ctx, e.h.DB.Pool, []string{id})
	if err != nil {
		e.t.Fatal(err)
	}
	stats, err := e.h.DB.EffectiveSessionGradeStats(e.ctx, srcs[id])
	if err != nil || stats == nil {
		e.t.Fatalf("grade statistics %+v, %v", stats, err)
	}
	if d := e.detailGrades(id); !floatPtrEq(d.AvgGradePct, stats.AvgGradePct) || !floatPtrEq(d.MaxPosGradePct, stats.MaxPosGradePct) {
		e.t.Fatalf("detail grade statistics %s/%s, want the effective %s/%s",
			dcsFloat(d.AvgGradePct), dcsFloat(d.MaxPosGradePct), dcsFloat(stats.AvgGradePct), dcsFloat(stats.MaxPosGradePct))
	}

	// Generated GPX: every trackpoint carries the stored model altitude.
	alt := map[string]string{}
	for _, p := range in.Points {
		if p.Lat != nil && p.AltitudeM != nil {
			alt[p.Time.Format(time.RFC3339)] = strconv.FormatFloat(*p.AltitudeM, 'f', 1, 64)
		}
	}
	var g gpxRoot
	if err := xml.Unmarshal(e.exportReq(id, "gpx").Body.Bytes(), &g); err != nil {
		e.t.Fatalf("decode GPX: %v", err)
	}
	if len(g.Trk.Seg.Points) != len(alt) {
		e.t.Fatalf("GPX has %d trackpoints, want %d", len(g.Trk.Seg.Points), len(alt))
	}
	for _, p := range g.Trk.Seg.Points {
		if p.Ele == nil || *p.Ele != alt[p.Time] {
			e.t.Fatalf("GPX trackpoint %s: ele %v, want the model altitude %s", p.Time, p.Ele, alt[p.Time])
		}
	}

	// Climbs follow the model altitude.
	if slices.Equal(e.dcsState(id).Climbs, file.Climbs) {
		e.t.Fatal("climbs over model altitude equal those of the file state")
	}
}

// dcsQueuesEmpty fails unless no transition, derived recompute or job of
// the user is left.
func (e *rvtEnv) dcsQueuesEmpty(what string) {
	e.t.Helper()
	if n := e.srCount(`SELECT count(*) FROM activity_value_transitions WHERE user_id = $1`, e.userID); n != 0 {
		e.t.Fatalf("%s: %d transitions left", what, n)
	}
	if n := e.srQueued(); n != 0 {
		e.t.Fatalf("%s: %d derived recompute rows left", what, n)
	}
	if n := e.srCount(`SELECT count(*) FROM background_jobs WHERE user_id = $1 AND status = 'running'`, e.userID); n != 0 {
		e.t.Fatalf("%s: %d running jobs left", what, n)
	}
}

// Apply the elevation model through the API, then switch back to the file
// value: with the model every consumer reads model altitude; after the
// switch-back every value equals a fresh import of the same file.
func TestDEMConsistency_ApplyAndSwitchBack(t *testing.T) {
	// The fresh import of the same file, for another user.
	fresh, _ := newVCEnv(t)
	freshID := fresh.dcsSetup(false)
	want := fresh.dcsState(freshID)
	fresh.dcsFileTotals(freshID, "fresh import")

	e, _ := newVCEnv(t)
	id := e.dcsSetup(true)
	dcsSame(t, "import", e.dcsState(id), want)
	dcsTile(t, e)

	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	e.srDrainAndCompare(id, true, "elevation model")
	e.dcsModelAltitude(id, "elevation model")
	gain := e.dcsDEMDecision(id, "elevation model")
	e.dcsConsumersOnModel(id, gain, want)
	if vc := e.detailValueCheck(id); vc.Elevation.DEMAvailability == nil || !vc.Elevation.DEMAvailability.Applied ||
		vc.Elevation.Transition != nil {
		t.Fatalf("value_check: dem_availability %+v transition %+v, want applied without a transition",
			vc.Elevation.DEMAvailability, vc.Elevation.Transition)
	}
	e.dcsQueuesEmpty("elevation model")

	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	e.srDrainAndCompare(id, false, "switch-back")
	if r, _ := e.row(id, valuecheck.MetricElevation); rvtStr(r.Source) != "file" || rvtStr(r.Origin) != "user" {
		t.Fatalf("switch-back: decision %s/%s, want user file", rvtStr(r.Source), rvtStr(r.Origin))
	}
	dcsSame(t, "switch-back", e.dcsState(id), want)
	e.dcsQueuesEmpty("switch-back")
}

// A reprocess while the decision is dem and the tile is gone stores the
// recorded altitude: the decision falls back to the file value with an
// open review, and every value equals the file state of the import.
func TestDEMConsistency_ReprocessWithoutCoverage(t *testing.T) {
	e, _ := newVCEnv(t)
	id := e.dcsSetup(true)
	want := e.dcsState(id)
	removeTile := dcsTile(t, e)

	vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))
	if _, err := e.vtrRun(vtrTTL); err != nil {
		t.Fatalf("run: %v", err)
	}
	e.srDrain()
	e.dcsModelAltitude(id, "elevation model")
	e.dcsDEMDecision(id, "elevation model")

	removeTile()
	e.reprocess(id, "streams", "metrics")
	fb, _ := e.row(id, valuecheck.MetricElevation)
	if rvtStr(fb.Source) != "dem" || rvtStr(fb.Origin) != "user" || rvtStr(fb.Reason) != "dem_unavailable" || rvtStr(fb.Review) != "open" {
		t.Fatalf("fallback: decision %s/%s reason %s review %s, want user dem dem_unavailable open",
			rvtStr(fb.Source), rvtStr(fb.Origin), rvtStr(fb.Reason), rvtStr(fb.Review))
	}
	e.dcsFileTotals(id, "fallback")
	e.srDrainAndCompare(id, false, "fallback")
	dcsSame(t, "fallback", e.dcsState(id), want)
	if a := e.vddAvailability(id); a.Available || a.Applied {
		t.Fatalf("fallback: dem_availability %+v, want unavailable and not applied", a)
	}
	e.dcsQueuesEmpty("fallback")
}

// A dem request and a reprocess of the same activity run concurrently.
// The stream lock serialises them: whichever runs first, the final stream
// is model altitude on every row with the dem decision and totals, never a
// mix of model and recorded altitude. Three rounds, each switched back.
func TestDEMConsistency_ConcurrentApplyAndReprocess(t *testing.T) {
	e, _ := newVCEnv(t)
	e.vtrCleanupJobs()
	id := e.dcsSetup(false)
	recorded := e.vsbRows(id)
	dcsTile(t, e)

	for round := range 3 {
		what := fmt.Sprintf("round %d", round)
		vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "dem"}))

		ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			worker := "test-worker/" + uuid.NewString()
			job, err := e.h.DB.ClaimUserLeaseJob(ctx, worker, e.userID, []string{database.JobTypeValueTransition}, vtrTTL)
			switch {
			case err != nil:
				errs <- fmt.Errorf("claim: %w", err)
			case job == nil:
				errs <- errors.New("no value_transition job to claim")
			default:
				if err := e.h.runValueTransitionJob(ctx, job, worker, vtrTTL); err != nil {
					errs <- fmt.Errorf("transition job: %w", err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := e.h.reprocessActivity(ctx, id, e.userID, map[string]bool{"streams": true, "metrics": true}, 0, true, nil); err != nil {
				errs <- fmt.Errorf("reprocess: %w", err)
			}
		}()
		close(start)
		wg.Wait()
		cancel()
		close(errs)
		for err := range errs {
			t.Fatalf("%s: %v", what, err)
		}

		if n := e.srCount(`SELECT count(*) FROM activity_streams WHERE activity_id = $1`, id); n != len(recorded) {
			t.Fatalf("%s: %d stored rows, want %d", what, n, len(recorded))
		}
		e.dcsModelAltitude(id, what)
		e.dcsDEMDecision(id, what)
		e.srDrain()
		e.dcsQueuesEmpty(what)

		vdAccepted(t, e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}))
		if _, err := e.vtrRun(vtrTTL); err != nil {
			t.Fatalf("%s: switch-back: %v", what, err)
		}
		vsbSameRows(t, what+": switch-back", e.vsbRows(id), recorded)
		e.dcsFileTotals(id, what+": switch-back")
		e.srDrain()
		e.dcsQueuesEmpty(what + ": switch-back")
	}
	if rec := e.putDecision(id, valuecheck.MetricElevation, "", map[string]string{"source": "file"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT file over recorded altitude: %d %s, want 200", rec.Code, rec.Body.String())
	}
}
