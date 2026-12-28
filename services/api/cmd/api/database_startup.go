package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// exitIfMaintenanceMode stops the startup through exit while the
// maintenance mode flag is set (or cannot be read).
func exitIfMaintenanceMode(ctx context.Context, pool *pgxpool.Pool, exit func(int)) {
	var maintenanceValue string
	var maintenanceSetAt time.Time
	err := pool.QueryRow(ctx,
		`SELECT value, set_at FROM system_flags WHERE key = 'maintenance_mode' AND expires_at > NOW()`).Scan(&maintenanceValue, &maintenanceSetAt)
	if err == nil {
		slog.Error("maintenance mode active — server cannot start",
			"reason", maintenanceValue,
			"set_at", maintenanceSetAt,
			"help", "Complete the storage migration or see docs for recovery steps")
		exit(1)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return
	}
	slog.Error("failed to check maintenance mode", "error", err)
	exit(1)
}

// prepareDatabase runs after worker registration. It logs the failing step
// and leaves worker deregistration and process exit to the caller.
func prepareDatabase(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if !db.Accounts.Enabled() && !prepareInstallation(ctx, db, cfg) {
		return false
	}
	return prepareRuntime(ctx, db)
}

func prepareInstallation(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	readerCtx := ctx
	ctx = dbaccount.Setup(ctx)
	if devReconcile, err := db.ReconcileDevAuthUser(ctx, cfg.DevAuth); err != nil {
		slog.Error("failed to reconcile dev auth user", "error", err)
		return false
	} else if devReconcile != database.DevUserReconcileAbsent && devReconcile != database.DevUserReconcilePreserved {
		slog.Info("dev auth user reconciled", "dev_auth", cfg.DevAuth, "action", devReconcile)
	}
	// The tile server uses a database-specific login, which the migrations create
	// without a password. It starts only after the API is healthy, so the
	// password from TILES_DATABASE_URL is in place before its first login.
	// Tiles are optional: a failure is logged and the API keeps starting.
	if cfg.TilesDatabaseURL == "" {
		slog.Info("TILES_DATABASE_URL not set; the API does not manage the tile server role password")
	} else if database.TilesPasswordMatchesOwner(cfg.DatabaseURL, cfg.TilesDatabaseURL) {
		slog.Error("the tile server requires its own password. Run scripts/setup.sh or set TILES_DB_PASSWORD")
		return false
	} else if applied, err := db.EnsureTilesRolePassword(ctx, cfg.TilesDatabaseURL); err != nil {
		slog.Error("failed to set the tile server role password; the tile server cannot log in", "role", db.TilesRoleName(), "error", err)
	} else if !applied {
		slog.Warn("TILES_DATABASE_URL does not name the tile server role with a password; no role password was changed", "role", db.TilesRoleName())
	}

	if !prepareReadonly(ctx, readerCtx, db, cfg) {
		return false
	}

	if err := shadowfs.CanonicalizeParentTypes(ctx, db.Pool); err != nil {
		slog.Error("failed to canonicalize parent_type values", "error", err)
		return false
	}

	return true
}

func prepareRuntime(ctx context.Context, db *database.DB) bool {
	// Idempotent system-artifact backfill. Replaces the previous
	// pattern of writing a one-shot migration for each new system rule. Safe
	// to call on every startup — gated by users.system_artifacts_version
	// (per-user) and pg_try_advisory_lock(sweepAdvisoryLockKey) across pods.
	// Per-user failures log but do not abort startup.
	if err := automation.EnsureSystemArtifactsForAllUsers(ctx, db); err != nil {
		slog.Warn("system-artifacts backfill at startup failed (non-fatal)", "error", err)
	}

	// Clean up expired system_flags
	if _, err := db.Pool.Exec(dbaccount.System(ctx, dbaccount.Admin), `DELETE FROM system_flags WHERE expires_at < NOW()`); err != nil {
		slog.Warn("failed to clean up expired system_flags", "error", err)
	}

	return true
}

func prepareReadonly(ctx, readerCtx context.Context, db *database.DB, cfg *config.Config) bool {
	if cfg.ReadonlyDatabaseURL != "" {
		if err := db.OpenReadonly(readerCtx, cfg.ReadonlyDatabaseURL); err != nil {
			if !database.IsReadonlyAuthError(err) {
				slog.Error("failed to connect to readonly database", "error", err)
				return false
			}
			slog.Warn("readonly database connection failed; synchronizing the readonly role password and retrying", "error", err)
			if syncErr := db.EnsureReadonlyRolePassword(ctx, cfg.ReadonlyDatabaseURL); syncErr != nil {
				slog.Error("failed to synchronize readonly database role", "error", syncErr)
				return false
			}
			if retryErr := db.OpenReadonly(readerCtx, cfg.ReadonlyDatabaseURL); retryErr != nil {
				slog.Error("failed to connect to readonly database", "error", retryErr)
				return false
			}
		}
	} else {
		slog.Warn("READONLY_DATABASE_URL is not configured; most assistant tools that read account data report that they are not available, including SQL and previews, and so do the changes that need such a read first")
	}

	return true
}
