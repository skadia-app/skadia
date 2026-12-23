package database

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// ImportJobOutcome is what an import job leaves behind.
type ImportJobOutcome struct {
	// Failed marks a job that achieved nothing.
	Failed bool
	// Results lists the counts per kind of item.
	Results any
	// Errors are the diagnostics; the job keeps only their safe form.
	Errors []string
}

// completeImportJob ends a running job. A job that already ended (e.g. reaped
// as interrupted) is left unchanged. table is one of the import job tables.
func (db *DB) completeImportJob(ctx context.Context, table, jobID string, outcome ImportJobOutcome) error {
	status := "completed"
	if outcome.Failed {
		status = "failed"
	}
	var results, errs []byte
	var err error
	if outcome.Results != nil {
		if results, err = json.Marshal(outcome.Results); err != nil {
			return fmt.Errorf("complete import job: marshal results: %w", err)
		}
	}
	if len(outcome.Errors) > 0 {
		if errs, err = json.Marshal(importdiag.JobErrors(outcome.Errors)); err != nil {
			return fmt.Errorf("complete import job: marshal errors: %w", err)
		}
	}
	if _, err := db.Pool.Exec(ctx,
		`UPDATE `+table+`
		 SET status = $2, current_module = NULL, completed_at = now(), module_results = COALESCE($3::jsonb, module_results), errors = $4
		 WHERE id = $1 AND status = 'running'`,
		jobID, status, results, errs,
	); err != nil {
		return fmt.Errorf("complete import job: %w", err)
	}
	return nil
}

// importJobResults returns the stored counts per kind of item. A job that has
// not ended yet and an older one have none.
func importJobResults(stored []byte) json.RawMessage {
	if !bytes.HasPrefix(stored, []byte("[")) {
		return json.RawMessage("[]")
	}
	return stored
}

// importJobTables hold the import jobs of the connected services.
var importJobTables = []string{"garmin_import_jobs", "strava_import_jobs"}

// importJobRunningSQL holds for a running import job. A job that has not ended
// after two hours no longer counts.
const importJobRunningSQL = `status='running' AND started_at > now() - interval '2 hours'`

// ImportRunning reports whether an import or a restore of the account is
// recorded as running.
func (db *DB) ImportRunning(ctx context.Context, userID string) (running bool, err error) {
	jobs := []string{`SELECT FROM background_jobs
  WHERE user_id=$1::uuid::text AND job_type IN ('data_import','komoot_import') AND ` + importJobRunningSQL}
	for _, table := range importJobTables {
		jobs = append(jobs, `SELECT FROM `+table+` WHERE user_id=$1::uuid AND `+importJobRunningSQL)
	}
	err = db.Pool.QueryRow(ctx, `SELECT EXISTS(`+strings.Join(jobs, `) OR EXISTS(`)+`)`, userID).Scan(&running)
	return running, err
}

// Import jobs of the @users that a job list may show.
var (
	listedGarminImportJobsSQL = listedImportJobsSQL("garmin_import_jobs")
	listedStravaImportJobsSQL = listedImportJobsSQL("strava_import_jobs")
)

// listedImportJobsSQL is evaluated for the constant table names above only.
func listedImportJobsSQL(table string) string {
	return `
	SELECT id, user_id, status, total_modules, completed_modules, started_at, completed_at
	FROM ` + table + `
	WHERE user_id = ANY(@users::uuid[])
	  AND (
	        (` + importJobRunningSQL + `)
	        OR (status IN ('completed', 'failed')
	            AND completed_at > NOW() - INTERVAL '5 minutes')
	      )`
}

// listActiveImportJobs returns the import jobs that listed selects as
// BackgroundJob structs.
func (db *DB) listActiveImportJobs(ctx context.Context, userID, listed, entityName, jobType string) ([]BackgroundJob, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id, status, total_modules, completed_modules, started_at, completed_at
		FROM (`+listed+`) listed
		ORDER BY started_at DESC`, pgx.StrictNamedArgs{"users": []string{userID}})
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []BackgroundJob
	for rows.Next() {
		var (
			id           string
			status       string
			totalMod     int
			completedMod int
			startedAt    time.Time
			finishedAt   *time.Time
		)
		if err := rows.Scan(&id, &status, &totalMod, &completedMod, &startedAt, &finishedAt); err != nil {
			return nil, err
		}
		en := entityName
		jobs = append(jobs, BackgroundJob{
			ID:              id,
			UserID:          userID,
			JobType:         jobType,
			EntityName:      &en,
			Status:          status,
			ProgressCurrent: int64(completedMod),
			ProgressTotal:   int64(totalMod),
			StartedAt:       startedAt,
			FinishedAt:      finishedAt,
		})
	}
	if jobs == nil {
		jobs = []BackgroundJob{}
	}
	return jobs, rows.Err()
}

// Both export job endpoints expose the same counters and safe diagnostics.
func scanExportImportJob(row pgx.Row) (map[string]any, error) {
	var (
		id               string
		status           string
		totalModules     int
		completedModules int
		currentModule    *string
		moduleResults    []byte
		errBytes         []byte
		startedAt        *time.Time
		completedAt      *time.Time
		createdAt        time.Time
	)

	err := row.Scan(
		&id, &status, &totalModules, &completedModules,
		&currentModule, &moduleResults, &errBytes, &startedAt, &completedAt, &createdAt,
	)
	if err != nil {
		return nil, fmt.Errorf("get export import job: %w", err)
	}

	var parsedErrors []string
	if len(errBytes) > 0 {
		_ = json.Unmarshal(errBytes, &parsedErrors)
		parsedErrors = importdiag.JobErrors(parsedErrors)
	}

	if currentModule != nil {
		if safe := importdiag.SafeProgress(*currentModule); safe != "" && status == "running" {
			currentModule = &safe
		} else {
			currentModule = nil
		}
	}
	result := map[string]any{
		"id":                id,
		"status":            status,
		"total_modules":     totalModules,
		"completed_modules": completedModules,
		"current_module":    currentModule,
		"module_results":    importJobResults(moduleResults),
		"errors":            parsedErrors,
		"started_at":        startedAt,
		"completed_at":      completedAt,
		"created_at":        createdAt,
	}
	return result, nil
}
