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
	"github.com/skadia-app/skadia/services/api/internal/migrate"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// exitIfMaintenanceMode stops the startup through exit while the
// maintenance mode flag is set (or cannot be read).
func exitIfMaintenanceMode(ctx context.Context, pool *pgxpool.Pool, exit func(int)) {
	if maintenanceMode(ctx, pool) {
		exit(1)
	}
}

// maintenanceMode logs and reports whether the maintenance mode flag is set
// or cannot be read.
func maintenanceMode(ctx context.Context, pool *pgxpool.Pool) bool {
	var maintenanceValue string
	var maintenanceSetAt time.Time
	err := pool.QueryRow(ctx,
		`SELECT value, set_at FROM system_flags WHERE key = 'maintenance_mode' AND expires_at > NOW()`).Scan(&maintenanceValue, &maintenanceSetAt)
	if err == nil {
		slog.Error("the database is in maintenance mode",
			"reason", maintenanceValue,
			"set_at", maintenanceSetAt,
			"help", "Complete the storage migration or see docs for recovery steps")
		return true
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "42P01" {
		return false
	}
	slog.Error("failed to check maintenance mode", "error", err)
	return true
}

// setUpSchema applies the migrations, which also create the roles and apply
// the access rules. It logs the failing step.
func setUpSchema(ctx context.Context, db *database.DB, serverLogins bool) bool {
	ctx = dbaccount.Setup(ctx)
	if maintenanceMode(ctx, db.Pool) {
		return false
	}
	run := migrate.Run
	if serverLogins {
		run = migrate.RunWithServerLogins
	}
	if err := run(ctx, db.Pool); err != nil {
		slog.Error("failed to run migrations", "error", err)
		return false
	}
	return true
}

// openRuntime opens the connections with identities, after the check that the
// database is ready for them. It logs the failing step.
func openRuntime(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if err := migrate.CheckStart(dbaccount.Setup(ctx), db.Pool); err != nil {
		slog.Error("the database is not ready for connections with identities, server cannot start",
			"error", err,
			"help", "Resolve the problems, or start with SKADIA_ACCOUNT_MODE=off as before.")
		return false
	}
	return startRuntime(ctx, db, cfg)
}

// checkServerLogin is the check of openRuntime for a server with a login of
// its own, which learns nothing about the database in any other way.
func checkServerLogin(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if err := migrate.CheckServerLogin(dbaccount.Setup(ctx), db.Pool, cfg.DevAuth); err != nil {
		slog.Error("the database is not ready for this server, server cannot start", "error", err,
			"help", `The setup prepares the database and its logins. Run "api setup" with the settings of this server.`)
		return false
	}
	return true
}

func startRuntime(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if err := db.StartRuntime(ctx, cfg.Database.Server, cfg.Database.Maps); err != nil {
		slog.Error("failed to open runtime pools", "error", err)
		return false
	}
	return true
}

// setUpInstallation is the whole setup of the database for "api setup": the
// schema and the steps of prepareInstallation. A server starting next to it
// does the same steps under the same locks. Like a server, it looks for
// maintenance again after the migrations: it may have waited for their lock.
func setUpInstallation(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if cfg.Database.OwnLogins() {
		if err := database.CheckServerLogins(cfg.Database.Setup, cfg.Database.Server, cfg.Database.Maps, cfg.Database.ML); err != nil {
			slog.Error("the logins of the server are not configured correctly", "error", err)
			return false
		}
	}
	return setUpSchema(ctx, db, cfg.Database.OwnLogins()) && !maintenanceMode(dbaccount.Setup(ctx), db.Pool) && prepareInstallation(ctx, db, cfg)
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
	if cfg.Database.Tiles == "" {
		slog.Info("TILES_DATABASE_URL not set; the API does not manage the tile server role password")
	} else if database.TilesPasswordMatchesOwner(cfg.Database.Setup, cfg.Database.Tiles) {
		slog.Error("the tile server requires its own password. Run scripts/setup.sh or set TILES_DB_PASSWORD")
		return false
	} else if applied, err := db.EnsureTilesRolePassword(ctx, cfg.Database.Tiles); err != nil {
		slog.Error("failed to set the tile server role password; the tile server cannot log in", "role", db.TilesRoleName(), "error", err)
	} else if !applied {
		slog.Warn("TILES_DATABASE_URL does not name the tile server role with a password; no role password was changed", "role", db.TilesRoleName())
	}

	if cfg.Database.OwnLogins() {
		if err := db.EnsureServerLoginPasswords(ctx, cfg.Database.Server, cfg.Database.Maps, cfg.Database.ML); err != nil {
			slog.Error("the server cannot log in with its own logins", "error", err)
			return false
		}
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

// openReadonly opens the read-only login for a server that cannot repair it.
func openReadonly(ctx context.Context, db *database.DB, cfg *config.Config) bool {
	if cfg.Database.Readonly == "" {
		return true
	}
	if err := db.OpenReadonly(ctx, cfg.Database.Readonly); err != nil {
		slog.Error("failed to connect to readonly database", "error", err, "help", "Check READONLY_DATABASE_URL. "+db.ReadonlyAccessHelp())
		return false
	}
	return true
}

// prepareReadonly opens the read-only login and sets its password only when
// the database refuses the configured one.
func prepareReadonly(ctx, readerCtx context.Context, db *database.DB, cfg *config.Config) bool {
	if cfg.Database.Readonly != "" {
		help := "Check READONLY_DATABASE_URL. " + db.ReadonlyAccessHelp()
		if err := db.OpenReadonly(readerCtx, cfg.Database.Readonly); err != nil {
			if !database.IsReadonlyAuthError(err) {
				slog.Error("failed to connect to readonly database", "error", err, "help", help)
				return false
			}
			slog.Warn("readonly database connection failed; synchronizing the readonly role password and retrying", "error", err)
			if syncErr := db.EnsureReadonlyRolePassword(ctx, cfg.Database.Readonly); syncErr != nil {
				slog.Error("failed to synchronize readonly database role", "error", syncErr, "help", help)
				return false
			}
			if retryErr := db.OpenReadonly(readerCtx, cfg.Database.Readonly); retryErr != nil {
				slog.Error("failed to connect to readonly database", "error", retryErr, "help", help)
				return false
			}
		}
	} else {
		slog.Warn("READONLY_DATABASE_URL is not configured; most assistant tools that read account data report that they are not available, including SQL and previews, and so do the changes that need such a read first")
	}

	return true
}
