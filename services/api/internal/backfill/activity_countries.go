package backfill

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// ActivityCountriesJobType is the background job type of the activity
// country backfill.
const ActivityCountriesJobType = "backfill_activity_countries"

const activityCountriesBatchSize = 200

// ErrActivityCountriesBackfillRunning refuses a second backfill beside a
// running one.
var ErrActivityCountriesBackfillRunning = errors.New("another backfill_activity_countries job is running")

// ActivityCountriesOptions configures the activity country backfill.
type ActivityCountriesOptions struct {
	// Force reprocesses every activity with a point or track, e.g. after an
	// OSM boundary import added country codes; otherwise only activities
	// with a missing point code or an empty visited-country list are
	// processed.
	Force      bool
	OwnedJobID string
	Ready      ReadyFunc // nil = always
}

// ActivityCountriesResult summarizes one backfill run.
type ActivityCountriesResult struct {
	Processed int // activities handled without error
	Changed   int // activities whose point country fields changed
	Failed    int
}

// activityCountriesStore is the database surface of the backfill loop.
type activityCountriesStore interface {
	ListActivityCountryBackfillCandidates(ctx context.Context, afterID string, limit int, force bool) ([]database.ActivityCountryBackfillCandidate, error)
	BackfillActivityCountries(ctx context.Context, userID, activityID string) (bool, error)
	UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error
	WaitForMapData(ctx context.Context, jobID string) error
}

// activityCountriesDB is the store of a real run.
type activityCountriesDB struct {
	*database.DB
	ready ReadyFunc
}

func (s activityCountriesDB) WaitForMapData(ctx context.Context, jobID string) error {
	return waitForMapData(ctx, s.DB, jobID, s.ready)
}

// CheckActivityCountriesBackfillMutex refuses to start while another country
// backfill runs. The state lives in background_jobs, so the check holds
// across API instances. ownedJobID is the caller's own running job, if
// already inserted.
func CheckActivityCountriesBackfillMutex(ctx context.Context, db *database.DB, ownedJobID string) error {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	var otherRunning bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM background_jobs
			WHERE job_type = $1 AND status = 'running'
			  AND id IS DISTINCT FROM NULLIF($2::text, '')::uuid
		)`, ActivityCountriesJobType, ownedJobID).Scan(&otherRunning); err != nil {
		return fmt.Errorf("check running activity countries backfill: %w", err)
	}
	if otherRunning {
		return ErrActivityCountriesBackfillRunning
	}
	return nil
}

// RunActivityCountriesBackfill fills missing activity country names and ISO
// codes from local boundary data only (never the external geocoding
// fallback) and recomputes visited countries. It is idempotent: activities
// whose codes are complete are not selected again unless Force is set.
//
// Candidates are paged by activity ID, so memory stays bounded and a run can
// be repeated at any time; every write is scoped to the activity's owner.
//
// It waits while a job writes map data, at its start and before each
// activity (waitForMapData).
func RunActivityCountriesBackfill(ctx context.Context, db *database.DB, opts ActivityCountriesOptions) (ActivityCountriesResult, error) {
	if err := CheckActivityCountriesBackfillMutex(ctx, db, opts.OwnedJobID); err != nil {
		return ActivityCountriesResult{}, err
	}
	if err := startAfterMapData(ctx, db, opts.OwnedJobID, opts.Ready); err != nil {
		return ActivityCountriesResult{}, err
	}
	total, err := db.CountActivityCountryBackfillCandidates(dbaccount.System(ctx, dbaccount.Upkeep), opts.Force)
	if err != nil {
		return ActivityCountriesResult{}, err
	}
	startProgress(ctx, db, opts.OwnedJobID, total)
	res, aborted, failedIDs, err := runActivityCountriesBackfill(ctx, activityCountriesDB{db, opts.Ready}, opts, backfillBatchSleep)
	if err != nil {
		return res, err
	}
	return res, writeBackfillResult(ctx, db, opts.OwnedJobID, res.Processed, res.Failed, res.Processed+res.Failed, failedIDs, aborted)
}

func runActivityCountriesBackfill(
	ctx context.Context,
	store activityCountriesStore,
	opts ActivityCountriesOptions,
	batchSleep time.Duration,
) (res ActivityCountriesResult, aborted bool, failedIDs []string, err error) {
	afterID := ""
	for {
		if err := ctx.Err(); err != nil {
			return res, false, failedIDs, err
		}
		batch, err := store.ListActivityCountryBackfillCandidates(dbaccount.System(ctx, dbaccount.Upkeep), afterID, activityCountriesBatchSize, opts.Force)
		if err != nil {
			return res, false, failedIDs, err
		}
		if len(batch) == 0 {
			break
		}
		for _, c := range batch {
			if err := store.WaitForMapData(ctx, opts.OwnedJobID); err != nil {
				return res, false, failedIDs, err
			}
			afterID = c.ID
			actCtx, cancel := context.WithTimeout(dbaccount.As(ctx, c.UserID), backfillPerActivityTimeout)
			changed, err := store.BackfillActivityCountries(actCtx, c.UserID, c.ID)
			cancel()
			switch {
			case err != nil:
				if ctx.Err() != nil {
					return res, false, failedIDs, ctx.Err()
				}
				res.Failed++
				slog.Warn("activity countries backfill: activity failed",
					"activity_id", c.ID, "user_id", c.UserID, "error", err)
				if len(failedIDs) < backfillMaxFailedIDs {
					failedIDs = append(failedIDs, c.ID)
				}
			default:
				res.Processed++
				if changed {
					res.Changed++
				}
			}
		}

		done := res.Processed + res.Failed
		if opts.OwnedJobID != "" {
			_ = store.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), opts.OwnedJobID, int64(done))
		}
		if abortActivityBackfill(res.Failed, done) {
			slog.Error("activity countries backfill: failure rate too high, aborting",
				"processed", res.Processed, "failed", res.Failed)
			return res, true, failedIDs, nil
		}
		slog.Info("activity countries backfill progress",
			"done", done, "changed", res.Changed, "failed", res.Failed)

		if len(batch) < activityCountriesBatchSize {
			break
		}
		timer := time.NewTimer(batchSleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return res, false, failedIDs, ctx.Err()
		case <-timer.C:
		}
	}
	slog.Info("activity countries backfill complete",
		"processed", res.Processed, "changed", res.Changed, "failed", res.Failed)
	return res, false, failedIDs, nil
}
