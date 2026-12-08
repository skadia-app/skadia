package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// importLogProcessingTimeout is how long an import_log entry may stay
// 'processing' before the cleanup marks it as an error.
const importLogProcessingTimeout = 30 * time.Minute

func runImportLogStaleCleanup(db *database.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		n, err := db.CleanupStaleProcessing(ctx, importLogProcessingTimeout)
		if err != nil {
			return fmt.Errorf("import_log stale cleanup: %w", err)
		}
		if n > 0 {
			slog.Info("import_log: cleaned stale processing entries", "count", n)
		}
		return nil
	}
}

func runPurgeDeletedUsers(db *database.DB, deleteStorage func(context.Context, string) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := db.PurgeDeletedUsers(ctx, deleteStorage); err != nil {
			return fmt.Errorf("purge deleted users: %w", err)
		}
		return nil
	}
}

// runOSMRequiredIndexes is one pass of the required OSM index maintenance.
// A run that could not start (maintenance lock held, region import running,
// schema not yet migrated) is skipped and due again after 10 minutes.
// Indexes that could not be built need an operator and fail the run.
func runOSMRequiredIndexes(pool *pgxpool.Pool) func(context.Context) error {
	return func(ctx context.Context) error {
		res, err := osm.RunRequiredIndexMaintenance(ctx, pool, func(ctx context.Context) error {
			return migrate.RequireCurrentSchema(ctx, pool)
		})
		if err != nil {
			return fmt.Errorf("required osm indexes: %w", err)
		}
		if res.Skipped != "" {
			return &tasks.SkippedError{RetryAfter: osm.RequiredIndexMaintenanceRetry, Reason: res.Skipped}
		}
		if res.Failed() {
			return fmt.Errorf("required osm indexes need an operator: failed=%d name_conflict=%d unique_violation=%d",
				res.Actions[osm.IndexFailed], res.Actions[osm.IndexNameConflict], res.Actions[osm.IndexUniqueViolation])
		}
		return nil
	}
}

// jobRetentionLockRetry is the wait when another process holds the
// retention lock (an older binary during a rolling update).
const jobRetentionLockRetry = 10 * time.Minute

// runJobRetention deletes expired finished background jobs and, with the
// general retention, disabled one-off schedules that no job row references
// any more.
func runJobRetention(db *database.DB, policy database.BackgroundJobRetention) func(context.Context) error {
	return func(ctx context.Context) error {
		deleted, ran, err := db.RunBackgroundJobRetention(ctx, policy)
		if err != nil {
			return fmt.Errorf("background job retention: %w", err)
		}
		if !ran {
			return &tasks.SkippedError{RetryAfter: jobRetentionLockRetry, Reason: "lock_busy"}
		}
		schedules, err := deleteExpiredOnceSchedules(ctx, db.Pool, policy.Days)
		if err != nil {
			return err
		}
		slog.Info("background job retention cleanup", "deleted", deleted, "once_schedules_deleted", schedules,
			"retention_days", policy.Days, "report_retention_days", policy.ReportDays)
		return nil
	}
}

// deleteExpiredOnceSchedules deletes disabled one-off schedules created by
// admins whose last activity is older than days and that no background_jobs
// row references any more. days = 0 keeps them.
func deleteExpiredOnceSchedules(ctx context.Context, pool *pgxpool.Pool, days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	tag, err := pool.Exec(ctx, `
		DELETE FROM task_schedules s
		 WHERE s.kind = 'once'
		   AND NOT s.enabled
		   AND s.builtin_key IS NULL
		   AND COALESCE(s.last_run_at, s.updated_at) < now() - make_interval(days => $1)
		   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.schedule_id = s.id)`, days)
	if err != nil {
		return 0, fmt.Errorf("delete expired one-off schedules: %w", err)
	}
	return tag.RowsAffected(), nil
}

func runShadowfsReconcile(job *shadowfs.ReconcileJob) func(context.Context) error {
	return func(ctx context.Context) error {
		result, err := job.Run(ctx, nil)
		if err != nil {
			return fmt.Errorf("shadowfs reconcile: %w", err)
		}
		slog.Info("shadowfs reconcile: run complete",
			"orphaned", result.OrphanedFiles,
			"dangling", result.DanglingRecords,
			"dangling_cleaned", result.DanglingCleaned,
			"size_fixes", result.SizeMismatches,
			"archived_cleaned", result.ArchivedCleaned,
			"temp_cleaned", result.TempCleaned,
			"duplicates", result.DuplicatePaths,
			"purging_cleaned", result.PurgingCleaned,
			"rename_fixed", result.RenameFixed,
			"orphan_warnings", result.OrphanWarnings,
			"archive_warnings", len(result.ArchiveWarnings),
		)
		return nil
	}
}

// runIdempotencyKeyCleanup deletes expired rows of both idempotency key
// tables (gear and API requests).
func runIdempotencyKeyCleanup(db *database.DB) func(context.Context) error {
	return func(ctx context.Context) error {
		var errs []error
		gear, err := db.Pool.Exec(ctx,
			`DELETE FROM gear_idempotency_keys WHERE created_at < NOW() - INTERVAL '24 hours'`)
		if err != nil {
			errs = append(errs, fmt.Errorf("gear idempotency keys: %w", err))
		}
		api, err := db.CleanupExpiredAPIIdempotencyKeys(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("api idempotency keys: %w", err))
		}
		if len(errs) == 0 && (gear.RowsAffected() > 0 || api > 0) {
			slog.Info("idempotency keys cleanup", "gear_deleted", gear.RowsAffected(), "api_deleted", api)
		}
		return errors.Join(errs...)
	}
}
