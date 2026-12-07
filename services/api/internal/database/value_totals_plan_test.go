package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// planReadOnly runs PlanActivityTotalsTx in a READ ONLY transaction.
func (e *vtEnv) planReadOnly(id string) ValueTotalsPlan {
	e.t.Helper()
	tx, err := e.pool.BeginTx(e.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck // read only
	p, err := PlanActivityTotalsTx(e.ctx, tx, id)
	if err != nil {
		e.t.Fatalf("PlanActivityTotalsTx: %v", err)
	}
	return p
}

func planDecision(d *ActivityValueDecision) string {
	if d == nil {
		return "none"
	}
	return string(d.Origin) + "/" + string(d.Source)
}

func TestPlanActivityTotalsTx(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	t.Run("new auto decision when the switch is turned on, nothing written", func(t *testing.T) {
		e.setSwitch(false)
		defer e.setSwitch(true)
		id := e.activity(vtAct{})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		before, beforeCols := e.rows(id), e.cols(id)

		e.setSwitch(true)
		p := e.planReadOnly(id)
		d := p.Metrics[valuecheck.MetricDistance]
		if !p.AutoCorrection || p.IsParent || p.Result == nil {
			t.Fatalf("plan header: %+v", p)
		}
		if planDecision(d.Stored) != "none" || planDecision(d.Decision) != "auto/gps" || d.Effective != valuecheck.SourceGPS {
			t.Fatalf("distance: stored %s planned %s effective %s", planDecision(d.Stored), planDecision(d.Decision), d.Effective)
		}
		if !vtNear(d.EffectiveValue, ref.GPS) || !vtNear(d.FileValue, ref.GPS*0.5) || d.FileOrigin != model.OriginDeviceSession {
			t.Fatalf("distance values: effective %v file %v origin %q", d.EffectiveValue, d.FileValue, d.FileOrigin)
		}
		if d.Verdict != valuecheck.VerdictImpossible || d.Review != valueReviewOpen || d.Hint != valuecheck.HintNone {
			t.Fatalf("distance verdict %s review %q hint %s", d.Verdict, d.Review, d.Hint)
		}
		for _, m := range []valuecheck.Metric{valuecheck.MetricElevation, valuecheck.MetricMovingTime} {
			if mp := p.Metrics[m]; mp.Decision != nil || mp.Verdict != valuecheck.VerdictPlausible || mp.Effective != valuecheck.SourceFile {
				t.Fatalf("%s: %s %s %s", m, planDecision(mp.Decision), mp.Verdict, mp.Effective)
			}
		}
		after, afterCols := e.rows(id), e.cols(id)
		for _, m := range valueMetrics {
			if after[m].Version != before[m].Version || vtDecision(after[m]) != vtDecision(before[m]) {
				t.Fatalf("%s row changed: v%d→v%d %s→%s", m, before[m].Version, after[m].Version, vtDecision(before[m]), vtDecision(after[m]))
			}
		}
		if !floatPtrEqual(afterCols.DistanceM, beforeCols.DistanceM) || afterCols.DistanceSource != beforeCols.DistanceSource {
			t.Fatalf("columns changed")
		}
	})

	t.Run("device rules: strict decides, trust removes the auto decision", func(t *testing.T) {
		dev := vcDevice(t, e.ctx, e.pool, e.user)
		id := e.activity(vtAct{deviceID: dev})
		e.apply(id, TotalsOptions{File: vtImpossibleDistance(ref)})
		if d := e.rows(id)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
			t.Fatalf("stored: %s", vtDecision(d))
		}

		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyTrust)
		p := e.planReadOnly(id)
		d := p.Metrics[valuecheck.MetricDistance]
		if p.RecordingDeviceID != dev || d.Policy != valuecheck.PolicyTrust {
			t.Fatalf("device %q policy %q", p.RecordingDeviceID, d.Policy)
		}
		if planDecision(d.Stored) != "auto/gps" || d.Decision != nil || d.Effective != valuecheck.SourceFile ||
			!vtNear(d.EffectiveValue, ref.GPS*0.5) || d.Hint != valuecheck.HintShown {
			t.Fatalf("trust: stored %s planned %s effective %s %v hint %s",
				planDecision(d.Stored), planDecision(d.Decision), d.Effective, d.EffectiveValue, d.Hint)
		}

		e.setRule(dev, valuecheck.MetricDistance, valuecheck.PolicyStrict)
		d = e.planReadOnly(id).Metrics[valuecheck.MetricDistance]
		if planDecision(d.Decision) != "device_rule/gps" || d.Decision.RuleDeviceID != dev {
			t.Fatalf("strict: %s rule %q", planDecision(d.Decision), d.Decision.RuleDeviceID)
		}
	})

	t.Run("multisport parent", func(t *testing.T) {
		parent := e.activity(vtAct{noStream: true})
		e.activity(vtAct{parentID: parent})
		if p := e.planReadOnly(parent); !p.IsParent || p.Metrics != nil {
			t.Fatalf("parent plan: %+v", p)
		}
	})
}

