package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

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
	        (status = 'running' AND started_at > NOW() - INTERVAL '2 hours')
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
		errBytes         []byte
		startedAt        *time.Time
		completedAt      *time.Time
		createdAt        time.Time
	)

	err := row.Scan(
		&id, &status, &totalModules, &completedModules,
		&currentModule, &errBytes, &startedAt, &completedAt, &createdAt,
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
		"errors":            parsedErrors,
		"started_at":        startedAt,
		"completed_at":      completedAt,
		"created_at":        createdAt,
	}
	return result, nil
}
