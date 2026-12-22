package migrations_test

import "testing"

func TestMigration_ClearAerobicDecoupling_ClearsAndQueues(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	if _, err := tx.Exec(ctx, `UPDATE activities SET aerobic_decoupling = 7.5, efficiency_factor = 1.5 WHERE id = $1`, f.activityA); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"up", "down", "up"} {
		if _, err := tx.Exec(ctx, readMigrationSQL(t, "*_clear_aerobic_decoupling."+name+".sql")); err != nil {
			t.Fatal(err)
		}
	}
	for id, wantQueued := range map[string]bool{f.activityA: true, f.activityB: false} {
		var cleared, queued bool
		if err := tx.QueryRow(ctx, `
			SELECT aerobic_decoupling IS NULL AND (id <> $2 OR efficiency_factor = 1.5),
			       EXISTS (SELECT 1 FROM activity_derived_recompute_queue q
			                WHERE q.activity_id = a.id AND q.user_id = a.user_id AND q.recompute_derived)
			  FROM activities a WHERE id = $1`, id, f.activityA).Scan(&cleared, &queued); err != nil {
			t.Fatal(err)
		}
		if !cleared || queued != wantQueued {
			t.Errorf("cleared = %v, queued = %v, want true, %v", cleared, queued, wantQueued)
		}
	}
}
