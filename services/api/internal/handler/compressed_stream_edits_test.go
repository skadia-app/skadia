package handler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// TestStreamEdits_CompressedChunks_TouchOnlyTargetActivity runs the editor's
// GPS and heart-rate updates and stream field merges more than five times on
// one connection over compressed chunks. Each update may decompress only the
// target activity's rows; the rows of all other activities stay compressed.
// See database.ConfigureStreamUpdateTx.
func TestStreamEdits_CompressedChunks_TouchOnlyTargetActivity(t *testing.T) {
	testdb.ForEachPlanCacheMode(t, func(t *testing.T, planCacheMode string) {
		ctx := context.Background()
		f := testdb.NewCompressedFixture(t, ctx, testdb.CompressedWindowHandler,
			testdb.CompressedFixtureOptions{OwnerActivities: 8, ForeignActivities: 8})
		db := &database.DB{Pool: testdb.SmallPool(t, 1, planCacheMode)}
		h := &Handler{DB: db}

		untouchedAfter := func(i int) []string {
			return append(append([]string{}, f.Foreign...), f.Owner[i+1:]...)
		}
		editPoints := func(t *testing.T, id string) []editor.StreamPoint {
			t.Helper()
			points, err := db.GetStreamPoints(ctx, id)
			if err != nil {
				t.Fatalf("GetStreamPoints: %v", err)
			}
			out := make([]editor.StreamPoint, 3)
			for j := range out {
				out[j] = editor.StreamPoint{Time: points[j].Time, HeartRate: points[j].HeartRate, Lat: points[j].Lat, Lng: points[j].Lng}
			}
			return out
		}
		countRows := func(t *testing.T, sql string, args ...any) int {
			t.Helper()
			var n int
			if err := f.Pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
				t.Fatalf("read back: %v", err)
			}
			return n
		}

		for i, id := range f.Owner {
			f.Compress(t, ctx)
			original := editPoints(t, id)
			modified := make([]editor.StreamPoint, len(original))
			copy(modified, original)
			hr := int16(199)
			for j := range modified {
				modified[j].HeartRate = &hr
			}
			if err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
				return h.applyHREditsToStreams(ctx, tx, id, original, modified)
			}); err != nil {
				t.Fatalf("applyHREditsToStreams #%d: %v", i+1, err)
			}
			stage := fmt.Sprintf("HR edit #%d", i+1)
			if n := countRows(t, `SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND heart_rate = 199`, id); n != 3 {
				t.Fatalf("%s: %d edited points, want 3", stage, n)
			}
			f.AssertForeignCompressed(t, ctx, stage, untouchedAfter(i))
		}

		for i, id := range f.Owner {
			f.Compress(t, ctx)
			original := editPoints(t, id)
			modified := make([]editor.StreamPoint, len(original))
			copy(modified, original)
			lat, lng := -47.0, -132.0
			for j := range modified {
				modified[j].Lat, modified[j].Lng = &lat, &lng
			}
			var changed bool
			err := db.WithActivityStreamsLock(ctx, id, func(tx pgx.Tx) error {
				var err error
				changed, err = h.applyGPSEditsToStreams(ctx, tx, id, original, modified)
				return err
			})
			if err != nil || !changed {
				t.Fatalf("applyGPSEditsToStreams #%d: changed %v, err %v", i+1, changed, err)
			}
			stage := fmt.Sprintf("GPS edit #%d", i+1)
			if n := countRows(t, `SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND lat = -47.0 AND lng = -132.0`, id); n != 3 {
				t.Fatalf("%s: %d edited points, want 3", stage, n)
			}
			f.AssertForeignCompressed(t, ctx, stage, untouchedAfter(i))
		}

		// Merge heart rate into each owner activity from a source activity
		// recorded at the same timestamps with a different heart rate.
		sources := make([]string, len(f.Owner))
		for i, target := range f.Owner {
			var start time.Time
			if err := f.Pool.QueryRow(ctx, `SELECT started_at FROM activities WHERE id = $1`, target).Scan(&start); err != nil {
				t.Fatalf("read target start: %v", err)
			}
			sources[i] = f.AddActivity(t, ctx, f.ForeignID, start, testdb.CompressedRowsPerActivity)
			if _, err := f.Pool.Exec(ctx, `UPDATE activity_streams SET heart_rate = 77 WHERE activity_id = $1`, sources[i]); err != nil {
				t.Fatalf("prepare merge source: %v", err)
			}
		}
		for i, target := range f.Owner {
			f.Compress(t, ctx)
			if err := db.WithActivityStreamsLock(ctx, target, func(tx pgx.Tx) error {
				return mergeStreamFieldsTx(ctx, tx, target, sources[i], []string{"hr"})
			}); err != nil {
				t.Fatalf("mergeStreamFieldsTx #%d: %v", i+1, err)
			}
			stage := fmt.Sprintf("merge #%d", i+1)
			if n := countRows(t, `SELECT count(*) FROM activity_streams WHERE activity_id = $1 AND heart_rate = 77`, target); n != testdb.CompressedRowsPerActivity {
				t.Fatalf("%s: %d merged points, want %d", stage, n, testdb.CompressedRowsPerActivity)
			}
			f.AssertForeignCompressed(t, ctx, stage, append(untouchedAfter(i), sources...))
		}
	})
}
