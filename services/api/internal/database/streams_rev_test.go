package database

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func streamsRevOf(t *testing.T, db *DB, activityID string) int64 {
	t.Helper()
	var rev int64
	if err := db.Pool.QueryRow(context.Background(),
		`SELECT streams_rev FROM activities WHERE id = $1`, activityID).Scan(&rev); err != nil {
		t.Fatalf("read streams_rev: %v", err)
	}
	return rev
}

func twoPointStream(start time.Time) []model.StreamPoint {
	return []model.StreamPoint{
		fullStreamPoint2(start, 0),
		fullStreamPoint2(start.Add(time.Second), 1),
	}
}

func fullStreamPoint2(at time.Time, seed int) model.StreamPoint {
	lat, lng := rewriteTestLat+float64(seed)*0.0001, rewriteTestLng+float64(seed)*0.0001
	hr := int16(120 + seed)
	speed := 3.0 + float64(seed)
	return model.StreamPoint{Time: at, Lat: &lat, Lng: &lng, HeartRate: &hr, SpeedMS: &speed}
}

func TestStreamsRev_CountsEveryStreamRowWrite(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}
	start := time.Date(2026, 4, 3, 6, 0, 0, 0, time.UTC)
	id := insertRewriteTestActivity(t, ctx, pool, start)

	expect := func(stage string, want int64) {
		t.Helper()
		if got := streamsRevOf(t, db, id); got != want {
			t.Fatalf("%s: streams_rev = %d, want %d", stage, got, want)
		}
	}
	expect("new activity", 0)

	if err := db.InsertStreams(ctx, id, nil); err != nil {
		t.Fatalf("insert empty: %v", err)
	}
	expect("InsertStreams with no points", 0)

	if err := db.InsertStreams(ctx, id, twoPointStream(start)); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}
	expect("InsertStreams", 1)

	if err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
		return db.InsertStreamsTx(ctx, tx, id, twoPointStream(start.Add(time.Hour)))
	}); err != nil {
		t.Fatalf("InsertStreamsTx: %v", err)
	}
	expect("InsertStreamsTx", 2)

	if err := db.UpdateStreamSpeeds(ctx, id, twoPointStream(start)); err != nil {
		t.Fatalf("UpdateStreamSpeeds: %v", err)
	}
	expect("UpdateStreamSpeeds", 3)

	if err := db.UpdateStreamSpeeds(ctx, id, []model.StreamPoint{{Time: start}}); err != nil {
		t.Fatalf("UpdateStreamSpeeds without speeds: %v", err)
	}
	expect("UpdateStreamSpeeds without speeds", 3)

	// A replacement deletes and inserts: two bumps by design.
	if err := db.ReplaceStreams(ctx, id, twoPointStream(start)); err != nil {
		t.Fatalf("ReplaceStreams: %v", err)
	}
	expect("ReplaceStreams", 5)

	if err := db.ReplaceStreams(ctx, id, nil); err == nil {
		t.Fatal("ReplaceStreams(nil) on stored stream: want error")
	}
	expect("refused empty ReplaceStreams", 5)

	if _, err := db.RebuildActivityTrack(ctx, id); err != nil {
		t.Fatalf("RebuildActivityTrack: %v", err)
	}
	expect("RebuildActivityTrack (lock only)", 5)

	if err := db.DeleteStreams(ctx, id); err != nil {
		t.Fatalf("DeleteStreams: %v", err)
	}
	expect("DeleteStreams", 6)

	if err := db.DeleteStreams(ctx, id); err != nil {
		t.Fatalf("DeleteStreams on empty: %v", err)
	}
	expect("DeleteStreams without rows", 6)

	if err := db.ReplaceStreams(ctx, id, nil); err != nil {
		t.Fatalf("ReplaceStreams(nil) on empty: %v", err)
	}
	expect("ReplaceStreams empty no-op", 6)
}
