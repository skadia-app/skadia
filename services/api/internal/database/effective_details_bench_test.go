package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// BenchmarkEffectiveDetails50k measures the read paths that adjust details
// to the effective values on a synthetic 50 000-point hike with 10 tiling
// device laps and 10 splits: the stored rows (raw), the effective variant
// for a file distance (fast path: one source query on top) and for a gps
// distance (derived path), and the session grade overlay of the activity
// detail (sources plus EffectiveSessionGradeStats).
//
//	scripts/test_db.sh run -- go test ./internal/database/ -run '^$' -bench EffectiveDetails50k -benchtime 20x
func BenchmarkEffectiveDetails50k(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &DB{Pool: pool}
	user := benchUser(b, ctx, pool)

	const n, parts = 50_000, 10
	hike := vtHike{DurationS: n, SpeedMS: 1.3, ClimbM: 900, StopFrom: 20_000, StopS: 1800}
	ref := vtReference(b, hike)
	pts, _ := hike.points()
	insert := func(file *FileTotals) string {
		b.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
			VALUES ($1, 'hiking', $2, $3, $4, 'fit') RETURNING id`, user, vtStart, vtStart.Add(n*time.Second), n).Scan(&id); err != nil {
			b.Fatalf("insert activity: %v", err)
		}
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			b.Fatalf("insert streams: %v", err)
		}
		const partS = n / parts
		laps := make([]model.LapRecord, parts)
		splits := make([]model.SplitRecord, parts)
		for i := range parts {
			a, z := pts[i*partS], pts[min((i+1)*partS, n)]
			d := *z.DistanceM - *a.DistanceM
			laps[i] = model.LapRecord{ID: uuid.NewString(), MessageIndex: i, StartTime: a.Time, EndTime: z.Time,
				TotalElapsedTimeS: partS, TotalTimerTimeS: partS, TotalMovingTimeS: partS,
				TotalDistanceM: d, AvgSpeedMS: d / partS, MaxSpeedMS: 1.5}
			splits[i] = model.SplitRecord{MessageIndex: i, SplitType: "active", StartTime: a.Time, EndTime: z.Time,
				TotalElapsedTimeS: partS, TotalTimerTimeS: partS, TotalMovingTimeS: partS,
				TotalDistanceM: d, AvgSpeedMS: d / partS, MaxSpeedMS: 1.5}
		}
		d := &model.ActivityData{Laps: laps, Splits: splits}
		write, err := db.ReplaceRecordingRows(ctx, user, id, d, d, RecordingRows{Details: true})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := db.ApplyActivityTotals(ctx, id, TotalsOptions{File: file, Recording: write}); err != nil {
			b.Fatalf("ApplyActivityTotals: %v", err)
		}
		return id
	}

	for _, c := range []struct {
		name string
		file *FileTotals
	}{{"file", vtPlausible(ref)}, {"gps", vtImpossibleDistance(ref)}} {
		id := insert(c.file)
		derived := c.name == "gps"
		b.Run(c.name+"/laps_raw", func(b *testing.B) {
			for b.Loop() {
				if laps, err := db.GetLaps(ctx, id); err != nil || len(laps) != parts {
					b.Fatalf("GetLaps: %v %d", err, len(laps))
				}
			}
		})
		b.Run(c.name+"/laps", func(b *testing.B) {
			for b.Loop() {
				laps, fields, err := db.GetEffectiveLaps(ctx, id)
				if err != nil || len(laps) != parts || derived != (fields != nil) {
					b.Fatalf("GetEffectiveLaps: %v %d %v", err, len(laps), fields)
				}
			}
		})
		b.Run(c.name+"/splits_raw", func(b *testing.B) {
			for b.Loop() {
				splits, err := db.GetSplits(ctx, id)
				if err != nil || len(splits) != parts {
					b.Fatalf("GetSplits: %v %d", err, len(splits))
				}
				if _, err := db.GetSplitSummaries(ctx, id); err != nil {
					b.Fatalf("GetSplitSummaries: %v", err)
				}
			}
		})
		b.Run(c.name+"/splits", func(b *testing.B) {
			for b.Loop() {
				splits, _, fields, err := db.GetEffectiveSplits(ctx, id)
				if err != nil || len(splits) != parts || derived != (fields != nil) {
					b.Fatalf("GetEffectiveSplits: %v %d %v", err, len(splits), fields)
				}
			}
		})
		b.Run(c.name+"/grade_overlay", func(b *testing.B) {
			for b.Loop() {
				srcs, err := LoadEffectiveStreamSources(ctx, pool, []string{id})
				if err != nil {
					b.Fatalf("LoadEffectiveStreamSources: %v", err)
				}
				if _, err := db.EffectiveSessionGradeStats(ctx, srcs[id]); err != nil {
					b.Fatalf("EffectiveSessionGradeStats: %v", err)
				}
			}
		})
	}
}
