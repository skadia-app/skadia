package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TimescaleJob is one database-internal background job (compression policy,
// retention policy, ...), as shown read-only in the admin task overview.
type TimescaleJob struct {
	JobID             int32      `json:"job_id"`
	Name              string     `json:"name"`
	ScheduleIntervalS int64      `json:"schedule_interval_s"`
	NextStart         *time.Time `json:"next_start"`
	LastRunStartedAt  *time.Time `json:"last_run_started_at"`
	LastRunStatus     *string    `json:"last_run_status"`
	TotalFailures     int64      `json:"total_failures"`
	ProcName          string     `json:"proc_name"`
	HypertableName    *string    `json:"hypertable_name"`
}

// timescaleJobsQuerier is the part of a pool or transaction ListTimescaleJobs
// uses.
type timescaleJobsQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ListTimescaleJobs returns the database-internal background jobs ordered by
// job id. Without the TimescaleDB information views (extension not installed)
// it returns an empty list.
func (db *DB) ListTimescaleJobs(ctx context.Context) ([]TimescaleJob, error) {
	return listTimescaleJobs(ctx, db.Pool)
}

func listTimescaleJobs(ctx context.Context, q timescaleJobsQuerier) ([]TimescaleJob, error) {
	var present bool
	if err := q.QueryRow(ctx, `
		SELECT to_regclass('timescaledb_information.jobs') IS NOT NULL
		   AND to_regclass('timescaledb_information.job_stats') IS NOT NULL`).Scan(&present); err != nil {
		return nil, fmt.Errorf("check timescaledb job views: %w", err)
	}
	if !present {
		return []TimescaleJob{}, nil
	}
	rows, err := q.Query(ctx, `
		SELECT j.job_id,
		       j.application_name::text,
		       COALESCE(EXTRACT(EPOCH FROM j.schedule_interval)::bigint, 0),
		       COALESCE(s.next_start, j.next_start),
		       s.last_run_started_at,
		       s.last_run_status,
		       COALESCE(s.total_failures, 0),
		       j.proc_name::text,
		       j.hypertable_name::text
		  FROM timescaledb_information.jobs j
		  LEFT JOIN timescaledb_information.job_stats s ON s.job_id = j.job_id
		 ORDER BY j.job_id`)
	if err != nil {
		return nil, fmt.Errorf("list timescaledb jobs: %w", err)
	}
	defer rows.Close()
	out := []TimescaleJob{}
	for rows.Next() {
		var j TimescaleJob
		if err := rows.Scan(&j.JobID, &j.Name, &j.ScheduleIntervalS, &j.NextStart, &j.LastRunStartedAt,
			&j.LastRunStatus, &j.TotalFailures, &j.ProcName, &j.HypertableName); err != nil {
			return nil, fmt.Errorf("scan timescaledb job: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
