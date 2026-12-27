package testdb

import (
	"testing"
	"time"
)

// A chunk is reported as partial only with rows outside its compressed batches.
func TestChunks(t *testing.T) {
	ctx := t.Context()
	f := NewCompressedFixture(t, ctx, compressedWindowTestDB, CompressedFixtureOptions{OwnerActivities: 4})
	changed := f.streamLo.Add(time.Hour)
	if _, err := f.Pool.Exec(ctx, `INSERT INTO activity_streams (activity_id, time) VALUES ($1, $2)`, f.Owner[0], changed); err != nil {
		t.Fatal(err)
	}
	fresh := f.streamHi.Add(21 * 24 * time.Hour)
	f.AddActivity(t, ctx, f.OwnerID, fresh, 5)

	check := func(stage string, partial, uncompressed int) {
		t.Helper()
		var gotPartial, gotUncompressed, full int
		for _, c := range f.chunks(t, ctx, f.Pool, "activity_streams") {
			switch {
			case c.Partial:
				gotPartial++
				if !c.Contains(changed) || c.BatchTable == "" {
					t.Errorf("%s: unexpected partial chunk %+v", stage, c)
				}
			case c.BatchTable == "":
				gotUncompressed++
				if !c.Contains(fresh) {
					t.Errorf("%s: unexpected uncompressed chunk %+v", stage, c)
				}
			default:
				full++
			}
		}
		if gotPartial != partial || gotUncompressed != uncompressed || full == 0 {
			t.Errorf("%s: %d partial, %d uncompressed and %d compressed chunks, want %d, %d and some",
				stage, gotPartial, gotUncompressed, full, partial, uncompressed)
		}
	}
	check("after new rows", 1, 1)
	f.recompressPartial(t, ctx, "activity_streams")
	check("after recompressing", 0, 1)
	f.Compress(t, ctx)
	check("after compressing", 0, 0)
}
