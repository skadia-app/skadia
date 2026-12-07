package database

import (
	"context"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// BenchmarkRecalcAll200 recalculates the best efforts of a user with 200
// one-hour runs at 1 Hz; every twentieth (5 %) reports half its distance on
// the device, so its distance is replaced by the GPS distance.
func BenchmarkRecalcAll200(b *testing.B) {
	pool := testdb.Open(b)
	ctx := context.Background()
	db := &DB{Pool: pool}
	user := benchUser(b, ctx, pool)

	ref := vtReference(b, vtDefaultHike())
	for i := range 200 {
		h := vtDefaultHike()
		h.Offset = i * 7200
		start := vtStart.Add(time.Duration(h.Offset) * time.Second)
		var id string
		if err := pool.QueryRow(ctx, `
			INSERT INTO activities (user_id, sport_type, started_at, ended_at, elapsed_time_s, original_file_format)
			VALUES ($1, 'running', $2, $3, $4, 'fit') RETURNING id`,
			user, start, start.Add(time.Duration(h.DurationS)*time.Second), h.DurationS).Scan(&id); err != nil {
			b.Fatalf("insert activity: %v", err)
		}
		pts, _ := h.points()
		file := vtPlausible(ref)
		if i%20 == 0 {
			for j := range pts {
				pts[j].DistanceM = new(*pts[j].DistanceM * 0.5)
			}
			file = vtImpossibleDistance(ref)
		}
		if err := db.InsertStreams(ctx, id, pts); err != nil {
			b.Fatalf("insert streams: %v", err)
		}
		if _, err := db.ApplyActivityTotals(ctx, id, TotalsOptions{File: file}); err != nil {
			b.Fatalf("ApplyActivityTotals: %v", err)
		}
	}
	var derived int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM activities WHERE user_id = $1 AND distance_source = 'computed'`, user).Scan(&derived); err != nil || derived != 10 {
		b.Fatalf("derived activities %d (%v), want 10", derived, err)
	}

	svc := &bestefforts.Service{Store: db}
	for b.Loop() {
		if err := svc.RecalcAll(ctx, user, nil); err != nil {
			b.Fatalf("RecalcAll: %v", err)
		}
	}
}
