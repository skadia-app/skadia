package database

import (
	"context"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// Tests of the on-read adjustment of device laps, splits, split summaries
// and segment laps, on the synthetic hike of value_totals_gen_test.go.

// --- fixtures ----------------------------------------------------------------

// edCuts are the lap boundaries (seconds from the hike start) of four laps
// tiling the default hike; the second lap holds the stop.
var edCuts = []int{0, 900, 1900, 2750, 3600}

func edAt(s int) time.Time { return vtStart.Add(time.Duration(s) * time.Second) }

// edLaps inserts one device lap per pair of cuts. The device values are
// recognisable: distance 500 m, an average speed over 0.9 × the timer time
// (so the device time base differs from the timer time), heart rate 120.
func (e *vtEnv) edLaps(id string, cuts []int) {
	e.t.Helper()
	laps := make([]model.LapRecord, 0, len(cuts)-1)
	for i := range len(cuts) - 1 {
		dur := float64(cuts[i+1] - cuts[i])
		laps = append(laps, model.LapRecord{
			ID: uuid.NewString(), MessageIndex: i,
			StartTime: edAt(cuts[i]), EndTime: edAt(cuts[i+1]),
			TotalElapsedTimeS: dur, TotalTimerTimeS: dur, TotalMovingTimeS: dur - 1,
			TotalDistanceM: 500, AvgSpeedMS: 500 / (0.9 * dur), MaxSpeedMS: 9.5,
			TotalAscentM: 11, TotalDescentM: 7, AvgHeartRate: 120,
		})
	}
	if err := e.db.InsertLaps(e.ctx, id, laps); err != nil {
		e.t.Fatalf("insert laps: %v", err)
	}
}

// edEffectiveD returns D(t) of the effective stream: the largest effective
// cumulative distance of the rows with time ≤ t, 0 before the first row.
func (e *vtEnv) edEffectiveD(id string) func(t time.Time) float64 {
	e.t.Helper()
	pts, meta, err := e.db.GetEffectiveStreamPoints(e.ctx, id)
	if err != nil {
		e.t.Fatalf("effective points: %v", err)
	}
	if meta.DerivedFields == nil {
		e.t.Fatal("effective points not derived")
	}
	return func(t time.Time) float64 {
		d := 0.0
		for _, p := range pts {
			if !p.Time.After(t) && p.DistanceM != nil {
				d = max(d, *p.DistanceM)
			}
		}
		return d
	}
}

func edSum(vals ...*float64) float64 {
	s := 0.0
	for _, v := range vals {
		s += *v
	}
	return s
}

func edRelEqual(a, b, rel float64) bool {
	return math.Abs(a-b) <= rel*math.Max(math.Abs(a), math.Abs(b))
}

// edCountingQuerier records the SQL of every query.
type edCountingQuerier struct {
	Querier
	sql []string
}

func (q *edCountingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.sql = append(q.sql, sql)
	return q.Querier.Query(ctx, sql, args...)
}

func (q *edCountingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.sql = append(q.sql, sql)
	return q.Querier.QueryRow(ctx, sql, args...)
}

func (q *edCountingQuerier) streamQueries() int {
	n := 0
	for _, s := range q.sql {
		if strings.Contains(s, "activity_streams") {
			n++
		}
	}
	return n
}

// --- tests -------------------------------------------------------------------

func TestEffectiveDetailWindowSQL_MatchesStreamWindow(t *testing.T) {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if !strings.HasSuffix(norm(effectiveDetailWindowSQL()), norm(effectiveWindowSQL)) {
		t.Fatalf("detail window load %q does not end with the stream window %q", norm(effectiveDetailWindowSQL()), norm(effectiveWindowSQL))
	}
}

func TestEffectiveLaps_GPSDecisionTiles(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	// A second row in the first second, half a step ahead: the cleaned
	// distance counts it, so D at the first second is above 0 and the
	// first lap must start at 0, not at D(first second).
	pts, _ := vtDefaultHike().points()
	extra := pts[0]
	extra.Lat = new(*pts[0].Lat + 0.65/111_000.0)
	extra.DistanceM = new(0.65)
	if err := e.db.InsertStreams(e.ctx, id, []model.StreamPoint{extra}); err != nil {
		t.Fatalf("insert same-second row: %v", err)
	}
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	e.edLaps(id, edCuts)
	dist, maxSpeed := e.esTotals(id)
	D := e.edEffectiveD(id)
	if D(edAt(0)) <= 0 {
		t.Fatalf("fixture: the first second adds no effective distance")
	}

	raw, err := e.db.GetLaps(e.ctx, id)
	if err != nil {
		t.Fatalf("raw laps: %v", err)
	}
	laps, fields, err := e.db.GetEffectiveLaps(e.ctx, id)
	if err != nil {
		t.Fatalf("effective laps: %v", err)
	}
	if !slices.Equal(fields, []string{"distance_m", "avg_speed_ms", "max_speed_ms"}) {
		t.Fatalf("fields %v", fields)
	}
	var sum, best float64
	for i, l := range laps {
		r := raw[i]
		start := D(edAt(edCuts[i]))
		if i == 0 {
			start = 0 // the first lap starts at the first point
		}
		if want := D(edAt(edCuts[i+1])) - start; !edRelEqual(*l.TotalDistanceM, want, 1e-12) {
			t.Fatalf("lap %d distance %v, want %v", i, *l.TotalDistanceM, want)
		}
		base := *r.TotalDistanceM / *r.AvgSpeedMS
		if !edRelEqual(*l.AvgSpeedMS, *l.TotalDistanceM/base, 1e-12) {
			t.Fatalf("lap %d avg speed %v, want %v over the device time base %v", i, *l.AvgSpeedMS, *l.TotalDistanceM/base, base)
		}
		if *l.MaxSpeedMS > *maxSpeed+1e-12 {
			t.Fatalf("lap %d max speed %v above the activity's %v", i, *l.MaxSpeedMS, *maxSpeed)
		}
		// Device values stay.
		if *l.TotalMovingTimeS != *r.TotalMovingTimeS || *l.TotalAscentM != *r.TotalAscentM || *l.AvgHeartRate != 120 {
			t.Fatalf("lap %d device values changed: %+v", i, l)
		}
		sum += *l.TotalDistanceM
		best = max(best, *l.MaxSpeedMS)
	}
	if !edRelEqual(sum, *dist, 1e-6) {
		t.Fatalf("lap distances sum to %v, activity distance %v", sum, *dist)
	}
	if !edRelEqual(best, *maxSpeed, 1e-12) {
		t.Fatalf("max over laps %v, activity max speed %v", best, *maxSpeed)
	}
	t.Logf("lap sum %.6f m, activity %.6f m, first-second distance %.4f m", sum, *dist, D(edAt(0)))
}

func TestEffectiveLaps_GroupDecisionSumsToApplied(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)
	own := e.esActivity(esFixture{})
	e.exec(`UPDATE activities SET recording_device_id = $2 WHERE id = $1`, own, devA)
	sh := h
	sh.SpeedMS = 1.4
	sib := e.activity(vtAct{deviceID: devB, hike: sh})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})
	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	d := e.rows(own)[valuecheck.MetricDistance]
	if vtDecision(d) != "user/group" || d.AppliedValue == nil {
		t.Fatalf("decision %s", vtDecision(d))
	}

	e.edLaps(own, edCuts)
	laps, fields, err := e.db.GetEffectiveLaps(e.ctx, own)
	if err != nil {
		t.Fatalf("effective laps: %v", err)
	}
	if len(fields) == 0 {
		t.Fatal("no adjusted fields")
	}
	sum := 0.0
	for _, l := range laps {
		sum += *l.TotalDistanceM
	}
	if !edRelEqual(sum, *d.AppliedValue, 1e-6) {
		t.Fatalf("lap distances sum to %v, applied %v", sum, *d.AppliedValue)
	}
}

