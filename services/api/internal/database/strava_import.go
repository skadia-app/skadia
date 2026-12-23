package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"

	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// --- Strava Import Jobs ---

// CreateStravaImportJob creates a new import job row and returns the job UUID.
func (db *DB) CreateStravaImportJob(ctx context.Context, userID, sourcePath string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`INSERT INTO strava_import_jobs (user_id, source_path, status, started_at)
		 VALUES ($1, $2, 'running', now())
		 RETURNING id`,
		userID, sourcePath,
	).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("create strava import job: %w", err)
	}
	return id, nil
}

// GetStravaImportJob returns a job row as a generic map (for JSON serialisation).
func (db *DB) GetStravaImportJob(ctx context.Context, userID, jobID string) (map[string]any, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, status, total_modules, completed_modules,
		        current_module, module_results, errors, started_at, completed_at, created_at
		 FROM strava_import_jobs
		 WHERE id = $1 AND user_id = $2`,
		jobID, userID,
	)

	return scanExportImportJob(row)
}

// UpdateStravaImportJob updates progress on a running job.
func (db *DB) UpdateStravaImportJob(ctx context.Context, jobID string, completed, total int, currentModule string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE strava_import_jobs
		 SET completed_modules = $2, total_modules = $3, current_module = $4
		 WHERE id = $1 AND status = 'running'`,
		jobID, completed, total, importdiag.SafeProgress(currentModule),
	)
	if err != nil {
		return fmt.Errorf("update strava import job: %w", err)
	}
	return nil
}

// UpdateStravaImportCurrentModule updates only the current_module log string (per-item progress).
func (db *DB) UpdateStravaImportCurrentModule(ctx context.Context, jobID, currentModule string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE strava_import_jobs SET current_module = $2 WHERE id = $1 AND status = 'running'`,
		jobID, importdiag.SafeProgress(currentModule),
	)
	return err
}

// UpdateStravaImportModuleProgress updates module-level completed/total counts.
func (db *DB) UpdateStravaImportModuleProgress(ctx context.Context, jobID string, completed, total int) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE strava_import_jobs SET completed_modules = $2, total_modules = $3, current_module = NULL WHERE id = $1 AND status = 'running'`,
		jobID, completed, total,
	)
	return err
}

// CompleteStravaImportJob ends a running job with its outcome.
func (db *DB) CompleteStravaImportJob(ctx context.Context, jobID string, outcome ImportJobOutcome) error {
	return db.completeImportJob(ctx, "strava_import_jobs", jobID, outcome)
}

// ListActiveStravaImportJobs gibt laufende (und kürzlich abgeschlossene) Strava-Import-Jobs
// im BackgroundJob-Format zurück, damit sie in der Statusleiste erscheinen.
func (db *DB) ListActiveStravaImportJobs(ctx context.Context, userID string) ([]BackgroundJob, error) {
	return db.listActiveImportJobs(ctx, userID, listedStravaImportJobsSQL, "Strava-Import", "strava_import")
}

// FindActivityIDAtTime returns the ID of the activity that was running at the given time.
// Returns an empty string if no matching activity is found.
func (db *DB) FindActivityIDAtTime(ctx context.Context, userID string, ts time.Time) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM activities
			 WHERE user_id = $1
			   AND started_at <= $2::timestamptz + INTERVAL '30 minutes'
			   AND (ended_at IS NULL OR ended_at >= $2::timestamptz - INTERVAL '30 minutes')
			 ORDER BY ABS(EXTRACT(EPOCH FROM (started_at - $2)))
		 LIMIT 1`,
		userID, ts,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// FailStravaImportJob marks a running job as failed.
func (db *DB) FailStravaImportJob(ctx context.Context, jobID string, errs []string) error {
	return db.completeImportJob(ctx, "strava_import_jobs", jobID, ImportJobOutcome{Failed: true, Errors: errs})
}

// --- Strava helper methods ---

// GearIDsByName returns all confirmed gear of the account with exactly this
// name, of any scope if scope is empty. Converted gear cannot be assigned
// anymore and is left out.
func (db *DB) GearIDsByName(ctx context.Context, userID, scope, name string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id::text FROM gear WHERE user_id = $1 AND name = $2 AND ($3 = '' OR scope = $3)
		 AND `+workshop.ConfirmedSQL+` ORDER BY id`,
		userID, name, scope,
	)
	if err != nil {
		return nil, fmt.Errorf("find gear by name: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find gear by name: %w", err)
	}
	return ids, nil
}

func privacyZoneExistsByName(ctx context.Context, q rowQuerier, userID, name string) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM user_privacy_zones WHERE user_id = $1 AND name = $2)`,
		userID, name,
	).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// SetActivityStravaID links an existing activity to Strava unless it already
// is. Only this first link takes over the commute flag, in the same
// transaction: later, an unset flag can be a choice of the user.
func (db *DB) SetActivityStravaID(ctx context.Context, userID, activityID string, stravaID int64, commute bool) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		commuteSQL := ""
		if commute {
			commuteSQL = ", is_commute = true"
			// The flag also assigns its system tag.
			if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
			UPDATE activities SET strava_activity_id = $3`+commuteSQL+`
			WHERE id = $1 AND user_id = $2 AND strava_activity_id IS NULL`,
			activityID, userID, stravaID)
		return err
	})
}

// ActivityExistsByStravaID returns true if the user already has an activity with this Strava ID.
func (db *DB) ActivityExistsByStravaID(ctx context.Context, userID string, stravaID int64) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE user_id = $1 AND strava_activity_id = $2)`,
		userID, stravaID,
	).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// CountExistingStravaActivityIDs returns how many of the given Strava activity IDs
// are already stored for the user. It uses a single bulk query (ANY) for efficiency.
func (db *DB) CountExistingStravaActivityIDs(ctx context.Context, userID string, stravaIDs []int64) (int, error) {
	if len(stravaIDs) == 0 {
		return 0, nil
	}
	var count int
	err := db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activities
		 WHERE user_id = $1 AND strava_activity_id = ANY($2)`,
		userID, stravaIDs,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count existing strava activity ids: %w", err)
	}
	return count, nil
}

// GetActivityIDByStravaID gibt die interne ID einer Aktivität anhand der Strava-ID zurück.
func (db *DB) GetActivityIDByStravaID(ctx context.Context, userID string, stravaID int64) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM activities WHERE user_id = $1 AND strava_activity_id = $2 LIMIT 1`,
		userID, stravaID,
	).Scan(&id)
	return id, err
}

// GearExistsByNameForUser checks whether a gear item with the given name already exists for this user.
// Returns (exists, gearID, error).
func (db *DB) GearExistsByNameForUser(ctx context.Context, userID, name string) (bool, string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM gear WHERE user_id = $1 AND name = $2 LIMIT 1`,
		userID, name,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, id, nil
}
