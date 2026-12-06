package handler

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMergeStreamFieldsTx_BumpsStreamsRevOnlyWhenWriting(t *testing.T) {
	pool := fusionTestPool(t)
	ctx := context.Background()
	db := &database.DB{Pool: pool}

	userID := insertTestUser(t, pool)
	targetID := insertMinimalActivity(t, db, userID)
	sourceID := insertMinimalActivity(t, db, userID)

	base := time.Now().UTC().Truncate(time.Second)
	insertStreams(t, db, targetID, []model.StreamPoint{{Time: base}, {Time: base.Add(time.Second)}})
	insertStreams(t, db, sourceID, []model.StreamPoint{
		{Time: base, HeartRate: fusionPtrI16(140)},
		{Time: base.Add(time.Second), HeartRate: fusionPtrI16(141)},
	})

	rev := func() int64 {
		var n int64
		if err := pool.QueryRow(ctx, `SELECT streams_rev FROM activities WHERE id = $1`, targetID).Scan(&n); err != nil {
			t.Fatalf("read streams_rev: %v", err)
		}
		return n
	}
	before := rev()

	run := func(fields []string) {
		t.Helper()
		if err := db.WithActivityStreamsLock(ctx, targetID, func(tx pgx.Tx) error {
			return mergeStreamFieldsTx(ctx, tx, targetID, sourceID, fields)
		}); err != nil {
			t.Fatalf("mergeStreamFieldsTx(%v): %v", fields, err)
		}
	}

	run([]string{"unknown"})
	if got := rev(); got != before {
		t.Fatalf("no field written: streams_rev = %d, want %d", got, before)
	}
	run([]string{"hr", "power"})
	if got := rev(); got != before+1 {
		t.Fatalf("fields written: streams_rev = %d, want %d (one bump per call)", got, before+1)
	}
}
