package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// --- Garmin Import Jobs ---

// CreateGarminImportJob creates a new import job row and returns the job UUID.
func (db *DB) CreateGarminImportJob(ctx context.Context, userID, sourcePath string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`INSERT INTO garmin_import_jobs (user_id, source_path, status, started_at)
		 VALUES ($1, $2, 'running', now())
		 RETURNING id`,
		userID, sourcePath,
	).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("create garmin import job: %w", err)
	}
	return id, nil
}

// GetGarminImportJob returns a job row as a generic map (for JSON serialisation).
func (db *DB) GetGarminImportJob(ctx context.Context, userID, jobID string) (map[string]any, error) {
	row := db.Pool.QueryRow(ctx,
		`SELECT id, status, total_modules, completed_modules,
		        current_module, module_results, errors, started_at, completed_at, created_at
		 FROM garmin_import_jobs
		 WHERE id = $1 AND user_id = $2`,
		jobID, userID,
	)

	return scanExportImportJob(row)
}

// UpdateGarminImportJob updates progress on a running job.
func (db *DB) UpdateGarminImportJob(ctx context.Context, jobID string, completed, total int, currentModule string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE garmin_import_jobs
		 SET completed_modules = $2, total_modules = $3, current_module = $4
		 WHERE id = $1 AND status = 'running'`,
		jobID, completed, total, importdiag.SafeProgress(currentModule),
	)
	if err != nil {
		return fmt.Errorf("update garmin import job: %w", err)
	}
	return nil
}

// UpdateGarminImportCurrentModule updates only the current_module log string (per-item progress).
func (db *DB) UpdateGarminImportCurrentModule(ctx context.Context, jobID, currentModule string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE garmin_import_jobs SET current_module = $2 WHERE id = $1 AND status = 'running'`,
		jobID, importdiag.SafeProgress(currentModule),
	)
	return err
}

// UpdateGarminImportModuleProgress updates module-level completed/total counts.
func (db *DB) UpdateGarminImportModuleProgress(ctx context.Context, jobID string, completed, total int) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE garmin_import_jobs SET completed_modules = $2, total_modules = $3, current_module = NULL WHERE id = $1 AND status = 'running'`,
		jobID, completed, total,
	)
	return err
}

// CompleteGarminImportJob ends a running job with its outcome.
func (db *DB) CompleteGarminImportJob(ctx context.Context, jobID string, outcome ImportJobOutcome) error {
	return db.completeImportJob(ctx, "garmin_import_jobs", jobID, outcome)
}

// FailGarminImportJob marks a running job as failed.
func (db *DB) FailGarminImportJob(ctx context.Context, jobID string, errs []string) error {
	return db.completeImportJob(ctx, "garmin_import_jobs", jobID, ImportJobOutcome{Failed: true, Errors: errs})
}

// ListActiveGarminImportJobs gibt laufende (und kürzlich abgeschlossene) Garmin-Import-Jobs
// im BackgroundJob-Format zurück, damit sie in der Statusleiste erscheinen.
func (db *DB) ListActiveGarminImportJobs(ctx context.Context, userID string) ([]BackgroundJob, error) {
	return db.listActiveImportJobs(ctx, userID, listedGarminImportJobsSQL, "Garmin-Import", "garmin_import")
}

// --- Garmin IDs on activities / gear ---

// SetActivityGarminID sets the garmin_activity_id on an existing activity.
// Uses COALESCE semantics: an already-set value is never overwritten.
// For an explicit overwrite (e.g. backfill of wrong IDs), use ForceSetActivityGarminID.
func (db *DB) SetActivityGarminID(ctx context.Context, activityID string, garminID int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE activities SET garmin_activity_id = COALESCE(garmin_activity_id, $2) WHERE id = $1`,
		activityID, garminID,
	)
	return err
}

// ForceSetActivityGarminID unconditionally overwrites garmin_activity_id.
// Use this only for targeted backfills where a previously stored ID is known to be wrong.
func (db *DB) ForceSetActivityGarminID(ctx context.Context, activityID string, garminID int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE activities SET garmin_activity_id = $2 WHERE id = $1`,
		activityID, garminID,
	)
	return err
}

// ActivityExistsByGarminID returns true if the user already has an activity with this Garmin ID.
func (db *DB) ActivityExistsByGarminID(ctx context.Context, userID string, garminID int64) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activities WHERE user_id = $1 AND garmin_activity_id = $2)`,
		userID, garminID,
	).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// GetActivityIDByGarminID gibt die interne ID einer Aktivität anhand der Garmin-ID zurück.
func (db *DB) GetActivityIDByGarminID(ctx context.Context, userID string, garminID int64) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM activities WHERE user_id = $1 AND garmin_activity_id = $2 LIMIT 1`,
		userID, garminID,
	).Scan(&id)
	return id, err
}

// GarminActivityStartTimes returns the start time of every activity with a
// Garmin Connect ID.
func (db *DB) GarminActivityStartTimes(ctx context.Context, userID string) (map[int64]time.Time, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT garmin_activity_id, started_at FROM activities WHERE user_id = $1 AND garmin_activity_id IS NOT NULL`, userID)
	if err != nil {
		return nil, fmt.Errorf("list garmin activity start times: %w", err)
	}
	starts := make(map[int64]time.Time)
	var garminID int64
	var startedAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&garminID, &startedAt}, func() error {
		starts[garminID] = startedAt
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list garmin activity start times: %w", err)
	}
	return starts, nil
}

// CountExistingGarminActivityIDs returns how many of the given Garmin activity IDs
// are already stored for the user. It uses a single bulk query (ANY) for efficiency.
func (db *DB) CountExistingGarminActivityIDs(ctx context.Context, userID string, garminIDs []int64) (int, error) {
	if len(garminIDs) == 0 {
		return 0, nil
	}
	var count int
	err := db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activities
		 WHERE user_id = $1 AND garmin_activity_id = ANY($2)`,
		userID, garminIDs,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count existing garmin activity ids: %w", err)
	}
	return count, nil
}

// SetUserBirthDateIfNull sets birth_date on users only when it is not already set.
// Validates YYYY-MM-DD syntax before sending to PostgreSQL so malformed input
// never echoes back in database error messages.
func (db *DB) SetUserBirthDateIfNull(ctx context.Context, userID, isoDate string) error {
	parsed, err := time.Parse("2006-01-02", isoDate)
	if err != nil {
		return errors.New("invalid birth date format")
	}
	_, err = db.Pool.Exec(ctx,
		`UPDATE users SET birth_date = $2::date WHERE id = $1 AND birth_date IS NULL`,
		userID, parsed.Format("2006-01-02"),
	)
	return err
}
