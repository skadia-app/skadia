package database

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// --- fixtures --------------------------------------------------------------

type vtEnv struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	db   *DB
	user string
}

func newVTEnv(t *testing.T) *vtEnv {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	return &vtEnv{t: t, ctx: ctx, pool: pool, db: &DB{Pool: pool}, user: vcUser(t, ctx, pool)}
}

func (e *vtEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *vtEnv) setSwitch(on bool) {
	e.t.Helper()
	e.exec(`
		INSERT INTO user_enrichment_settings (user_id, enable_value_auto_correction) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET enable_value_auto_correction = EXCLUDED.enable_value_auto_correction`,
		e.user, on)
}

func (e *vtEnv) setRule(deviceID string, m valuecheck.Metric, p valuecheck.DevicePolicy) {
	e.t.Helper()
	e.exec(`
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id, metric) DO UPDATE SET policy = EXCLUDED.policy`,
		e.user, deviceID, string(m), string(p))
}

type vtAct struct {
	hike     vtHike
	deviceID string
	parentID string
	indoor   bool
	format   string
	noStream bool
}

// activity inserts an activity with the hike's window and stream; its
// totals columns stay NULL until ApplyActivityTotals writes them.
func (e *vtEnv) activity(a vtAct) string {
	e.t.Helper()
	if a.hike.DurationS == 0 {
		a.hike = vtDefaultHike()
	}
	if a.format == "" {
		a.format = "fit"
	}
	start := vtStart.Add(time.Duration(a.hike.Offset) * time.Second)
	end := start.Add(time.Duration(a.hike.DurationS) * time.Second)
	var id string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s,
		                        recording_device_id, parent_id, is_indoor, original_file_format)
		VALUES ($1, 'hiking', $2, $3, $4, NULLIF($5, '')::uuid, NULLIF($6, '')::uuid, $7, $8)
		RETURNING id`,
		e.user, start, end, a.hike.DurationS, a.deviceID, a.parentID, a.indoor, a.format).Scan(&id); err != nil {
		e.t.Fatalf("insert activity: %v", err)
	}
	if !a.noStream {
		pts, _ := a.hike.points()
		if err := e.db.InsertStreams(e.ctx, id, pts); err != nil {
			e.t.Fatalf("insert streams: %v", err)
		}
	}
	return id
}

// backedActivity inserts an activity like activity, on its own recording
// device (a new one unless a.deviceID names one), together with a
// recording-group sibling that recorded the same hike on another device.
// The sibling's altitude is the second source that backs the recorded
// elevation (valuecheck.MetricResult.Uncorroborated), so an impossible
// elevation is corrected automatically. It reports no totals, so it is no
// group candidate and no elevation evidence.
func (e *vtEnv) backedActivity(a vtAct) (id, sibling string) {
	e.t.Helper()
	if a.deviceID == "" {
		a.deviceID = vcDevice(e.t, e.ctx, e.pool, e.user)
	}
	id = e.activity(a)
	sibling = e.activity(vtAct{hike: a.hike, deviceID: vcDevice(e.t, e.ctx, e.pool, e.user)})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		e.t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{id, sibling})
	return id, sibling
}

func (e *vtEnv) apply(id string, opt TotalsOptions) TotalsChange {
	e.t.Helper()
	ch, err := e.db.ApplyActivityTotals(e.ctx, id, opt)
	if err != nil {
		e.t.Fatalf("ApplyActivityTotals: %v", err)
	}
	return ch
}

func (e *vtEnv) rows(id string) map[valuecheck.Metric]valueRow {
	e.t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	r, err := loadValueRowsForUpdate(e.ctx, tx, id)
	if err != nil {
		e.t.Fatalf("load rows: %v", err)
	}
	return r
}

func (e *vtEnv) cols(id string) totalsColumns {
	e.t.Helper()
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	a, err := loadTotalsActivityForUpdate(e.ctx, tx, id)
	if err != nil {
		e.t.Fatalf("load activity: %v", err)
	}
	return a.Columns
}

// vtRef holds the candidate values of the default hike, computed with the
// library directly.
type vtRef struct {
	GPS, Gain, Loss, Moving float64
	GPSMaxSpeed             float64
}

func vtReference(t testing.TB, h vtHike) vtRef {
	t.Helper()
	pts, _ := h.points()
	in := valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time}
	el := float64(h.DurationS)
	r := valuecheck.Check(valuecheck.CheckInput{Input: in, ElapsedS: &el})
	ref := vtRef{
		GPS:    r.Distance.Candidates[0].Value,
		Gain:   r.Elevation.Candidates[0].Value,
		Loss:   *r.Elevation.Candidates[0].LossValue,
		Moving: r.MovingTime.Candidates[0].Value,
	}
	ms := maxSpeedFor(in, false, valuecheck.SourceGPS, ref.GPS)
	if ms == nil {
		t.Fatalf("no reference max speed")
	}
	ref.GPSMaxSpeed = *ms
	return ref
}

// maxSpeedFor is the reference maximum speed of a non-file distance
// source: the maximum of the effective per-point speeds
// (valuecheck.DeriveEffective); nil when the source is not derivable.
func maxSpeedFor(in valuecheck.Input, altitudeIsDEM bool, src valuecheck.Source, target float64) *float64 {
	ep := valuecheck.DeriveEffective(in, valuecheck.EffectiveOptions{Distance: src, GroupTargetM: target, AltitudeIsDEM: altitudeIsDEM})
	if !ep.OK {
		return nil
	}
	var best *float64
	for _, v := range ep.SpeedMS {
		if v != nil && (best == nil || *v > *best) {
			best = new(*v)
		}
	}
	return best
}

// File totals relative to the reference: plausible, notable, impossible.
func vtFile(dist, gain, loss, moving float64) *FileTotals {
	return &FileTotals{
		DistanceM: new(dist), ElevationGainM: new(gain), ElevationLossM: new(loss), MovingTimeS: new(moving),
		AvgSpeedMS: new(1.11), MaxSpeedMS: new(2.22),
		Origins: model.TotalsOrigins{Distance: model.OriginDeviceSession, Elevation: model.OriginDeviceSession, MovingTime: model.OriginDeviceSession},
	}
}

func vtPlausible(r vtRef) *FileTotals { return vtFile(r.GPS, r.Gain, r.Loss, r.Moving) }

func vtImpossibleDistance(r vtRef) *FileTotals { return vtFile(r.GPS*0.5, r.Gain, r.Loss, r.Moving) }

func vtNotableDistance(r vtRef) *FileTotals { return vtFile(r.GPS*1.2, r.Gain, r.Loss, r.Moving) }

func vtNear(a *float64, want float64) bool { return a != nil && math.Abs(*a-want) < 1e-6 }

func vtDecision(r valueRow) string {
	if r.Decision == nil {
		return "none"
	}
	return string(r.Decision.Origin) + "/" + string(r.Decision.Source)
}

// --- effective value selection, end to end ------------------------------------

func TestApplyActivityTotals_Selection(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	t.Run("impossible, switch on: auto", func(t *testing.T) {
		e.setSwitch(true)
		id := e.activity(vtAct{})
		ch := e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		rows, cols := e.rows(id), e.cols(id)
		d := rows[valuecheck.MetricDistance]
		if vtDecision(d) != "auto/gps" || d.Verdict != valuecheck.VerdictImpossible || d.ReviewState != valueReviewOpen {
			t.Fatalf("distance row: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
		if !vtNear(cols.DistanceM, ref.GPS) || cols.DistanceSource != "computed" {
			t.Fatalf("distance column %v source %q, want %v computed", *cols.DistanceM, cols.DistanceSource, ref.GPS)
		}
		if !vtNear(d.FileValue, ref.GPS*0.5) || d.FileOrigin != model.OriginDeviceSession || !vtNear(d.AppliedValue, ref.GPS) {
			t.Fatalf("file/applied: %v %q %v", d.FileValue, d.FileOrigin, d.AppliedValue)
		}
		if d.AlgorithmVersion == nil || *d.AlgorithmVersion != valuecheck.AlgorithmVersion || d.Version != 1 {
			t.Fatalf("algorithm version %v version %d", d.AlgorithmVersion, d.Version)
		}
		if !ch.EffectiveChanged || !slices.Contains(ch.Metrics, valuecheck.MetricDistance) {
			t.Fatalf("change = %+v", ch)
		}
		// The other metrics are plausible: rows without a decision or a review.
		for _, m := range []valuecheck.Metric{valuecheck.MetricElevation, valuecheck.MetricMovingTime} {
			r := rows[m]
			if r.Decision != nil || r.Verdict != valuecheck.VerdictPlausible || r.ReviewState != "" || r.Version != 1 {
				t.Fatalf("%s row: %s %s %q v%d", m, vtDecision(r), r.Verdict, r.ReviewState, r.Version)
			}
		}
		if cols.ElevationSource != "device" {
			t.Fatalf("elevation mirror %q", cols.ElevationSource)
		}
	})

	t.Run("impossible, switch off: file with hint", func(t *testing.T) {
		e.setSwitch(false)
		defer e.setSwitch(true)
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		d := e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictImpossible || d.ReviewState != valueReviewOpen {
			t.Fatalf("distance row: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
		if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) || c.DistanceSource != "device" {
			t.Fatalf("distance column %v %q", c.DistanceM, c.DistanceSource)
		}
	})

	t.Run("switch off keeps an existing auto decision", func(t *testing.T) {
		e.setSwitch(true)
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		e.setSwitch(false)
		defer e.setSwitch(true)
		// Acknowledge the auto decision; re-evaluation keeps the state.
		e.exec(`UPDATE activity_value_decisions SET review_state = 'acknowledged', acknowledged_at = now(), version = version + 1
		        WHERE activity_id = $1 AND metric = 'distance'`, id)
		ch := e.apply(id, TotalsOptions{})
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) != "auto/gps" || d.ReviewState != valueReviewAcknowledged || d.Version != 2 {
			t.Fatalf("after switch off: %s %q v%d", vtDecision(d), d.ReviewState, d.Version)
		}
		if ch.EffectiveChanged || !vtNear(e.cols(id).DistanceM, ref.GPS) {
			t.Fatalf("effective value changed: %+v", ch)
		}
		// A plausible file value removes the auto decision.
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		d = e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictPlausible || d.ReviewState != "" {
			t.Fatalf("after plausible: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
		if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS) || c.DistanceSource != "device" {
			t.Fatalf("column %v %q", c.DistanceM, c.DistanceSource)
		}
		// With the switch off, a new impossible verdict creates no auto.
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d = e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || d.ReviewState != valueReviewOpen {
			t.Fatalf("new auto with switch off: %s %q", vtDecision(d), d.ReviewState)
		}
	})

	t.Run("notable without rule: file with hint", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
		d := e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictNotable || d.ReviewState != valueReviewOpen {
			t.Fatalf("distance row: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
		if !vtNear(e.cols(id).DistanceM, ref.GPS*1.2) {
			t.Fatalf("column changed")
		}
	})

	t.Run("trust: impossible shows a hint, notable is hidden", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyTrust)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		d := e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.ReviewState != valueReviewOpen || !vtNear(e.cols(id).DistanceM, ref.GPS*0.5) {
			t.Fatalf("trust impossible: %s %q", vtDecision(d), d.ReviewState)
		}
		e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
		d = e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictNotable || d.ReviewState != "" {
			t.Fatalf("trust notable: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
	})

	t.Run("trust replaces an auto decision with the file value", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("setup: %s", vtDecision(d))
		}
		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyTrust)
		ch := e.apply(id, TotalsOptions{})
		if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || d.ReviewState != valueReviewOpen {
			t.Fatalf("trust after auto: %s %q", vtDecision(d), d.ReviewState)
		}
		if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) || c.DistanceSource != "device" || !ch.EffectiveChanged {
			t.Fatalf("columns %v %q change %+v", c.DistanceM, c.DistanceSource, ch)
		}
	})

	t.Run("strict: notable with good candidate sets device_rule, independent of the switch", func(t *testing.T) {
		e.setSwitch(false)
		defer e.setSwitch(true)
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) != "device_rule/gps" || d.Decision.RuleDeviceID != dev || d.ReviewState != valueReviewOpen {
			t.Fatalf("strict: %s rule %q %q", vtDecision(d), d.Decision, d.ReviewState)
		}
		if !vtNear(e.cols(id).DistanceM, ref.GPS) {
			t.Fatalf("column not the candidate")
		}
		// Deleting the rule leaves a device_rule decision without rule,
		// treated like auto: the switch is off, so the file value returns.
		e.exec(`DELETE FROM device_value_rules WHERE device_id = $1`, dev)
		e.apply(id, TotalsOptions{})
		if d = e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || !vtNear(e.cols(id).DistanceM, ref.GPS*1.2) {
			t.Fatalf("after rule delete: %s", vtDecision(d))
		}
	})

	t.Run("switch off keeps an orphaned device_rule decision on an impossible verdict like auto", func(t *testing.T) {
		e.setSwitch(false)
		defer e.setSwitch(true)
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" {
			t.Fatalf("setup: %s", vtDecision(d))
		}
		e.exec(`DELETE FROM device_value_rules WHERE device_id = $1`, dev)
		ch := e.apply(id, TotalsOptions{})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("after rule delete: %s, want auto/gps", vtDecision(d))
		}
		if ch.EffectiveChanged || !vtNear(e.cols(id).DistanceM, ref.GPS) {
			t.Fatalf("effective value changed: %+v column %v", ch, e.cols(id).DistanceM)
		}
	})

	t.Run("strict: candidate not good keeps the file value with a hint", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricMovingTime, valuecheck.PolicyStrict)
		// Indoor: the moving-time candidate comes from the device speed and
		// is at best fair; a moving time above the elapsed time is
		// impossible_unverified.
		id := e.activity(vtAct{deviceID: dev, indoor: true})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain, ref.Loss, 4000)})
		m := e.rows(id)[valuecheck.MetricMovingTime]
		if m.Decision != nil || m.Verdict != valuecheck.VerdictImpossibleUnverified || m.ReviewState != valueReviewOpen {
			t.Fatalf("moving time: %s %s %q", vtDecision(m), m.Verdict, m.ReviewState)
		}
		if c := e.cols(id); c.MovingTimeS == nil || *c.MovingTimeS != 4000 {
			t.Fatalf("moving column %v", c.MovingTimeS)
		}
	})

	t.Run("user beats rule beats auto", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "device_rule/gps" {
			t.Fatalf("rule over auto: %s", vtDecision(d))
		}
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile}})
		d := e.rows(id)[valuecheck.MetricDistance]
		if vtDecision(d) != "user/file" || d.ReviewState != valueReviewAcknowledged || d.AcknowledgedAt == nil || d.Decision.RuleDeviceID != "" {
			t.Fatalf("user: %s %q", vtDecision(d), d.ReviewState)
		}
		if c := e.cols(id); !vtNear(c.DistanceM, ref.GPS*0.5) || c.DistanceSource != "device" {
			t.Fatalf("columns %v %q", c.DistanceM, c.DistanceSource)
		}
		// Re-evaluation keeps the user decision.
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d2 := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d2) != "user/file" || d2.Version != d.Version || !d2.AcknowledgedAt.Equal(*d.AcknowledgedAt) {
			t.Fatalf("user after re-evaluation: %s v%d", vtDecision(d2), d2.Version)
		}
		// Clearing hands the metric back to the rule.
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Clear: true}})
		if d2 := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d2) != "device_rule/gps" || d2.ReviewState != valueReviewOpen {
			t.Fatalf("after clear: %s %q", vtDecision(d2), d2.ReviewState)
		}
	})

	t.Run("hint-only metric never gets an automatic decision", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.exec(`INSERT INTO activity_sensors (activity_id, device_index, source_type, antplus_device_type)
		        VALUES ($1, 0, 'antplus', 'stride_speed_distance')`, id)
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		d := e.rows(id)[valuecheck.MetricDistance]
		if d.Decision != nil || d.Verdict != valuecheck.VerdictImpossibleUnverified || d.ReviewState != valueReviewOpen {
			t.Fatalf("hint-only: %s %s %q", vtDecision(d), d.Verdict, d.ReviewState)
		}
	})

	t.Run("elevation and moving time auto decisions", func(t *testing.T) {
		// A sibling backs the recorded elevation; a moving time above the
		// elapsed time is impossible in itself.
		id, _ := e.backedActivity(vtAct{})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain/3, ref.Loss/3, float64(vtDefaultHike().DurationS)+600)})
		rows, c := e.rows(id), e.cols(id)
		if vtDecision(rows[valuecheck.MetricElevation]) != "auto/recording" || vtDecision(rows[valuecheck.MetricMovingTime]) != "auto/recording" {
			t.Fatalf("decisions: %s %s", vtDecision(rows[valuecheck.MetricElevation]), vtDecision(rows[valuecheck.MetricMovingTime]))
		}
		if !vtNear(c.ElevationGainM, ref.Gain) || !vtNear(c.ElevationLossM, ref.Loss) || c.ElevationSource != "recording" {
			t.Fatalf("elevation columns %v %v %q", c.ElevationGainM, c.ElevationLossM, c.ElevationSource)
		}
		if c.MovingTimeS == nil || *c.MovingTimeS != math.Round(ref.Moving) {
			t.Fatalf("moving column %v", c.MovingTimeS)
		}
		e2 := rows[valuecheck.MetricElevation]
		if !vtNear(e2.FileLossValue, ref.Loss/3) || !vtNear(e2.AppliedLossValue, ref.Loss) {
			t.Fatalf("elevation loss values %v %v", e2.FileLossValue, e2.AppliedLossValue)
		}
	})

	t.Run("a backed elevation decision goes with its second source", func(t *testing.T) {
		// The partner backs the recorded elevation. Once the group is
		// dissolved, nothing does: the next check removes the automatic or
		// device-rule decision and leaves the hint open.
		for _, tc := range []struct {
			name   string
			strict bool
			want   string
		}{
			{"auto", false, "auto/recording"},
			{"device rule", true, "device_rule/recording"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dev := vcDevice(t, e.ctx, e.pool, e.user)
				if tc.strict {
					e.setRule(dev, valuecheck.MetricElevation, valuecheck.PolicyStrict)
				}
				id, _ := e.backedActivity(vtAct{deviceID: dev})
				e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain/3, ref.Loss/3, ref.Moving)})
				if el := e.rows(id)[valuecheck.MetricElevation]; vtDecision(el) != tc.want || el.Verdict != valuecheck.VerdictImpossible {
					t.Fatalf("setup: %s %s", vtDecision(el), el.Verdict)
				}
				e.exec(`DELETE FROM recording_groups WHERE id = (SELECT group_id FROM recording_group_members WHERE activity_id = $1)`, id)
				e.apply(id, TotalsOptions{})
				el, c := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
				if el.Decision != nil || el.Verdict != valuecheck.VerdictImpossibleUnverified || el.ReviewState != valueReviewOpen {
					t.Fatalf("after dissolving: %s %s %q", vtDecision(el), el.Verdict, el.ReviewState)
				}
				if !vtNear(c.ElevationGainM, ref.Gain/3) || !vtNear(c.ElevationLossM, ref.Loss/3) || c.ElevationSource == "recording" {
					t.Fatalf("elevation columns %v %v %q", c.ElevationGainM, c.ElevationLossM, c.ElevationSource)
				}
			})
		}
	})
}

// --- re-import, fill-missing, skip check -----------------------------------

func TestApplyActivityTotals_FileMerge(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	t.Run("replaced file drops auto and device_rule, keeps user", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		e.setRule(dev, valuecheck.MetricElevation, valuecheck.PolicyStrict)
		id, _ := e.backedActivity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS*0.5, ref.Gain/3, ref.Loss/3, ref.Moving/3)})
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceFile}})
		rows := e.rows(id)
		if vtDecision(rows[valuecheck.MetricDistance]) != "auto/gps" || vtDecision(rows[valuecheck.MetricElevation]) != "device_rule/recording" ||
			vtDecision(rows[valuecheck.MetricMovingTime]) != "user/file" {
			t.Fatalf("setup: %v", rows)
		}
		// A different file, judged without the check (streams follow later).
		nf := vtFile(ref.GPS*0.97, ref.Gain*0.97, ref.Loss*0.97, ref.Moving/3)
		e.apply(id, TotalsOptions{File: nf, ReplacedFile: true, SkipCheck: true})
		rows, c := e.rows(id), e.cols(id)
		if rows[valuecheck.MetricDistance].Decision != nil || rows[valuecheck.MetricElevation].Decision != nil ||
			vtDecision(rows[valuecheck.MetricMovingTime]) != "user/file" {
			t.Fatalf("after replace: %s %s %s", vtDecision(rows[valuecheck.MetricDistance]),
				vtDecision(rows[valuecheck.MetricElevation]), vtDecision(rows[valuecheck.MetricMovingTime]))
		}
		if !vtNear(c.DistanceM, ref.GPS*0.97) || !vtNear(c.ElevationGainM, ref.Gain*0.97) || c.DistanceSource != "device" || c.ElevationSource != "device" {
			t.Fatalf("columns %v %v %q %q", *c.DistanceM, *c.ElevationGainM, c.DistanceSource, c.ElevationSource)
		}
		// Not checked: the verdicts of the changed file values are cleared.
		if d := rows[valuecheck.MetricDistance]; d.Verdict != "" || d.ReviewState != "" {
			t.Fatalf("stale verdict kept: %s %q", d.Verdict, d.ReviewState)
		}
		// The re-evaluation after the stream replacement decides again.
		e.apply(id, TotalsOptions{})
		if d := e.rows(id)[valuecheck.MetricDistance]; d.Decision != nil || d.Verdict != valuecheck.VerdictPlausible {
			t.Fatalf("re-evaluated: %s %s", vtDecision(d), d.Verdict)
		}
	})

	t.Run("fill missing only fills absent file values", func(t *testing.T) {
		id := e.activity(vtAct{})
		f := vtPlausible(ref)
		f.ElevationGainM, f.ElevationLossM, f.MaxSpeedMS = nil, nil, nil
		e.apply(id, TotalsOptions{File: f})
		other := vtFile(1, 111, 99, 2)
		other.Origins = model.TotalsOrigins{}
		e.apply(id, TotalsOptions{File: other, FillMissingOnly: true})
		rows, c := e.rows(id), e.cols(id)
		if !vtNear(rows[valuecheck.MetricDistance].FileValue, ref.GPS) || !vtNear(c.DistanceM, ref.GPS) {
			t.Fatalf("distance overwritten")
		}
		el := rows[valuecheck.MetricElevation]
		if !vtNear(el.FileValue, 111) || !vtNear(el.FileLossValue, 99) || el.FileOrigin != model.OriginDeviceSession {
			t.Fatalf("elevation not filled: %v %v %q", el.FileValue, el.FileLossValue, el.FileOrigin)
		}
		if !vtNear(rows[valuecheck.MetricDistance].FileMaxSpeedMS, 2.22) || !vtNear(rows[valuecheck.MetricDistance].FileAvgSpeedMS, 1.11) {
			t.Fatalf("speeds: %v %v", rows[valuecheck.MetricDistance].FileAvgSpeedMS, rows[valuecheck.MetricDistance].FileMaxSpeedMS)
		}
		if !vtNear(rows[valuecheck.MetricMovingTime].FileValue, ref.Moving) {
			t.Fatalf("moving overwritten")
		}
	})

	t.Run("default origins come from the file format", func(t *testing.T) {
		id := e.activity(vtAct{format: "gpx"})
		f := vtPlausible(ref)
		f.Origins = model.TotalsOrigins{Distance: model.OriginEdited}
		e.apply(id, TotalsOptions{File: f})
		rows := e.rows(id)
		if rows[valuecheck.MetricDistance].FileOrigin != model.OriginEdited || rows[valuecheck.MetricElevation].FileOrigin != model.OriginParserDerived {
			t.Fatalf("origins %q %q", rows[valuecheck.MetricDistance].FileOrigin, rows[valuecheck.MetricElevation].FileOrigin)
		}
	})

	t.Run("no file: the columns are the file values", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.exec(`UPDATE activities SET distance_m = $2, elevation_gain_m = $3, elevation_loss_m = $4, moving_time_s = $5,
		        avg_speed_ms = 1.5, max_speed_ms = 3.5 WHERE id = $1`, id, ref.GPS*0.5, ref.Gain, ref.Loss, int(ref.Moving))
		e.apply(id, TotalsOptions{})
		d := e.rows(id)[valuecheck.MetricDistance]
		if !vtNear(d.FileValue, ref.GPS*0.5) || d.FileOrigin != model.OriginDeviceSession || !vtNear(d.FileMaxSpeedMS, 3.5) || vtDecision(d) != "auto/gps" {
			t.Fatalf("row %v %q %v %s", d.FileValue, d.FileOrigin, d.FileMaxSpeedMS, vtDecision(d))
		}
	})

	t.Run("elapsed-time fallback is stored but checked as absent", func(t *testing.T) {
		id := e.activity(vtAct{})
		f := vtFile(ref.GPS, ref.Gain, ref.Loss, 3600)
		f.Origins.MovingTime = model.OriginPlatform
		f.Origins.MovingTimeIsElapsedFallback = true
		e.apply(id, TotalsOptions{File: f})
		m := e.rows(id)[valuecheck.MetricMovingTime]
		if m.Verdict != valuecheck.VerdictUnknown || !vtNear(m.FileValue, 3600) || m.FileOrigin != model.OriginPlatform ||
			m.ReasonParams[valueParamFileElapsedFallback] != 1 || m.Decision != nil {
			t.Fatalf("row %s %v %q %v", m.Verdict, m.FileValue, m.FileOrigin, m.ReasonParams)
		}
		if c := e.cols(id); c.MovingTimeS == nil || *c.MovingTimeS != 3600 {
			t.Fatalf("column %v", c.MovingTimeS)
		}
		// Re-evaluation without a file keeps treating it as absent.
		e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id)
		e.apply(id, TotalsOptions{})
		if m2 := e.rows(id)[valuecheck.MetricMovingTime]; m2.Verdict != valuecheck.VerdictUnknown || m2.Version != m.Version {
			t.Fatalf("re-evaluation: %s v%d", m2.Verdict, m2.Version)
		}
		// A real moving time from a new file clears the flag (checked: a
		// hint, without a second source).
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain, ref.Loss, ref.Moving/3)})
		if m3 := e.rows(id)[valuecheck.MetricMovingTime]; m3.Verdict != valuecheck.VerdictImpossibleUnverified || m3.ReasonParams[valueParamFileElapsedFallback] != 0 {
			t.Fatalf("after new file: %s %v", m3.Verdict, m3.ReasonParams)
		}
	})

	t.Run("derived moving time equal to the elapsed time is checked as absent", func(t *testing.T) {
		h := vtDefaultHike()
		for _, tc := range []struct {
			origin  model.TotalsOrigin
			unknown bool
		}{
			{model.OriginParserDerived, true},
			{model.OriginPlatform, true},
			{model.OriginDeviceSession, false},
		} {
			id := e.activity(vtAct{hike: h})
			f := vtFile(ref.GPS, ref.Gain, ref.Loss, float64(h.DurationS))
			f.Origins.MovingTime = tc.origin
			e.apply(id, TotalsOptions{File: f})
			m := e.rows(id)[valuecheck.MetricMovingTime]
			if (m.Verdict == valuecheck.VerdictUnknown) != tc.unknown || !vtNear(m.FileValue, float64(h.DurationS)) || m.FileOrigin != tc.origin {
				t.Fatalf("origin %s: row %s %v %q, want unknown %t", tc.origin, m.Verdict, m.FileValue, m.FileOrigin, tc.unknown)
			}
			if c := e.cols(id); c.MovingTimeS == nil || *c.MovingTimeS != float64(h.DurationS) {
				t.Fatalf("origin %s: column %v", tc.origin, c.MovingTimeS)
			}
		}
	})

	t.Run("platform elevation totals raise no hint", func(t *testing.T) {
		devA := vcDevice(t, e.ctx, e.pool, e.user)
		devB := vcDevice(t, e.ctx, e.pool, e.user)
		for _, tc := range []struct {
			origin model.TotalsOrigin
			want   valuecheck.Verdict
		}{
			{model.OriginPlatform, valuecheck.VerdictPlausible},
			{model.OriginDeviceSession, valuecheck.VerdictNotable},
		} {
			// An over-count shows only against a second source: a sibling
			// whose file confirms its recording.
			id := e.activity(vtAct{deviceID: devA})
			sib := e.activity(vtAct{deviceID: devB})
			var groupID string
			if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
				t.Fatalf("group: %v", err)
			}
			e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
			        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{id, sib})
			e.apply(sib, TotalsOptions{File: vtPlausible(ref)})
			f := vtFile(ref.GPS, ref.Gain*1.6, ref.Loss, ref.Moving)
			f.Origins.Elevation = tc.origin
			e.apply(id, TotalsOptions{File: f})
			if el := e.rows(id)[valuecheck.MetricElevation]; el.Verdict != tc.want || el.FileOrigin != tc.origin {
				t.Fatalf("origin %s: row %s %q, want %s", tc.origin, el.Verdict, el.FileOrigin, tc.want)
			}
		}
	})

	t.Run("migrated decision with unknown file value", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.exec(`UPDATE activities SET distance_m = 1234, distance_source = 'computed', avg_speed_ms = 0.5, max_speed_ms = 4 WHERE id = $1`, id)
		e.exec(`INSERT INTO activity_value_decisions (activity_id, user_id, metric, source, origin, applied_value,
		        reason_code, algorithm_version, review_state, acknowledged_at)
		        VALUES ($1, $2, 'distance', 'gps', 'user', 1234, 'migrated', 1, 'acknowledged', now())`, id, e.user)
		e.apply(id, TotalsOptions{})
		d, c := e.rows(id)[valuecheck.MetricDistance], e.cols(id)
		if vtDecision(d) != "user/gps" || d.FileValue != nil || d.FileOrigin != "" || d.Verdict != valuecheck.VerdictUnknown {
			t.Fatalf("row %s %v %q %s", vtDecision(d), d.FileValue, d.FileOrigin, d.Verdict)
		}
		if !vtNear(c.DistanceM, ref.GPS) || c.DistanceSource != "computed" {
			t.Fatalf("column %v %q", *c.DistanceM, c.DistanceSource)
		}
		// The check replaced the reason code; the marker of the carried-over
		// decision stays through further re-checks.
		if d.ReasonCode == valueReasonMigrated || d.ReasonParams[valueParamMigrated] != 1 {
			t.Fatalf("after re-check: reason %q params %v, want the check's reason with the migrated marker", d.ReasonCode, d.ReasonParams)
		}
		e.apply(id, TotalsOptions{})
		if d2 := e.rows(id)[valuecheck.MetricDistance]; d2.ReasonParams[valueParamMigrated] != 1 {
			t.Fatalf("after second re-check: params %v", d2.ReasonParams)
		}
		// Back to file while the file value is unknown: the columns stay
		// until a reprocess fills the file value. The user's own decision
		// drops the marker.
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceFile}})
		if c2 := e.cols(id); !vtNear(c2.DistanceM, ref.GPS) || c2.DistanceSource != "device" {
			t.Fatalf("column after file %v %q", *c2.DistanceM, c2.DistanceSource)
		}
		if d3 := e.rows(id)[valuecheck.MetricDistance]; d3.ReasonParams[valueParamMigrated] != 0 {
			t.Fatalf("after the user's decision: params %v, want no migrated marker", d3.ReasonParams)
		}
		// The reprocess brings the file value.
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		if c3 := e.cols(id); !vtNear(c3.DistanceM, ref.GPS) || !vtNear(c3.MaxSpeedMS, 2.22) {
			t.Fatalf("after reprocess %v %v", *c3.DistanceM, c3.MaxSpeedMS)
		}
	})
}

// --- availability, speeds, mirrors -------------------------------------------

func TestApplyActivityTotals_GroupAndAvailability(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)

	own := e.activity(vtAct{deviceID: devA})
	// The sibling recorded the same hike with a slightly longer path.
	sh := h
	sh.SpeedMS = 1.4
	sib := e.activity(vtAct{deviceID: devB, hike: sh})
	sibRef := vtReference(t, sh)
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})

	e.apply(own, TotalsOptions{File: vtPlausible(ref)})
	if _, err := e.db.ApplyActivityTotals(e.ctx, own, TotalsOptions{UserDecision: &UserDecision{
		Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup}}); !errors.Is(err, ErrInvalidValueDecision) {
		t.Fatalf("group without source activity: %v", err)
	}
	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	d, c := e.rows(own)[valuecheck.MetricDistance], e.cols(own)
	if vtDecision(d) != "user/group" || d.Decision.SourceActivityID != sib {
		t.Fatalf("group decision: %s", vtDecision(d))
	}
	if !vtNear(c.DistanceM, sibRef.GPS) || c.DistanceSource != "computed" {
		t.Fatalf("group distance %v want %v", *c.DistanceM, sibRef.GPS)
	}
	// Speeds: avg = distance / file moving time; max = own GPS speeds
	// scaled to the sibling's total.
	if !vtNear(c.AvgSpeedMS, sibRef.GPS/math.Round(ref.Moving)) {
		t.Fatalf("avg %v", *c.AvgSpeedMS)
	}
	if c.MaxSpeedMS == nil || math.Abs(*c.MaxSpeedMS-ref.GPSMaxSpeed*sibRef.GPS/ref.GPS) > 1e-9 {
		t.Fatalf("max %v want %v", c.MaxSpeedMS, ref.GPSMaxSpeed*sibRef.GPS/ref.GPS)
	}

	// The sibling is deleted: the decision stays, the file value applies.
	e.exec(`DELETE FROM activities WHERE id = $1`, sib)
	ch := e.apply(own, TotalsOptions{})
	d, c = e.rows(own)[valuecheck.MetricDistance], e.cols(own)
	if d.Decision == nil || d.Decision.Origin != valuecheck.OriginUser || d.Decision.Source != valuecheck.SourceGroup ||
		d.ReasonCode != valueReasonSourceUnavailable || d.ReviewState != valueReviewOpen {
		t.Fatalf("fallback row: %s %q %q", vtDecision(d), d.ReasonCode, d.ReviewState)
	}
	if !vtNear(c.DistanceM, ref.GPS) || c.DistanceSource != "device" || !vtNear(c.MaxSpeedMS, 2.22) || !vtNear(c.AvgSpeedMS, 1.11) || !ch.EffectiveChanged {
		t.Fatalf("fallback columns %v %q %v %v", *c.DistanceM, c.DistanceSource, *c.MaxSpeedMS, *c.AvgSpeedMS)
	}
	// Acknowledged fallback stays acknowledged on re-evaluation.
	e.exec(`UPDATE activity_value_decisions SET review_state = 'acknowledged', acknowledged_at = now() WHERE activity_id = $1 AND metric = 'distance'`, own)
	e.exec(`DELETE FROM activity_value_check_cache WHERE activity_id = $1`, own)
	e.apply(own, TotalsOptions{})
	if d = e.rows(own)[valuecheck.MetricDistance]; d.ReviewState != valueReviewAcknowledged || d.ReasonCode != valueReasonSourceUnavailable {
		t.Fatalf("acknowledged fallback: %q %q", d.ReviewState, d.ReasonCode)
	}
	// A user request for a source without candidate is refused.
	if _, err := e.db.ApplyActivityTotals(e.ctx, own, TotalsOptions{UserDecision: &UserDecision{
		Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGroup, SourceActivityID: sib}}); !errors.Is(err, ErrValueSourceUnavailable) {
		t.Fatalf("unavailable source: %v", err)
	}
}

// An independent sibling whose file confirms its own recording is the
// second source of an elevation over-count, and its file elevation is a
// candidate the user may take.
func TestApplyActivityTotals_ElevationGroup(t *testing.T) {
	e := newVTEnv(t)
	h := vtDefaultHike()
	ref := vtReference(t, h)
	devA := vcDevice(t, e.ctx, e.pool, e.user)
	devB := vcDevice(t, e.ctx, e.pool, e.user)

	own := e.activity(vtAct{deviceID: devA})
	sib := e.activity(vtAct{deviceID: devB})
	var groupID string
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING id`, e.user).Scan(&groupID); err != nil {
		t.Fatalf("group: %v", err)
	}
	e.exec(`INSERT INTO recording_group_members (group_id, activity_id, is_fused)
	        SELECT $1, m.id, false FROM unnest($2::uuid[]) AS m(id)`, groupID, []string{own, sib})

	// The sibling's file agrees with its recording.
	sibFile := vtPlausible(ref)
	sibFile.ElevationGainM, sibFile.ElevationLossM = new(ref.Gain*1.05), new(ref.Loss*1.05)
	e.apply(sib, TotalsOptions{File: sibFile})
	// The own file counts far more.
	ownFile := vtPlausible(ref)
	ownFile.ElevationGainM, ownFile.ElevationLossM = new(ref.Gain*2.5), new(ref.Loss*2.5)
	e.apply(own, TotalsOptions{File: ownFile})
	el := e.rows(own)[valuecheck.MetricElevation]
	if el.Verdict != valuecheck.VerdictNotable || el.ReasonCode != string(valuecheck.RuleElevGroupEvidence) || el.Decision != nil {
		t.Fatalf("own elevation: %s %q %s, want notable %s without a decision", el.Verdict, el.ReasonCode, vtDecision(el), valuecheck.RuleElevGroupEvidence)
	}
	if !vtNear(e.cols(own).ElevationGainM, ref.Gain*2.5) {
		t.Fatalf("own gain column %v, want the file value", *e.cols(own).ElevationGainM)
	}

	e.apply(own, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceGroup, SourceActivityID: sib}})
	el, c := e.rows(own)[valuecheck.MetricElevation], e.cols(own)
	if vtDecision(el) != "user/group" || el.Decision.SourceActivityID != sib {
		t.Fatalf("group decision: %s", vtDecision(el))
	}
	if !vtNear(c.ElevationGainM, ref.Gain*1.05) || !vtNear(c.ElevationLossM, ref.Loss*1.05) || c.ElevationSource != "recording" {
		t.Fatalf("group elevation %v/%v %q, want the sibling's file values mirrored as recording", *c.ElevationGainM, *c.ElevationLossM, c.ElevationSource)
	}

	// The sibling's file no longer agrees with its recording: the group
	// candidate is gone and the file value applies.
	sibFile.ElevationGainM = new(ref.Gain * 3)
	e.apply(sib, TotalsOptions{File: sibFile})
	e.apply(own, TotalsOptions{})
	el, c = e.rows(own)[valuecheck.MetricElevation], e.cols(own)
	if el.ReasonCode != valueReasonSourceUnavailable || !vtNear(c.ElevationGainM, ref.Gain*2.5) || c.ElevationSource != "device" {
		t.Fatalf("after the sibling changed: %q %v %q, want the source_unavailable fallback", el.ReasonCode, *c.ElevationGainM, c.ElevationSource)
	}
}

