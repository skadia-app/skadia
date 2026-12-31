package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// JobSource is one of the tables a user's job list is read from.
type JobSource string

const (
	JobSourceBackground   JobSource = "background"
	JobSourceGarminImport JobSource = "garmin_import"
	JobSourceStravaImport JobSource = "strava_import"
	JobSourceSegments     JobSource = "segment_recalculation"
)

// JobSources are all sources of a user's job list.
var JobSources = []JobSource{JobSourceBackground, JobSourceGarminImport, JobSourceStravaImport, JobSourceSegments}

// ListActiveJobs returns the running and recently finished jobs of one source.
// includeSystem and hiddenTaskKeys apply to the background jobs, see
// ListActiveBackgroundJobs.
func (db *DB) ListActiveJobs(ctx context.Context, source JobSource, userID string, includeSystem bool, hiddenTaskKeys []string) ([]BackgroundJob, error) {
	switch source {
	case JobSourceBackground:
		return db.ListActiveBackgroundJobs(ctx, userID, includeSystem, hiddenTaskKeys)
	case JobSourceGarminImport:
		return db.ListActiveGarminImportJobs(ctx, userID)
	case JobSourceStravaImport:
		return db.ListActiveStravaImportJobs(ctx, userID)
	case JobSourceSegments:
		return db.ListActiveSegmentRecalculationJobs(ctx, userID)
	default:
		return nil, fmt.Errorf("unknown job source %q", source)
	}
}

// JobMarks identifies the contents of a user's job lists: the list of a
// source has changed whenever its mark has.
type JobMarks map[JobSource]string

// ListedJobMarks holds the marks of several job owners.
type ListedJobMarks map[string]JobMarks

// listedJobMarksSQL marks the rows the lists are read from, by their whole
// content. Many writers change jobs without touching updated_at, the ML
// service among them, and a job also leaves its list by the passing of time.
var listedJobMarksSQL = jobMarkSQL(JobSourceBackground, listedBackgroundJobsSQL) +
	" UNION ALL " + jobMarkSQL(JobSourceGarminImport, listedGarminImportJobsSQL) +
	" UNION ALL " + jobMarkSQL(JobSourceStravaImport, listedStravaImportJobsSQL) +
	" UNION ALL " + jobMarkSQL(JobSourceSegments, listedSegmentJobsSQL)

func jobMarkSQL(source JobSource, listed string) string {
	return `SELECT user_id::text, '` + string(source) + `', SUM(hashtextextended(listed::text, 0))::text
		FROM (` + listed + `) listed GROUP BY user_id`
}

// ListedJobMarks reads the marks of the job lists of several users in one
// statement; includeSystem adds those of the installation's system jobs.
func (db *DB) ListedJobMarks(ctx context.Context, userIDs []string, includeSystem bool, hiddenTaskKeys []string) (ListedJobMarks, error) {
	rows, err := db.Pool.Query(jobListContext(ctx, includeSystem), listedJobMarksSQL, pgx.StrictNamedArgs{
		"owners":          backgroundJobOwners(userIDs, includeSystem),
		"users":           userIDs,
		"hidden_tasks":    hiddenTaskKeys,
		"collapsed_types": collapsedCompletionJobTypes,
	})
	if err != nil {
		return nil, fmt.Errorf("read job list marks: %w", err)
	}
	marks := ListedJobMarks{}
	var owner, source, mark string
	if _, err := pgx.ForEachRow(rows, []any{&owner, &source, &mark}, func() error {
		if marks[owner] == nil {
			marks[owner] = JobMarks{}
		}
		marks[owner][JobSource(source)] = mark
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read job list marks: %w", err)
	}
	return marks, nil
}

// For returns the marks of the lists a user sees, for every source.
func (m ListedJobMarks) For(userID string, includeSystem bool) JobMarks {
	marks := JobMarks{}
	for _, source := range JobSources {
		marks[source] = m[userID][source]
	}
	if includeSystem {
		marks[JobSourceBackground] += "/" + m[SystemJobUserID][JobSourceBackground]
	}
	return marks
}
