package automation

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type ruleQueryCounts struct{ all, inputs, zones atomic.Int64 }

func (c *ruleQueryCounts) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	c.all.Add(1)
	if strings.Contains(d.SQL, "SELECT a.id, a.bounded, a.stream_time_min") {
		c.zones.Add(1)
	}
	if strings.Contains(d.SQL, "a.id, a.user_id,") && strings.Contains(d.SQL, "activity_climbs") ||
		strings.Contains(d.SQL, "FROM activity_sensors s") || strings.Contains(d.SQL, "FROM segment_efforts") {
		c.inputs.Add(1)
	}
	return ctx
}
func (*ruleQueryCounts) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Run with -benchtime=1x on the per-worktree database. Each iteration starts
// with private activities so it includes writes and reconciliation.
func BenchmarkRuleApplication(b *testing.B) {
	for _, n := range []int{200, 500, 5000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.StopTimer()
			ctx := b.Context()
			window := testdb.CompressedWindowAutomation
			f := testdb.NewCompressedFixture(b, ctx, window, testdb.CompressedFixtureOptions{OwnerActivities: 6})
			for len(f.Owner) < n {
				start := window.Start.Add(45*24*time.Hour + time.Duration(len(f.Owner))*time.Minute)
				f.Owner = append(f.Owner, f.AddActivity(b, ctx, f.OwnerID, start, 60))
			}
			if _, err := f.Pool.Exec(ctx, `UPDATE activities a SET has_gps=true,stream_time_min=s.lo,stream_time_max=s.hi,stream_time_rev=streams_rev
 FROM (SELECT activity_id,min(time) lo,max(time) hi FROM activity_streams WHERE activity_id=ANY($1::uuid[]) GROUP BY activity_id) s WHERE a.id=s.activity_id`, f.Owner); err != nil {
				b.Fatal(err)
			}
			f.Compress(b, ctx)
			cfg, err := pgxpool.ParseConfig(testdb.RequireSafeDSN(b))
			if err != nil {
				b.Fatal(err)
			}
			counts := &ruleQueryCounts{}
			cfg.ConnConfig.Tracer = counts
			pool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				b.Fatal(err)
			}
			defer pool.Close()
			db := &database.DB{Pool: pool}
			rule, err := db.CreateRule(ctx, f.OwnerID, &model.AutomationRuleCreate{Name: "Dwell", TriggerEvent: "on_manual_apply", ConditionsLogic: "or",
				Conditions: json.RawMessage(`[
  {"field":"geofence","op":"eq","value":{"shape":"circle","check":"dwell","mode":"inside","min_dwell_s":0,"lat":-47.6,"lon":-132.4,"radius_m":500}},
  {"field":"geofence","op":"eq","value":{"shape":"circle","check":"dwell","mode":"inside","min_dwell_s":30,"lat":-47.5,"lon":-132.4,"radius_m":200}}
 ]`),
				Actions: json.RawMessage(`[{"action":"set_visibility","params":{"visibility":"public"}}]`)})
			if err != nil {
				b.Fatal(err)
			}
			var peak uint64
			for i := range b.N {
				if _, err := pool.Exec(ctx, `UPDATE activities SET visibility='private' WHERE user_id=$1`, f.OwnerID); err != nil {
					b.Fatal(err)
				}
				id, err := db.InsertBackgroundJob(ctx, f.OwnerID, "apply_rules", nil, nil, int64(n))
				if err != nil {
					b.Fatal(err)
				}
				job := RuleApplication{UserID: f.OwnerID, JobID: id, IDs: f.Owner, Rules: []model.AutomationRule{*rule}, Reconciler: &activitysync.Reconciler{DB: db}}
				counts.all.Store(0)
				counts.inputs.Store(0)
				counts.zones.Store(0)
				stop := make(chan struct{})
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					ticker := time.NewTicker(20 * time.Millisecond)
					defer ticker.Stop()
					for {
						var memory runtime.MemStats
						runtime.ReadMemStats(&memory)
						peak = max(peak, memory.HeapAlloc)
						select {
						case <-stop:
							return
						case <-ticker.C:
						}
					}
				}()
				b.StartTimer()
				err = job.run(ctx)
				b.StopTimer()
				close(stop)
				<-finished
				if err != nil {
					b.Fatal(err)
				}
				b.ReportMetric(float64(counts.all.Load()), "queries/op")
				b.ReportMetric(float64(counts.inputs.Load()), "loader-queries/op")
				b.ReportMetric(float64(counts.zones.Load()), "geofence-queries/op")
				if counts.zones.Load() != int64(2*((n+ruleBatchSize-1)/ruleBatchSize)) {
					b.Fatalf("unexpected zone query count %d", counts.zones.Load())
				}
				b.ReportMetric(float64(peak)/1048576, "peak-heap-MiB")
				if counts.inputs.Load() != int64(3*((n+ruleBatchSize-1)/ruleBatchSize)) {
					b.Fatalf("unexpected input queries: %d", counts.inputs.Load())
				}
				got, err := db.GetRule(ctx, rule.ID, f.OwnerID)
				if err != nil {
					b.Fatal(err)
				}
				if got.LastMatchedCount != n || got.TimesApplied != (i+1)*n {
					b.Fatalf("matches=%d applied=%d want %d", got.LastMatchedCount, got.TimesApplied, n)
				}
				if err := db.CompleteBackgroundJob(ctx, id, false, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