func TestApplyActivityTotals_SpeedsAndMirrors(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	t.Run("gps distance, file moving time", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		c := e.cols(id)
		if !vtNear(c.AvgSpeedMS, ref.GPS/math.Round(ref.Moving)) || !vtNear(c.MaxSpeedMS, ref.GPSMaxSpeed) {
			t.Fatalf("avg %v max %v want %v %v", *c.AvgSpeedMS, *c.MaxSpeedMS, ref.GPS/math.Round(ref.Moving), ref.GPSMaxSpeed)
		}
		if ref.GPSMaxSpeed < 1.3 || ref.GPSMaxSpeed > 3 {
			t.Fatalf("implausible reference max speed %v", ref.GPSMaxSpeed)
		}
		// Second run hits the cache; the max speed comes from its speed summary.
		var n int
		if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_value_check_cache WHERE activity_id = $1`, id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("cache rows %d %v", n, err)
		}
		ch := e.apply(id, TotalsOptions{})
		if c2 := e.cols(id); ch.EffectiveChanged || !vtNear(c2.MaxSpeedMS, ref.GPSMaxSpeed) {
			t.Fatalf("cache hit changed values: %+v %v", ch, *c2.MaxSpeedMS)
		}
	})

	t.Run("file distance, recording moving time", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtFile(ref.GPS, ref.Gain, ref.Loss, ref.Moving/3)})
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceRecording}})
		c := e.cols(id)
		if !vtNear(c.AvgSpeedMS, ref.GPS/math.Round(ref.Moving)) || !vtNear(c.MaxSpeedMS, 2.22) || c.DistanceSource != "device" {
			t.Fatalf("avg %v max %v %q", *c.AvgSpeedMS, *c.MaxSpeedMS, c.DistanceSource)
		}
	})

	t.Run("both file", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		if c := e.cols(id); !vtNear(c.AvgSpeedMS, 1.11) || !vtNear(c.MaxSpeedMS, 2.22) {
			t.Fatalf("avg %v max %v", c.AvgSpeedMS, c.MaxSpeedMS)
		}
	})

	t.Run("dem decision mirrors dem; recording unavailable while dem", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		// The stored altitude stands for elevation model altitude here
		// (ApplyDEMElevation rewrites it before the same call).
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceDEM},
			DEMStream: DEMStreamApplied})
		el, c := e.rows(id)[valuecheck.MetricElevation], e.cols(id)
		if vtDecision(el) != "user/dem" || c.ElevationSource != "dem" || !vtNear(c.ElevationGainM, ref.Gain) {
			t.Fatalf("dem: %s %q %v", vtDecision(el), c.ElevationSource, *c.ElevationGainM)
		}
		// While the altitude is DEM, recording has no candidate.
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: &UserDecision{
			Metric: valuecheck.MetricElevation, Source: valuecheck.SourceRecording}}); !errors.Is(err, ErrValueSourceUnavailable) {
			t.Fatalf("recording while dem: %v", err)
		}
		// Back to file (the switch-back re-reads the altitude afterwards).
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile}})
		el, c = e.rows(id)[valuecheck.MetricElevation], e.cols(id)
		if vtDecision(el) != "user/file" || c.ElevationSource != "device" || !vtNear(c.ElevationGainM, ref.Gain) {
			t.Fatalf("file after dem: %s %q", vtDecision(el), c.ElevationSource)
		}
		// With the file decision stored, the altitude counts as recorded
		// again and recording is offered.
		e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceRecording}})
		if el = e.rows(id)[valuecheck.MetricElevation]; vtDecision(el) != "user/recording" || e.cols(id).ElevationSource != "recording" {
			t.Fatalf("recording: %s", vtDecision(el))
		}
	})

	t.Run("invalid decisions", func(t *testing.T) {
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		for _, ud := range []UserDecision{
			{Metric: "pace", Source: valuecheck.SourceFile},
			{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceRecording},
			{Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceGPS},
			{Metric: valuecheck.MetricElevation, Source: valuecheck.SourceFile, SourceActivityID: id},
		} {
			if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: &ud}); !errors.Is(err, ErrInvalidValueDecision) {
				t.Fatalf("%+v: %v", ud, err)
			}
		}
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{SkipCheck: true, UserDecision: &UserDecision{
			Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}}); !errors.Is(err, ErrInvalidValueDecision) {
			t.Fatalf("non-file source without check: %v", err)
		}
	})

	t.Run("no GPS: distance unknown, gps unavailable", func(t *testing.T) {
		h := vtDefaultHike()
		h.NoGPS = true
		id := e.activity(vtAct{hike: h})
		e.apply(id, TotalsOptions{File: vtPlausible(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; d.Verdict != valuecheck.VerdictUnknown || d.Decision != nil {
			t.Fatalf("no gps: %s %s", d.Verdict, vtDecision(d))
		}
		if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: &UserDecision{
			Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS}}); !errors.Is(err, ErrValueSourceUnavailable) {
			t.Fatalf("gps without fixes: %v", err)
		}
	})
}

// --- review state and versions ----------------------------------------------

func TestApplyActivityTotals_ReviewAndVersion(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})

	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	d := e.rows(id)[valuecheck.MetricDistance]
	if d.ReviewState != valueReviewOpen || d.Version != 1 {
		t.Fatalf("hint: %q v%d", d.ReviewState, d.Version)
	}
	// Unchanged re-evaluation writes nothing.
	e.apply(id, TotalsOptions{})
	if d2 := e.rows(id)[valuecheck.MetricDistance]; d2.Version != 1 {
		t.Fatalf("version bumped without change: %d", d2.Version)
	}
	// The user acknowledges the hint; the same verdict stays acknowledged.
	e.exec(`UPDATE activity_value_decisions SET review_state = 'acknowledged', acknowledged_at = now(), version = version + 1
	        WHERE activity_id = $1 AND metric = 'distance'`, id)
	e.apply(id, TotalsOptions{File: vtNotableDistance(ref)})
	if d2 := e.rows(id)[valuecheck.MetricDistance]; d2.ReviewState != valueReviewAcknowledged || d2.Version != 2 {
		t.Fatalf("acknowledged: %q v%d", d2.ReviewState, d2.Version)
	}
	// A different verdict opens it again.
	e.apply(id, TotalsOptions{File: vtFile(ref.GPS*0.5, ref.Gain, ref.Loss, ref.Moving)})
	d = e.rows(id)[valuecheck.MetricDistance]
	if vtDecision(d) != "auto/gps" || d.ReviewState != valueReviewOpen || d.Version != 3 || d.AcknowledgedAt != nil {
		t.Fatalf("new verdict: %s %q v%d", vtDecision(d), d.ReviewState, d.Version)
	}
	// Plausible: nothing to review.
	e.apply(id, TotalsOptions{File: vtPlausible(ref)})
	if d = e.rows(id)[valuecheck.MetricDistance]; d.ReviewState != "" || d.Version != 4 {
		t.Fatalf("plausible: %q v%d", d.ReviewState, d.Version)
	}

	// Optimistic concurrency.
	stale := 1
	if _, err := e.db.ApplyActivityTotals(e.ctx, id, TotalsOptions{UserDecision: &UserDecision{
		Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS, IfVersion: &stale}}); !errors.Is(err, ErrValueDecisionVersion) {
		t.Fatalf("stale version: %v", err)
	}
	cur := 4
	e.apply(id, TotalsOptions{UserDecision: &UserDecision{Metric: valuecheck.MetricDistance, Source: valuecheck.SourceGPS, IfVersion: &cur}})
	if d = e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "user/gps" || d.Version != 5 || d.ReviewState != valueReviewAcknowledged {
		t.Fatalf("user gps: %s v%d %q", vtDecision(d), d.Version, d.ReviewState)
	}
	// No row yet: version 0.
	fresh := e.activity(vtAct{})
	zero := 0
	e.apply(fresh, TotalsOptions{File: vtPlausible(ref), UserDecision: &UserDecision{Metric: valuecheck.MetricMovingTime, Source: valuecheck.SourceFile, IfVersion: &zero}})
	if m := e.rows(fresh)[valuecheck.MetricMovingTime]; vtDecision(m) != "user/file" || m.Version != 1 {
		t.Fatalf("fresh: %s v%d", vtDecision(m), m.Version)
	}
}

// --- multisport -------------------------------------------------------------

func TestApplyActivityTotals_Multisport(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	parent := e.activity(vtAct{noStream: true})
	child := e.activity(vtAct{parentID: parent})
	e.exec(`UPDATE activities SET distance_m = 1 WHERE id = $1`, parent)

	ch := e.apply(parent, TotalsOptions{File: vtImpossibleDistance(ref)})
	if ch.EffectiveChanged || len(e.rows(parent)) != 0 || !vtNear(e.cols(parent).DistanceM, 1) {
		t.Fatalf("parent touched: %+v", ch)
	}

	ch = e.apply(child, TotalsOptions{File: vtImpossibleDistance(ref)})
	if ch.ParentID != parent || !ch.EffectiveChanged {
		t.Fatalf("child change %+v", ch)
	}
	if c := e.cols(parent); !vtNear(c.DistanceM, ref.GPS) {
		t.Fatalf("parent not aggregated: %v", c.DistanceM)
	}
}

// --- lock order -------------------------------------------------------------

// Concurrent ApplyActivityTotals and ReplaceStreams on one activity
// serialise on the stream lock without deadlock.
func TestApplyActivityTotals_ConcurrentWithStreamReplace(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
	pts, _ := vtDefaultHike().points()

	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			opt := TotalsOptions{}
			if i%2 == 0 {
				opt.File = vtImpossibleDistance(ref)
			}
			if _, err := e.db.ApplyActivityTotals(ctx, id, opt); err != nil {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := e.db.ReplaceStreams(ctx, id, pts); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent run: %v", err)
	}
	// The final state is consistent: one row per metric, auto gps applied.
	e.apply(id, TotalsOptions{})
	rows := e.rows(id)
	if len(rows) != 3 || vtDecision(rows[valuecheck.MetricDistance]) != "auto/gps" || !vtNear(e.cols(id).DistanceM, ref.GPS) {
		t.Fatalf("final state: %d rows, %s", len(rows), vtDecision(rows[valuecheck.MetricDistance]))
	}
	var n int
	if err := e.pool.QueryRow(e.ctx, `SELECT count(*) FROM activity_streams WHERE activity_id = $1`, id).Scan(&n); err != nil || n != len(pts) {
		t.Fatalf("stream rows %d (%v), want %d", n, err, len(pts))
	}
}

// --- pure plan ---------------------------------------------------------------

func TestPlanActivityTotals_NoCheckKeepsDecisions(t *testing.T) {
	gps := valuecheck.SourceGPS
	st := totalsState{
		Rows: map[valuecheck.Metric]valueRow{
			valuecheck.MetricDistance: {Exists: true, Decision: &valueDecision{Source: gps, Origin: valuecheck.OriginAuto},
				FileValue: new(1000.0), FileOrigin: model.OriginDeviceSession, AppliedValue: new(2000.0),
				Verdict: valuecheck.VerdictImpossible, ReviewState: valueReviewOpen, Version: 3},
		},
		Decisions: map[valuecheck.Metric]*valueDecision{valuecheck.MetricDistance: {Source: gps, Origin: valuecheck.OriginAuto}},
		File: totalsFile{
			Distance:   fileMetric{Value: new(1000.0), Origin: model.OriginDeviceSession},
			MovingTime: fileMetric{Value: new(1000.0), Origin: model.OriginDeviceSession},
		},
		Columns: totalsColumns{DistanceM: new(2000.0), MovingTimeS: new(1000.0), MaxSpeedMS: new(7.0)},
	}
	p, err := planActivityTotals(st, nil, nil, totalsSettings{AutoCorrection: true})
	if err != nil {
		t.Fatal(err)
	}
	d := p.Metrics[valuecheck.MetricDistance]
	if d.Decision == nil || !vtNear(d.Value, 2000) || d.Verdict != valuecheck.VerdictImpossible || d.Review != valueReviewOpen {
		t.Fatalf("distance plan %+v", d)
	}
	if p.NeedsStream || !vtNear(p.Columns.AvgSpeedMS, 2) || !vtNear(p.Columns.MaxSpeedMS, 7) || p.Columns.DistanceSource != "computed" {
		t.Fatalf("columns %+v needs stream %t", p.Columns, p.NeedsStream)
	}
	// Elevation had no file value and no row: it stays NULL, no stream needed.
	if e := p.Metrics[valuecheck.MetricElevation]; e.Value != nil || e.Review != "" {
		t.Fatalf("elevation plan %+v", e)
	}
	// A cache hit (result without stream) asks for the stream.
	res := &valuecheck.Result{Distance: valuecheck.MetricResult{
		Metric: valuecheck.MetricDistance, Verdict: valuecheck.VerdictImpossible, Replacement: gps,
		Eligibility: valuecheck.MetricEligibility{Status: valuecheck.EligibilityChecked},
		Candidates:  []valuecheck.Candidate{{Source: gps, Value: 2100, Quality: valuecheck.Quality{Tier: valuecheck.TierGood}}},
	}}
	p, err = planActivityTotals(st, res, nil, totalsSettings{AutoCorrection: true})
	if err != nil || !p.NeedsStream || !vtNear(p.Columns.DistanceM, 2100) {
		t.Fatalf("cache hit plan: %v needs stream %t %v", err, p.NeedsStream, p.Columns.DistanceM)
	}
}

func TestApplyActivityTotals_FileOnlyLimitsReplacedMetrics(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())
	id := e.activity(vtAct{})
	full := vtFile(ref.GPS, ref.Gain, ref.Loss, ref.Moving)
	full.AvgSpeedMS, full.MaxSpeedMS = new(1.1), new(2.2)
	e.apply(id, TotalsOptions{File: full})

	e.apply(id, TotalsOptions{File: &FileTotals{
		DistanceM: new(ref.GPS * 0.99), AvgSpeedMS: new(1.0), MaxSpeedMS: new(2.0),
		Origins: model.TotalsOrigins{Distance: model.OriginEdited},
		Only:    []valuecheck.Metric{valuecheck.MetricDistance},
	}})
	rows := e.rows(id)
	d, el, mt := rows[valuecheck.MetricDistance], rows[valuecheck.MetricElevation], rows[valuecheck.MetricMovingTime]
	if !vtNear(d.FileValue, ref.GPS*0.99) || d.FileOrigin != model.OriginEdited || !vtNear(d.FileAvgSpeedMS, 1.0) || !vtNear(d.FileMaxSpeedMS, 2.0) {
		t.Fatalf("distance row not replaced: %+v", d)
	}
	if !vtNear(el.FileValue, ref.Gain) || !vtNear(el.FileLossValue, ref.Loss) || el.FileOrigin == model.OriginEdited {
		t.Fatalf("elevation file value touched: %+v", el)
	}
	if !vtNear(mt.FileValue, ref.Moving) || mt.FileOrigin == model.OriginEdited {
		t.Fatalf("moving time file value touched: %+v", mt)
	}

	// Without distance in Only the distance file values and speeds stay.
	e.apply(id, TotalsOptions{File: &FileTotals{
		MovingTimeS: new(ref.Moving - 10),
		AvgSpeedMS:  new(9.0), MaxSpeedMS: new(9.0),
		Only: []valuecheck.Metric{valuecheck.MetricMovingTime},
	}})
	rows = e.rows(id)
	d, mt = rows[valuecheck.MetricDistance], rows[valuecheck.MetricMovingTime]
	if !vtNear(d.FileValue, ref.GPS*0.99) || !vtNear(d.FileAvgSpeedMS, 1.0) || !vtNear(d.FileMaxSpeedMS, 2.0) {
		t.Fatalf("distance file values changed by a moving-time-only call: %+v", d)
	}
	if !vtNear(mt.FileValue, ref.Moving-10) {
		t.Fatalf("moving time not replaced: %+v", mt)
	}
}

// keepsAutoDecision: an auto decision, and a device_rule decision whose
// rule is gone, stay with the switch off.
func TestKeepsAutoDecision(t *testing.T) {
	cases := []struct {
		name   string
		d      *valueDecision
		policy valuecheck.DevicePolicy
		want   bool
	}{
		{"none", nil, valuecheck.PolicyNone, false},
		{"auto", &valueDecision{Origin: valuecheck.OriginAuto}, valuecheck.PolicyNone, true},
		{"auto with rule", &valueDecision{Origin: valuecheck.OriginAuto}, valuecheck.PolicyStrict, true},
		{"device_rule without rule", &valueDecision{Origin: valuecheck.OriginDeviceRule}, valuecheck.PolicyNone, true},
		{"device_rule with rule", &valueDecision{Origin: valuecheck.OriginDeviceRule}, valuecheck.PolicyStrict, false},
		{"user", &valueDecision{Origin: valuecheck.OriginUser}, valuecheck.PolicyNone, false},
	}
	for _, c := range cases {
		if got := keepsAutoDecision(c.d, c.policy); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
