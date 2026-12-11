package database

import (
	"context"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// decisionQueryCounter counts statements that read activity_value_decisions
// (the effective stream context query).
type decisionQueryCounter struct{ n atomic.Int64 }

func (c *decisionQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "activity_value_decisions") {
		c.n.Add(1)
	}
	return ctx
}

func (c *decisionQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func bestEffortSeconds(t *testing.T, e *vtEnv, activityID, category string) float64 {
	t.Helper()
	var v *float64
	if err := e.pool.QueryRow(e.ctx,
		`SELECT elapsed_time_s FROM best_efforts WHERE activity_id = $1 AND category = $2`,
		activityID, category).Scan(&v); err != nil || v == nil {
		t.Fatalf("best effort %s of %s: %v", category, activityID, err)
	}
	return *v
}

// RecalcAll computes a derived activity's efforts on the effective
// cumulative distance, leaves a file activity's efforts on the device
// distance and reads the stream context once for the whole run.
func TestBestEffortsRecalcAll_EffectiveDistance(t *testing.T) {
	e := newVTEnv(t)
	ref := vtReference(t, vtDefaultHike())

	// Both activities record the same path. The first reports half the
	// distance on the device (and in the file totals), so the auto
	// decision replaces it by the GPS distance; the second is plausible.
	derived := e.activity(vtAct{})
	file := e.activity(vtAct{hike: vtHike{DurationS: 3600, SpeedMS: 1.3, ClimbM: 300, StopFrom: 1500, StopS: 300, Offset: 7200}})
	for _, id := range []string{derived, file} {
		e.exec(`UPDATE activities SET sport_type = 'running' WHERE id = $1`, id)
	}
	e.exec(`UPDATE activity_streams SET distance_m = distance_m * 0.5 WHERE activity_id = $1`, derived)
	e.apply(derived, TotalsOptions{File: vtImpossibleDistance(ref)})
	e.apply(file, TotalsOptions{File: vtPlausible(ref)})
	if d := e.rows(derived)[valuecheck.MetricDistance]; vtDecision(d) != "auto/gps" {
		t.Fatalf("derived decision %s", vtDecision(d))
	}
	if d := e.rows(file)[valuecheck.MetricDistance]; vtDecision(d) != "none" && vtDecision(d) != "auto/file" {
		t.Fatalf("file decision %s", vtDecision(d))
	}

	counter := &decisionQueryCounter{}
	cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(t))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.ConnConfig.Tracer = counter
	pool, err := pgxpool.NewWithConfig(e.ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	svc := &bestefforts.Service{Store: &DB{Pool: pool}}

	if err := svc.RecalcAll(e.ctx, e.user, nil); err != nil {
		t.Fatalf("RecalcAll: %v", err)
	}
	if got := counter.n.Load(); got != 1 {
		t.Errorf("decision context queries = %d, want 1", got)
	}

	const cat = "dist_1km"
	gotDerived := bestEffortSeconds(t, e, derived, cat)
	gotFile := bestEffortSeconds(t, e, file, cat)

	// The file activity keeps its device distance: 1 km of its own path.
	// The derived one covers 1 km of the corrected distance, i.e. about
	// half the path the device distance would give.
	if gotFile <= 0 || math.Abs(gotDerived-gotFile) > 0.05*gotFile {
		t.Errorf("derived effort %.1f s vs file effort %.1f s, want equal within 5%%", gotDerived, gotFile)
	}
}
