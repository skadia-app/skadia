package migrations_test

import (
	"fmt"
	"testing"
)

func TestMigration_QueuePowerRecompute_QueuesActivitiesWithPower(t *testing.T) {
	ctx, tx := beginDerivedQueueTx(t)
	f := seedDerivedQueueFixture(t, ctx, tx)
	upSQL := readMigrationSQL(t, "*_queue_power_recompute.up.sql")
	downSQL := readMigrationSQL(t, "*_queue_power_recompute.down.sql")

	const record = `INSERT INTO best_efforts (user_id, activity_id, category, sport_group, value_numeric, achieved_at)
		SELECT user_id, id, %s, 'cycling', 0, now() FROM activities WHERE id = $1`
	for name, c := range map[string]struct {
		setup  string
		queued bool
	}{
		"average power":           {`UPDATE activities SET avg_power_w = 180 WHERE id = $1`, true},
		"maximum power":           {`UPDATE activities SET max_power_w = 400 WHERE id = $1`, true},
		"device normalized power": {`UPDATE activities SET normalized_power_w = 200 WHERE id = $1`, true},
		"own normalized power":    {`UPDATE activities SET computed_np_w = 200 WHERE id = $1`, true},
		"power record of 0 W":     {fmt.Sprintf(record, "'power_5s'"), true},
		"distance record":         {fmt.Sprintf(record, "'dist_5km'"), false},
		"no power":                {`UPDATE activities SET avg_power_w = 0 WHERE id = $1`, false},
		"failed request of a single change": {`WITH power AS (UPDATE activities SET avg_power_w = 180 WHERE id = $1 RETURNING id, user_id)
			INSERT INTO activity_derived_recompute_queue (activity_id, user_id, bulk, attempts, last_error, recheck_totals, recompute_derived)
			SELECT id, user_id, false, 3, 'failed', true, false FROM power`, true},
	} {
		t.Run(name, func(t *testing.T) {
			sp, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sp.Rollback(ctx) }()
			if _, err := sp.Exec(ctx, c.setup, f.activityA); err != nil {
				t.Fatal(err)
			}
			for _, sql := range []string{upSQL, downSQL, upSQL} {
				if _, err := sp.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			var queued, single int
			if err := sp.QueryRow(ctx, `
				SELECT count(*), count(*) FILTER (WHERE recheck_totals AND NOT bulk)
				  FROM activity_derived_recompute_queue
				 WHERE activity_id = $1 AND user_id = $2 AND recompute_derived AND attempts = 0 AND last_error IS NULL`,
				f.activityA, f.userA).Scan(&queued, &single); err != nil {
				t.Fatal(err)
			}
			if (queued == 1) != c.queued {
				t.Errorf("queued = %v, want %v", queued == 1, c.queued)
			}
			if wantSingle := name == "failed request of a single change"; (single == 1) != wantSingle {
				t.Errorf("request of a single change kept = %v, want %v", single == 1, wantSingle)
			}
		})
	}
}
