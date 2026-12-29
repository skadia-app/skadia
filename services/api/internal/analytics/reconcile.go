package analytics

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/event"
)

// ReconcileReadiness finds active users (last_login_at within 14 days) whose
// readiness cache entry is missing or older than 24 hours, and publishes an
// analytics invalidate event for each so the ML worker recomputes their score.
//
// To prevent NATS backlog spikes on large deployments, the function:
//   - limits each run to at most cfg.MaxPerRun users (oldest stale first),
//     logging a notice when the cap is reached so callers know to continue on
//     the next tick; and
//   - sleeps cfg.PublishDelay between consecutive publishes (not after the last
//     one), making the effective publish rate ~1/delay (default ~100 msg/s).
//
// The DB cursor is closed before the rate-limit sleep loop begins — no pool
// connection is held open during the inter-publish sleeps.
//
// Per-user publish failures are logged but do not abort the batch; an aggregate
// error is returned if any user failed.
func ReconcileReadiness(ctx context.Context, db *database.DB, pub event.AnalyticsInvalidator) error {
	cfg := LoadReconcileConfig()

	// Select the stalest users first so progress is deterministic across ticks.
	const due = `
		SELECT u.id::text
		  FROM users u
		 WHERE u.last_login_at > NOW() - interval '14 days'
		   AND NOT EXISTS (
		       SELECT 1 FROM analytics_cache c
		        WHERE c.user_id = u.id
		          AND c.cache_key = 'readiness'
		          AND c.computed_at > NOW() - interval '24 hours'
		   )`
	rows, err := db.Pool.Query(dbaccount.System(ctx, dbaccount.Upkeep), due+" ORDER BY u.last_login_at ASC, u.id LIMIT $1", cfg.MaxPerRun)
	if err != nil {
		return fmt.Errorf("reconcile readiness: query: %w", err)
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	paced := false
	count, err := db.RunUserWork(ctx, users, func(account context.Context, id string) (bool, error) {
		if paced && cfg.PublishDelay > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(cfg.PublishDelay):
			}
		}
		paced = false
		var stale bool
		if err := db.Pool.QueryRow(account, "SELECT EXISTS ("+due+" AND u.id=$1)", id).Scan(&stale); err != nil || !stale {
			return false, err
		}
		if err := pub.PublishAnalyticsInvalidate(id); err != nil {
			slog.Error("reconcile readiness: publish failed", "user_id", id, "error", err)
			return false, err
		}
		paced = true
		return true, nil
	})
	if len(users) == cfg.MaxPerRun {
		slog.Info("reconcile readiness: limited per run, will resume next tick", "published", count, "limit", cfg.MaxPerRun)
	}
	if err != nil {
		slog.Error("reconcile readiness: completed with errors", "published", count, "error", err)
	} else if len(users) < cfg.MaxPerRun {
		slog.Info("reconcile readiness: completed", "published", count)
	}
	return err
}
