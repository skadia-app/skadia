package database

import (
	"context"
	"fmt"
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