// BenchmarkApplyActivityTotals50k measures the write path on a synthetic
// 50 000-point activity (1 Hz, about 14 h): the check computed (cache
// miss), a re-evaluation with the cached result while the distance is the
// file value, and the same while an auto gps decision applies (the maximum
// speed comes from the cached speed summary; for a cached result from
// before the summary it reads the stream once). The detail read, which never writes totals, is
// measured with and without a cached result, and the loader and the check
// on their own for the split.
//
//	scripts/test_db.sh run -- go test ./internal/database/ -run '^$' -bench ApplyActivityTotals50k -benchtime 10x
func BenchmarkApplyActivityTotals50k(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &DB{Pool: pool}
	user := benchUser(b, ctx, pool)

	hike := vtHike{DurationS: 50_000, SpeedMS: 1.3, ClimbM: 900, StopFrom: 20_000, StopS: 1800}
	ref := vtReference(b, hike)
	insert := func() string {
		b.Helper()
		var id string
		start := vtStart
		end := start.Add(50_000 * time.Second)
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
			VALUES ($1, 'hiking', $2, $3, 50000, 'fit') RETURNING id`, user, start, end).Scan(&id); err != nil {
			b.Fatalf("insert activity: %v", err)
		}
		pts, _ := hike.points()
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			b.Fatalf("insert streams: %v", err)
		}
		return id
	}
	plausible := vtFile(ref.GPS, ref.Gain, ref.Loss, ref.Moving)
	impossible := vtFile(ref.GPS*0.5, ref.Gain, ref.Loss, ref.Moving)
	apply := func(id string, opt TotalsOptions) {
		if _, err := db.ApplyActivityTotals(ctx, id, opt); err != nil {
			b.Fatalf("ApplyActivityTotals: %v", err)
		}
	}
	dropCache := func(id string) {
		if _, err := pool.Exec(ctx, `DELETE FROM activity_value_check_cache WHERE activity_id = $1`, id); err != nil {
			b.Fatalf("drop cache: %v", err)
		}
	}

	b.Run("cache_miss", func(b *testing.B) {
		id := insert()
		for b.Loop() {
			b.StopTimer()
			dropCache(id)
			b.StartTimer()
			apply(id, TotalsOptions{File: plausible})
		}
	})
	b.Run("cache_hit_file", func(b *testing.B) {
		id := insert()
		apply(id, TotalsOptions{File: plausible})
		for b.Loop() {
			apply(id, TotalsOptions{})
		}
	})
	b.Run("cache_hit_gps_decision", func(b *testing.B) {
		id := insert()
		apply(id, TotalsOptions{File: impossible})
		for b.Loop() {
			apply(id, TotalsOptions{})
		}
	})
	b.Run("cache_hit_gps_decision_without_summary", func(b *testing.B) {
		id := insert()
		apply(id, TotalsOptions{File: impossible})
		for b.Loop() {
			b.StopTimer()
			if _, err := pool.Exec(ctx, `UPDATE activity_value_check_cache SET result = result - 'speeds' WHERE activity_id = $1`, id); err != nil {
				b.Fatalf("strip speeds: %v", err)
			}
			b.StartTimer()
			apply(id, TotalsOptions{})
		}
	})
	b.Run("detail_read_cache_hit", func(b *testing.B) {
		id := insert()
		apply(id, TotalsOptions{File: impossible})
		for b.Loop() {
			if _, err := db.GetActivityValueCheck(ctx, id); err != nil {
				b.Fatalf("GetActivityValueCheck: %v", err)
			}
		}
	})
	b.Run("detail_read_cache_miss", func(b *testing.B) {
		id := insert()
		apply(id, TotalsOptions{File: impossible})
		for b.Loop() {
			b.StopTimer()
			dropCache(id)
			b.StartTimer()
			if _, err := db.GetActivityValueCheck(ctx, id); err != nil {
				b.Fatalf("GetActivityValueCheck: %v", err)
			}
		}
	})
	b.Run("load_input", func(b *testing.B) {
		id := insert()
		for b.Loop() {
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				b.Fatalf("begin: %v", err)
			}
			if _, _, err := LoadValueCheckInputTx(ctx, tx, id, valuecheck.FileValues{}, false); err != nil {
				b.Fatalf("load: %v", err)
			}
			_ = tx.Rollback(ctx)
		}
	})
	b.Run("check_only", func(b *testing.B) {
		pts, _ := hike.points()
		el := float64(hike.DurationS)
		ci := valuecheck.CheckInput{Input: valuecheck.Input{Points: pts, Start: pts[0].Time, End: pts[len(pts)-1].Time}, ElapsedS: &el}
		for b.Loop() {
			valuecheck.Check(ci)
		}
	})
}

func benchUser(b *testing.B, ctx context.Context, pool *pgxpool.Pool) string {
	b.Helper()
	var userID string
	username := "value-bench-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test') RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		b.Fatalf("insert user: %v", err)
	}
	b.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return userID
}
