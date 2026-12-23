package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
		        current_module, errors, started_at, completed_at, created_at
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

// CompleteGarminImportJob marks a running job as completed, optionally recording
// non-fatal errors. A job that already ended (e.g. reaped as interrupted) is
// left unchanged.
func (db *DB) CompleteGarminImportJob(ctx context.Context, jobID string, errs []string) error {
	var errJSON []byte
	if len(errs) > 0 {
		errJSON, _ = json.Marshal(importdiag.JobErrors(errs))
	}
	_, err := db.Pool.Exec(ctx,
		`UPDATE garmin_import_jobs
		 SET status = 'completed', current_module = NULL, completed_at = now(), errors = $2
		 WHERE id = $1 AND status = 'running'`,
		jobID, errJSON,
	)
	if err != nil {
		return fmt.Errorf("complete garmin import job: %w", err)
	}
	return nil
}

// FailGarminImportJob marks a running job as failed. A job that already ended is
// left unchanged.
func (db *DB) FailGarminImportJob(ctx context.Context, jobID string, errs []string) error {
	errJSON, _ := json.Marshal(importdiag.JobErrors(errs))
	_, err := db.Pool.Exec(ctx,
		`UPDATE garmin_import_jobs
		 SET status = 'failed', current_module = NULL, completed_at = now(), errors = $2
		 WHERE id = $1 AND status = 'running'`,
		jobID, errJSON,
	)
	if err != nil {
		return fmt.Errorf("fail garmin import job: %w", err)
	}
	return nil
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

// SetGearGarminID sets the garmin_gear_id on an existing gear item.
func (db *DB) SetGearGarminID(ctx context.Context, gearID, garminGearID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE gear SET garmin_gear_id = $2 WHERE id = $1`,
		gearID, garminGearID,
	)
	return err
}

// ImportGarminGear resolves the same ordered UUID and PK candidates as
// activity linking. Keep an existing PK key usable by older exports.
// Only a specific type settles a new item's classification.
func (db *DB) ImportGarminGear(ctx context.Context, userID string, keys []string, create *model.GearCreate, retired, typeSettled bool) (string, bool, error) {
	if len(keys) == 0 || keys[0] == "" {
		return "", false, fmt.Errorf("missing gear identifier")
	}
	var id string
	created := false
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		// Serialize fallback and UUID lookups even when the keys differ.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('garmin_gear:' || $1,0))`, userID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id FROM gear WHERE user_id=$1 AND garmin_gear_id=ANY($2::text[])
			ORDER BY array_position($2::text[],garmin_gear_id) LIMIT 1`, userID, keys).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		item, err := db.CreateGearTx(ctx, tx, userID, create)
		if err != nil {
			return err
		}
		id = item.ID
		if err := tx.QueryRow(ctx, `UPDATE gear SET garmin_gear_id=$3,garmin_type_settled=$4 WHERE id=$1 AND user_id=$2 RETURNING id`, id, userID, keys[0], typeSettled).Scan(&id); err != nil {
			return err
		}
		created = true
		if retired {
			return db.UpdateGearStatusTx(ctx, tx, id, userID, "retired")
		}
		return nil
	})
	if isUniqueViolation(err, "uq_gear_garmin_id") {
		id, err = db.FindGearIDByGarminID(ctx, userID, keys[0])
		created = false
	}
	if err != nil {
		return "", false, fmt.Errorf("import gear: %w", err)
	}
	return id, created, nil
}

// FindGearIDByGarminID returns the local gear ID for a Garmin gear identifier.
func (db *DB) FindGearIDByGarminID(ctx context.Context, userID, garminGearID string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx,
		`SELECT id FROM gear WHERE user_id = $1 AND garmin_gear_id = $2 LIMIT 1`,
		userID, garminGearID,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrGearNotFound
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

// GearIDsByGarminID maps the given Garmin gear identifiers to the user's gear.
// All activities of an export share the result, never several users.
func (db *DB) GearIDsByGarminID(ctx context.Context, userID string, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := db.Pool.Query(ctx, `SELECT garmin_gear_id, id::text
		FROM gear WHERE user_id=$1 AND garmin_gear_id=ANY($2::text[])`, userID, keys)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]string)
	var key, id string
	_, err = pgx.ForEachRow(rows, []any{&key, &id}, func() error {
		ids[key] = id
		return nil
	})
	return ids, err
}

// CorrectGarminGearOnReimport updates gear from an older import once. It
// matches the entire legacy classification; the old importer supplied no
// modifiers and other switches are unrelated. A specific entry settles the type
// even when nothing changes, so a later choice of the user is final. An
// unspecific one leaves the item open for a more detailed export file.
func (db *DB) CorrectGarminGearOnReimport(
	ctx context.Context,
	userID, gearID string,
	legacyTypes []string,
	newType, newScope string,
	addElectric, specific bool,
) (corrected bool, err error) {
	legacyScopes := make([]string, len(legacyTypes))
	for i, legacyType := range legacyTypes {
		legacyScopes[i] = "other"
		if gt, ok := gear.LookupGearType(legacyType); ok && gt.Scope != "" {
			legacyScopes[i] = gt.Scope
		}
	}
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var legacy bool
		var currentType string
		err := tx.QueryRow(ctx, `
			SELECT (type,scope) IN (SELECT * FROM unnest($3::text[],$4::text[]))
			       AND NOT (modifiers ? 'is_electric'), type
			  FROM gear WHERE id=$1 AND user_id=$2 AND NOT garmin_type_settled FOR UPDATE`,
			gearID, userID, legacyTypes, legacyScopes).Scan(&legacy, &currentType)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !legacy || (newType == currentType && !addElectric) {
			if !specific {
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE gear SET garmin_type_settled=true WHERE id=$1 AND user_id=$2`, gearID, userID)
			return err
		}
		corrected = true
		_, err = tx.Exec(ctx, `
			UPDATE gear SET garmin_type_settled=$6,type=$3,scope=$4,
				modifiers=CASE WHEN $5 THEN modifiers || '{"is_electric":true}'::jsonb ELSE modifiers END
			WHERE id=$1 AND user_id=$2`, gearID, userID, newType, newScope, addElectric, specific)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("correct garmin gear on re-import: %w", err)
	}
	return corrected, nil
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