func TestEffectiveLaps_RecordingElevationAndMovingTime(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	t.Run("elevation", func(t *testing.T) {
		// A sibling backs the recorded elevation.
		id, _ := e.backedActivity(vtAct{})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain/3, ref.Loss/3, ref.Moving)})
		rows, c := e.rows(id), e.cols(id)
		if vtDecision(rows[valuecheck.MetricElevation]) != "auto/recording" || rows[valuecheck.MetricDistance].Decision != nil && rows[valuecheck.MetricDistance].Decision.Source != valuecheck.SourceFile {
			t.Fatalf("decisions: elevation %s distance %s", vtDecision(rows[valuecheck.MetricElevation]), vtDecision(rows[valuecheck.MetricDistance]))
		}
		e.edLaps(id, edCuts)
		raw, _ := e.db.GetLaps(e.ctx, id)
		laps, fields, err := e.db.GetEffectiveLaps(e.ctx, id)
		if err != nil {
			t.Fatalf("effective laps: %v", err)
		}
		if !slices.Equal(fields, []string{"total_ascent_m", "total_descent_m"}) {
			t.Fatalf("fields %v", fields)
		}
		gain, loss := 0, 0
		for i, l := range laps {
			r := raw[i]
			if *l.TotalDistanceM != *r.TotalDistanceM || *l.AvgSpeedMS != *r.AvgSpeedMS || *l.MaxSpeedMS != *r.MaxSpeedMS || *l.TotalMovingTimeS != *r.TotalMovingTimeS {
				t.Fatalf("lap %d: values other than elevation changed", i)
			}
			gain += *l.TotalAscentM
			loss += *l.TotalDescentM
		}
		dg, dl := float64(gain)-*c.ElevationGainM, float64(loss)-*c.ElevationLossM
		t.Logf("lap elevation sums %d/%d m, recording %.2f/%.2f m (Δ %.2f/%.2f m)", gain, loss, *c.ElevationGainM, *c.ElevationLossM, dg, dl)
		// One filter run over the activity, telescoped per lap: the sums
		// differ from the recording totals only by the rounding of each lap.
		tol := 0.5 * float64(len(laps))
		if math.Abs(dg) > tol || math.Abs(dl) > tol {
			t.Fatalf("lap elevation sums %d/%d, recording %v/%v (tolerance %v m)", gain, loss, *c.ElevationGainM, *c.ElevationLossM, tol)
		}
	})

	t.Run("group elevation or moving time counts as file", func(t *testing.T) {
		// Decisions name group for the distance only; a row naming it for
		// elevation or moving time (only an imported row can) adjusts
		// nothing.
		id := e.activity(vtAct{})
		sib := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		e.exec(`DELETE FROM activity_value_decisions WHERE activity_id = $1 AND metric IN ('elevation', 'moving_time')`, id)
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, source_activity_id, applied_value)
		        SELECT $1, $2, m, 'group', 'user', $3, 1 FROM unnest(ARRAY['elevation', 'moving_time']) AS m`, id, e.user, sib)
		src, err := LoadEffectiveDetailSources(e.ctx, e.pool, id)
		if err != nil {
			t.Fatalf("sources: %v", err)
		}
		if src.ElevationSource != valuecheck.SourceFile || src.MovingTimeSource != valuecheck.SourceFile {
			t.Fatalf("sources elevation %q moving time %q, want file", src.ElevationSource, src.MovingTimeSource)
		}
	})

	t.Run("moving time", func(t *testing.T) {
		// Above the elapsed time the moving time is impossible in itself.
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain, ref.Loss, float64(vtDefaultHike().DurationS)+600)})
		rows, c := e.rows(id), e.cols(id)
		if vtDecision(rows[valuecheck.MetricMovingTime]) != "auto/recording" || vtDecision(rows[valuecheck.MetricElevation]) == "auto/recording" {
			t.Fatalf("decisions: moving %s elevation %s", vtDecision(rows[valuecheck.MetricMovingTime]), vtDecision(rows[valuecheck.MetricElevation]))
		}
		e.edLaps(id, edCuts)
		raw, _ := e.db.GetLaps(e.ctx, id)
		laps, fields, err := e.db.GetEffectiveLaps(e.ctx, id)
		if err != nil {
			t.Fatalf("effective laps: %v", err)
		}
		if !slices.Equal(fields, []string{"moving_time_s"}) {
			t.Fatalf("fields %v", fields)
		}
		sum := 0.0
		for i, l := range laps {
			r := raw[i]
			if *l.TotalDistanceM != *r.TotalDistanceM || *l.TotalAscentM != *r.TotalAscentM || *l.AvgSpeedMS != *r.AvgSpeedMS {
				t.Fatalf("lap %d: values other than moving time changed", i)
			}
			sum += *l.TotalMovingTimeS
		}
		t.Logf("lap moving times %v %v %v %v, sum %v, recording %v", *laps[0].TotalMovingTimeS, *laps[1].TotalMovingTimeS, *laps[2].TotalMovingTimeS, *laps[3].TotalMovingTimeS, sum, *c.MovingTimeS)
		if *laps[1].TotalMovingTimeS >= *raw[1].TotalElapsedTimeS-100 {
			t.Fatalf("the lap with the stop has moving time %v", *laps[1].TotalMovingTimeS)
		}
		if sum != *c.MovingTimeS {
			t.Fatalf("lap moving times sum to %v, recording %v", sum, *c.MovingTimeS)
		}
	})
}

func TestEffectiveDetails_FileOnlyIsRaw(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	e.edLaps(id, edCuts)
	e.edSplits(id)
	e.edSegmentLaps(id)

	src, err := LoadEffectiveDetailSources(e.ctx, e.pool, id)
	if err != nil {
		t.Fatalf("sources: %v", err)
	}
	if src.adjusts() {
		t.Fatalf("file-only activity adjusts: %+v", src)
	}

	rawLaps, _ := e.db.GetLaps(e.ctx, id)
	laps, fields, err := e.db.GetEffectiveLaps(e.ctx, id)
	if err != nil || fields != nil || !reflect.DeepEqual(laps, rawLaps) {
		t.Fatalf("laps: err %v fields %v equal %v", err, fields, reflect.DeepEqual(laps, rawLaps))
	}
	rawSplits, _ := e.db.GetSplits(e.ctx, id)
	rawSums, _ := e.db.GetSplitSummaries(e.ctx, id)
	splits, sums, fields, err := e.db.GetEffectiveSplits(e.ctx, id)
	if err != nil || fields != nil || !reflect.DeepEqual(splits, rawSplits) || !reflect.DeepEqual(sums, rawSums) {
		t.Fatalf("splits: err %v fields %v", err, fields)
	}
	rawSeg, _ := e.db.GetActivitySegmentLaps(e.ctx, id, 50, 0)
	seg, fields, err := e.db.GetEffectiveSegmentLaps(e.ctx, id, 50, 0)
	if err != nil || fields != nil || !reflect.DeepEqual(seg, rawSeg) {
		t.Fatalf("segment laps: err %v fields %v", err, fields)
	}

	// The adjustment path reads no stream for a file-only activity.
	q := &edCountingQuerier{Querier: e.pool}
	s2, err := LoadEffectiveDetailSources(e.ctx, q, id)
	if err != nil {
		t.Fatalf("sources: %v", err)
	}
	rows := make([]detailRow, len(laps))
	for i := range laps {
		rows[i] = lapDetailRow(&laps[i])
	}
	set, _, err := adjustDetailRows(e.ctx, q, s2, rows)
	if err != nil || set != 0 {
		t.Fatalf("adjust: %v %v", set, err)
	}
	if len(q.sql) != 1 || q.streamQueries() != 0 {
		t.Fatalf("queries %d (stream %d), want only the sources query", len(q.sql), q.streamQueries())
	}
}

// edSplits inserts two "active" splits tiling the first half, one
// "rest" split over the stop, an active split without a start time, a
// summary per split type and one for a type without splits.
func (e *vtEnv) edSplits(id string) {
	e.t.Helper()
	split := func(i int, typ string, from, to int) model.SplitRecord {
		dur := float64(to - from)
		return model.SplitRecord{
			MessageIndex: i, SplitType: typ, StartTime: edAt(from), EndTime: edAt(to),
			TotalElapsedTimeS: dur, TotalTimerTimeS: dur, TotalMovingTimeS: dur,
			TotalDistanceM: 400, AvgSpeedMS: 400 / (0.8 * dur), MaxSpeedMS: 8.5,
			TotalAscentM: 5, TotalDescentM: 3,
		}
	}
	noStart := split(3, "active", 0, 100)
	noStart.StartTime, noStart.EndTime = time.Time{}, time.Time{}
	splits := []model.SplitRecord{split(0, "active", 0, 700), split(1, "active", 700, 1500), split(2, "rest", 1500, 1800), noStart}
	if err := e.db.InsertSplits(e.ctx, id, splits); err != nil {
		e.t.Fatalf("insert splits: %v", err)
	}
	sums := []model.SplitSummaryRecord{
		{MessageIndex: 0, SplitType: "active", NumSplits: 3, TotalTimerTimeS: 1600, TotalMovingTimeS: 1600, TotalDistanceM: 1200, TotalAscentM: 15, TotalDescentM: 9, AvgSpeedMS: 0.9, MaxSpeedMS: 8.5, AvgHeartRate: 130},
		{MessageIndex: 1, SplitType: "rest", NumSplits: 1, TotalTimerTimeS: 300, TotalDistanceM: 400, AvgSpeedMS: 1.1, MaxSpeedMS: 8.5},
		{MessageIndex: 2, SplitType: "warmup", NumSplits: 0, TotalTimerTimeS: 60, TotalDistanceM: 50, AvgSpeedMS: 0.8, MaxSpeedMS: 1.2},
	}
	if err := e.db.InsertSplitSummaries(e.ctx, id, sums); err != nil {
		e.t.Fatalf("insert split summaries: %v", err)
	}
}

// edSegmentLaps inserts two segment laps (start + elapsed, no end) and one
// without a start time.
func (e *vtEnv) edSegmentLaps(id string) {
	e.t.Helper()
	seg := func(i int16, from, dur int) model.SegmentLapRecord {
		el := float64(dur)
		return model.SegmentLapRecord{
			ID: uuid.NewString(), MessageIndex: i, StartTime: new(edAt(from)),
			TotalElapsedTimeS: new(el), TotalTimerTimeS: new(el), TotalMovingTimeS: new(el),
			TotalDistanceM: new(300.0), AvgSpeedMs: new(300 / el), MaxSpeedMs: new(7.0),
			TotalAscentM: new(int32(4)), TotalDescentM: new(int32(2)), AvgHeartRate: new(int16(125)),
		}
	}
	noStart := seg(2, 0, 100)
	noStart.StartTime = nil
	if err := e.db.InsertActivitySegmentLaps(e.ctx, id, []model.SegmentLapRecord{seg(0, 200, 400), seg(1, 2000, 600), noStart}); err != nil {
		e.t.Fatalf("insert segment laps: %v", err)
	}
}

func TestEffectiveSplitsAndSegmentLaps_GPSDecision(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("decision %s", vtDecision(d))
	}
	e.edSplits(id)
	e.edSegmentLaps(id)
	D := e.edEffectiveD(id)

	rawSplits, _ := e.db.GetSplits(e.ctx, id)
	rawSums, _ := e.db.GetSplitSummaries(e.ctx, id)
	splits, sums, fields, err := e.db.GetEffectiveSplits(e.ctx, id)
	if err != nil {
		t.Fatalf("effective splits: %v", err)
	}
	if !slices.Equal(fields, []string{"distance_m", "avg_speed_ms", "max_speed_ms"}) {
		t.Fatalf("fields %v", fields)
	}
	for i, s := range splits {
		if s.StartTime == nil {
			if !reflect.DeepEqual(s, rawSplits[i]) {
				t.Fatalf("split %d without start time changed", i)
			}
			continue
		}
		start := D(*s.StartTime)
		if s.StartTime.Equal(vtStart) {
			start = 0
		}
		if want := D(*s.EndTime) - start; !edRelEqual(*s.TotalDistanceM, want, 1e-12) {
			t.Fatalf("split %d distance %v, want %v", i, *s.TotalDistanceM, want)
		}
	}
	for k, sm := range sums {
		var dist, base, best float64
		n := 0
		for i, s := range splits {
			if s.SplitType != sm.SplitType {
				continue
			}
			n++
			r := rawSplits[i]
			dist += *s.TotalDistanceM
			base += *r.TotalDistanceM / *r.AvgSpeedMS
			best = max(best, *s.MaxSpeedMS)
		}
		if n == 0 {
			if !reflect.DeepEqual(sm, rawSums[k]) {
				t.Fatalf("summary %q without splits changed", sm.SplitType)
			}
			continue
		}
		if !edRelEqual(*sm.TotalDistanceM, dist, 1e-12) || !edRelEqual(*sm.AvgSpeedMS, dist/base, 1e-12) || *sm.MaxSpeedMS != best {
			t.Fatalf("summary %q: %v %v %v, want %v %v %v", sm.SplitType, *sm.TotalDistanceM, *sm.AvgSpeedMS, *sm.MaxSpeedMS, dist, dist/base, best)
		}
		if *sm.TotalTimerTimeS != *rawSums[k].TotalTimerTimeS || !reflect.DeepEqual(sm.AvgHeartRate, rawSums[k].AvgHeartRate) {
			t.Fatalf("summary %q device values changed", sm.SplitType)
		}
	}

	rawSeg, _ := e.db.GetActivitySegmentLaps(e.ctx, id, 50, 0)
	seg, fields, err := e.db.GetEffectiveSegmentLaps(e.ctx, id, 50, 0)
	if err != nil {
		t.Fatalf("effective segment laps: %v", err)
	}
	if !slices.Equal(fields, []string{"distance_m", "avg_speed_ms", "max_speed_ms"}) {
		t.Fatalf("segment fields %v", fields)
	}
	for i, l := range seg {
		if l.StartTime == nil {
			if !reflect.DeepEqual(l, rawSeg[i]) {
				t.Fatalf("segment lap %d without start time changed", i)
			}
			continue
		}
		end := l.StartTime.Add(time.Duration(*l.TotalElapsedTimeS) * time.Second)
		if want := D(end) - D(*l.StartTime); !edRelEqual(*l.TotalDistanceM, want, 1e-12) {
			t.Fatalf("segment lap %d distance %v, want %v", i, *l.TotalDistanceM, want)
		}
		if *l.AvgHeartRate != 125 {
			t.Fatalf("segment lap %d heart rate changed", i)
		}
	}
}

func TestEffectiveLaps_LapWithoutStartUnchanged(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.edLaps(id, edCuts)
	e.exec(`UPDATE activity_laps SET start_time = NULL WHERE activity_id = $1 AND message_index = 2`, id)
	e.exec(`UPDATE activity_laps SET end_time = NULL WHERE activity_id = $1 AND message_index = 3`, id)
	e.exec(`UPDATE activity_laps SET avg_speed_ms = NULL, total_timer_time_s = NULL, total_moving_time_s = NULL,
	        total_elapsed_time_s = NULL WHERE activity_id = $1 AND message_index = 1`, id)
	D := e.edEffectiveD(id)
	raw, _ := e.db.GetLaps(e.ctx, id)
	laps, _, err := e.db.GetEffectiveLaps(e.ctx, id)
	if err != nil {
		t.Fatalf("effective laps: %v", err)
	}
	if !reflect.DeepEqual(laps[2], raw[2]) {
		t.Fatal("lap without start time changed")
	}
	// Without any device time basis the average speed is over the range's
	// duration.
	if dur := float64(edCuts[2] - edCuts[1]); laps[1].AvgSpeedMS == nil || !edRelEqual(*laps[1].AvgSpeedMS, *laps[1].TotalDistanceM/dur, 1e-12) {
		t.Fatalf("lap without time basis: avg speed %v, want %v", laps[1].AvgSpeedMS, *laps[1].TotalDistanceM/dur)
	}
	// Without an end, the range ends after the elapsed time.
	if want := D(edAt(edCuts[4])) - D(edAt(edCuts[3])); !edRelEqual(*laps[3].TotalDistanceM, want, 1e-12) {
		t.Fatalf("lap without end: distance %v, want %v", *laps[3].TotalDistanceM, want)
	}
}

func TestEffectiveDetails_EmptyAndUnknown(t *testing.T) {
	e := newVTEnv(t)
	laps, fields, err := e.db.GetEffectiveLaps(e.ctx, uuid.NewString())
	if err != nil || len(laps) != 0 || laps == nil || fields != nil {
		t.Fatalf("unknown activity: %v %v %v", laps, fields, err)
	}
	src, err := LoadEffectiveDetailSources(e.ctx, e.pool, uuid.NewString())
	if err != nil || src.adjusts() {
		t.Fatalf("unknown sources: %+v %v", src, err)
	}
}
