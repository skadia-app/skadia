package database

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// loadChanges marks a run that writes many days, see CollectLoadChanges.
type loadChanges struct {
	// requested is set once the recompute is stored.
	requested atomic.Bool
}

type loadChangesKey struct{}

// CollectLoadChanges runs write, an import that can change the resting pulse of
// many days. The days it writes do not queue their activities. Instead, the
// training load of the whole account is recomputed once. The request is stored
// with the first change, so it survives a crash of the import: the job waits for
// the end of a running import (LoadInputsPending). The second request covers all
// changes even if the job started earlier.
func (db *DB) CollectLoadChanges(ctx context.Context, userID string, write func(context.Context) error) error {
	changes := &loadChanges{}
	err := write(context.WithValue(ctx, loadChangesKey{}, changes))
	if changes.requested.Load() {
		if err := db.RequestLoadRecompute(context.WithoutCancel(ctx), userID); err != nil {
			slog.Warn("health import: request at the end failed, the one of the first change remains", "user_id", userID, "error", err)
		}
	}
	return err
}

// writeWithLoad runs write, which stores the resting pulse of a day and reports
// whether the load of the activities of that day has to follow. Both are stored
// together.
//
// The load comes from the queue for single activities, like after a change of
// the time zone. It renews all results that depend on the recorded points; there
// is no narrower path for one activity. The queue has one entry for each activity,
// so several changes of a day do not add up. The recompute never writes a pulse.
//
// Locks are taken in the order of the account removal: activities, account,
// then the day, whose insert also locks the account.
func (db *DB) writeWithLoad(ctx context.Context, userID, day string, write func(healthWriter) (bool, error)) error {
	changes, collected := ctx.Value(loadChangesKey{}).(*loadChanges)
	if collected && changes.requested.Load() {
		_, err := write(db.Pool)
		return err
	}
	var queued int64
	var changed bool
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
		var activities []string
		if !collected {
			if activities, err = lockActivitiesAround(ctx, tx, userID, day); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `SELECT 1 FROM users WHERE id = $1 FOR KEY SHARE`, userID).Scan(nil); err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		if changed, err = write(tx); err != nil || !changed {
			return err
		}
		if collected {
			return requestLoadRecomputeTx(ctx, tx, userID)
		}
		queued, err = queueLoadOfDay(ctx, tx, userID, day, activities)
		return err
	})
	if err != nil {
		return err
	}
	if collected && changed {
		changes.requested.Store(true)
	}
	if queued > 0 {
		db.StartQueuedRecompute(ctx, userID)
	}
	return nil
}

// lockActivitiesAround locks the activities that can belong to the day in any
// time zone, and returns their IDs.
func lockActivitiesAround(ctx context.Context, tx pgx.Tx, userID, day string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1
		  AND started_at >= ($2::date - 1)::timestamp AT TIME ZONE 'UTC'
		  AND started_at < ($2::date + 2)::timestamp AT TIME ZONE 'UTC'
		ORDER BY id
		FOR KEY SHARE`, userID, day)
	if err != nil {
		return nil, fmt.Errorf("lock activities of the day: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("lock activities of the day: %w", err)
	}
	return ids, nil
}

// queueLoadOfDay queues those of the activities ids whose training load counts
// for the day. An activity whose load is not computed yet is included: an import
// may just have read the previous pulse.
func queueLoadOfDay(ctx context.Context, tx pgx.Tx, userID, day string, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	broken, err := unknownZonesOf(ctx, tx, nil, `
		SELECT timezone FROM activities WHERE id = ANY($2::uuid[]) AND timezone <> ''
		UNION SELECT timezone FROM users WHERE id = $1`, userID, ids)
	if err != nil {
		return 0, err
	}
	return enqueueDerivedRecomputeOfTx(ctx, tx, true, `
		SELECT a.id FROM activities a JOIN users u ON u.id = a.user_id
		WHERE a.user_id = $1 AND a.id = ANY($2::uuid[])
		  AND `+activityLoadDaySQL("a.started_at", "$4::text[]")+` = $3::date`, userID, ids, day, broken)
}
