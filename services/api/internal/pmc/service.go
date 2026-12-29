package pmc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// pmcLockBase is the domain prefix for PMC advisory lock keys. "PMCC" = 0x504D4343.
const pmcLockBase = int64(0x504D4343)

const (
	// pmcLockPoll is how often a waiting recalculation tries the lock again.
	pmcLockPoll = 100 * time.Millisecond
	// pmcLockWait bounds the wait. It is shorter than the time the upload
	// consumer has per event, so a blocked event is delivered again.
	pmcLockWait = 20 * time.Second
	// queueTimeout bounds queueing after a failure.
	queueTimeout = 10 * time.Second
)

// ErrRecalcLockTimeout means the local wait expired while another
// recalculation held the lock. It does not classify pool or query errors.
var ErrRecalcLockTimeout = errors.New("PMC recalculation lock wait timed out")

// errInputsPending means a reprocess has not finished. Until then
// every attempt of the queue would fail, so the activity is not queued.
var errInputsPending = errors.New("TSS inputs pending")

// pmcLockKey returns a stable per-user int64 advisory lock key for PMC operations.
func pmcLockKey(userID string) int64 {
	h := fnv.New32a()
	h.Write([]byte(userID)) //nolint:errcheck
	return pmcLockBase ^ int64(h.Sum32())
}

// Service handles PMC recalculation triggered by events.
type Service struct {
	DB *database.DB
	// LockWait bounds the wait for a running recalculation of the same user;
	// 0 means pmcLockWait.
	LockWait time.Duration
}

// RecomputeAllTSS recalculates TSS for all activities of a user,
// then recalculates the PMC. Used after threshold changes or initial migration.
// Queue failed calculations, but leave interrupted runs to the durable job.
// The next worker repeats the pass with the latest thresholds.
func (s *Service) RecomputeAllTSS(ctx context.Context, userID string) error {
	ids, err := s.DB.ListActivityIDsForUser(ctx, userID)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.Join(err, queueAfterFailure(ctx, userID, nil, func(ctx context.Context) error {
			return s.DB.QueueAllDerivedRecompute(ctx, userID)
		}))
	}
	var firstErr error
	var failed []string
	var computed string
	for _, id := range ids {
		stored, err := s.recomputeStoredTSS(ctx, userID, id)
		if stored {
			computed = id
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			if !errors.Is(err, errInputsPending) {
				failed = append(failed, id)
			}
			slog.Warn("recompute activity load failed", "activity_id", id, "error", err)
		}
	}
	// A pending recording must not hold back the rest of the user's curve.
	// Keep reporting the failed input even if the remaining days publish.
	curveErr := s.RecalculatePMC(ctx, userID, time.Time{})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if curveErr != nil && computed != "" {
		// The queue recalculates the curve after an activity that it can
		// compute.
		failed = append(failed, computed)
	}
	return errors.Join(firstErr, curveErr, s.queueLoads(ctx, userID, failed))
}

// queueLoads queues the activities whose load could not be computed. The queue
// recomputes all their derived results and then the curve.
func (s *Service) queueLoads(ctx context.Context, userID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	return queueAfterFailure(ctx, userID, ids, func(ctx context.Context) error {
		return s.DB.QueueDerivedRecompute(ctx, userID, ids)
	})
}

// queueAfterFailure runs queue also when ctx has ended. Without the queue
// nothing repeats the calculation, so its failure is logged here. Without ids it
// concerns all activities.
func queueAfterFailure(ctx context.Context, userID string, ids []string, queue func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queueTimeout)
	defer cancel()
	err := queue(ctx)
	if err != nil {
		slog.Error("training load not queued for another attempt",
			"user_id", userID, "activities", len(ids), "first_ids", ids[:min(len(ids), 10)], "error", err)
	}
	return err
}

// recomputeStoredTSS reports whether it stored a load.
//
// The initial scan is only a work list. A replacement can change both
// the session and the effective stream while this job waits its turn.
func (s *Service) recomputeStoredTSS(ctx context.Context, userID, id string) (stored bool, err error) {
	unlock, err := s.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return false, err
	}
	defer unlock()
	var importing, pending bool
	if err := s.DB.Pool.QueryRow(ctx, `
        SELECT import_pending_hash IS NOT NULL, 'totals'=ANY(rule_unavailable_sources)
        FROM activities WHERE user_id=$1 AND id=$2`, userID, id).Scan(&importing, &pending); errors.Is(err, pgx.ErrNoRows) {
		return false, nil // deleted since the list was read
	} else if err != nil {
		return false, fmt.Errorf("check TSS inputs: %w", err)
	}
	// A part of a multisport activity whose own import is done has its final
	// values, also while other parts are still being imported.
	if importing || pending {
		// The stored load belongs to values that are being replaced.
		if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, "load"); err != nil {
			return false, err
		}
		if importing {
			// The import calculates the load when it publishes the recording.
			return false, nil
		}
		return false, fmt.Errorf("%w for activity %s", errInputsPending, id)
	}
	err = s.ComputeStoredTSS(ctx, userID, id)
	return err == nil, err
}

// LockRecalc takes the user's recalculation lock. It waits for a running
// recalculation, because that one may have read the activities before the
// caller's change. Waiting holds no database connection.
func (s *Service) LockRecalc(ctx context.Context, userID string) (unlock func(), err error) {
	waitCtx, cancel := context.WithTimeoutCause(ctx, cmp.Or(s.LockWait, pmcLockWait), ErrRecalcLockTimeout)
	defer cancel()
	ticker := time.NewTicker(pmcLockPoll)
	defer ticker.Stop()
	return waitForRecalcLock(waitCtx, ticker.C, func(ctx context.Context) (func(), bool, error) {
		return s.DB.TryAcquireSessionAdvisoryLock(ctx, pmcLockKey(userID), "pmc")
	})
}

func waitForRecalcLock(ctx context.Context, tick <-chan time.Time, try func(context.Context) (func(), bool, error)) (func(), error) {
	for {
		unlock, acquired, err := try(ctx)
		if err != nil {
			return nil, err
		}
		if acquired {
			return unlock, nil
		}
		select {
		case <-ctx.Done():
		case <-tick:
		}
		// Both cases may have been ready at once. Check cancellation before
		// asking the pool to acquire another connection.
		if err := ctx.Err(); err != nil {
			if errors.Is(context.Cause(ctx), ErrRecalcLockTimeout) {
				return nil, fmt.Errorf("pmc: wait for running recalculation: %w (%w)", ErrRecalcLockTimeout, err)
			}
			return nil, fmt.Errorf("pmc: wait for running recalculation: %w", err)
		}
	}
}

// RecalculateUploadedActivity resolves the subject of an upload before taking
// its account lock. Redelivery uses the current stored activity.
func (s *Service) RecalculateUploadedActivity(ctx context.Context, activityID, userID string) error {
	ctx, err := s.DB.ActivityWork(ctx, activityID, userID)
	if err != nil {
		return err
	}
	return s.RecalculatePMC(ctx, userID, time.Now())
}

// RecalculatePMC recalculates PMC (combined + per-sport) from the user's earliest activity
// up to 90 days from now, and clears it when the user has no activities.
//
// Recalculations of a user run one after another. A nil result means the
// stored curve covers every change committed before the call.
func (s *Service) RecalculatePMC(ctx context.Context, userID string, activityDate time.Time) error {
	unlock, err := s.LockRecalc(ctx, userID)
	if err != nil {
		return err
	}
	defer unlock()

	// Start from the user's earliest activity (minus 42 days for CTL seeding window).
	earliest, err := s.DB.GetEarliestActivityDate(ctx, userID)
	if err != nil {
		return err
	}
	if earliest.IsZero() {
		return s.DB.ReplacePMCDays(ctx, userID, nil)
	}
	// Start 42 days before the first activity so CTL/ATL can seed properly.
	// No day before has a load, so both start at zero.
	from := earliest.UTC().Truncate(24*time.Hour).AddDate(0, 0, -42)
	to := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 90)

	// Get daily TSS split by sport group.
	dailyTSSBySport, err := s.DB.GetDailyTSSBySport(ctx, userID, from, to.AddDate(0, 0, 1))
	if err != nil {
		return err
	}

	// Compute combined daily TSS for ACWR_RA (which only applies to combined rows).
	dailyTSS := make(map[string]float64, len(dailyTSSBySport))
	for dateStr, sportMap := range dailyTSSBySport {
		var total float64
		for _, tss := range sportMap {
			total += tss
		}
		dailyTSS[dateStr] = total
	}

	// Calculate multi-sport PMC series in a single pass.
	days := CalculateMultiSport(from, to, dailyTSSBySport)

	// Populate ACWR_RA for combined rows only.
	for i, d := range days {
		if d.SportGroup != "__combined__" {
			continue
		}
		dayDate, err := time.Parse("2006-01-02", d.Date)
		if err != nil {
			continue
		}
		days[i].ACWRRA = CalcACWR_RA(dailyTSS, dayDate)
	}

	// Set userID on all days for batch upsert.
	for i := range days {
		days[i].UserID = userID
	}

	if err := s.DB.ReplacePMCDays(ctx, userID, days); err != nil {
		return err
	}

	slog.Info("PMC recalculated",
		"user_id", userID,
		"from", from.Format("2006-01-02"),
		"to", to.Format("2006-01-02"),
		"days", len(days),
	)
	return nil
}

// QueueLoad queues the activity after a failure that kept its load from being
// calculated.
func (s *Service) QueueLoad(ctx context.Context, userID, activityID string) error {
	return s.queueLoads(ctx, userID, []string{activityID})
}

// ComputeOrQueueTSS is ComputeStoredTSS for callers that do not try again
// themselves: when it fails, the activity is queued. The error is returned in
// both cases.
func (s *Service) ComputeOrQueueTSS(ctx context.Context, userID, activityID string) error {
	err := s.ComputeStoredTSS(ctx, userID, activityID)
	if err == nil {
		return nil
	}
	return errors.Join(err, s.QueueLoad(ctx, userID, activityID))
}

// ComputeStoredTSS calculates and stores the training load of a stored
// activity from its session values and its effective streams. The caller holds
// the activity's post-process lock.
//
// On an error the stored load stays as it is, and so does its mark as
// unavailable. A caller for which the old load must not count meanwhile, such as
// an import that replaces the recording, sets the mark before.
func (s *Service) ComputeStoredTSS(ctx context.Context, userID, activityID string) error {
	var (
		sport, subSport             int16
		movingTimeS                 int
		avgPowerW, avgHR, distanceM *float64
		startedAt                   time.Time
	)
	if err := s.DB.Pool.QueryRow(ctx, `
		SELECT COALESCE(fit_sport_id, 0), COALESCE(fit_sub_sport_id, 0), COALESCE(moving_time_s, 0),
		       avg_power_w, avg_heart_rate, distance_m, started_at
		FROM activities WHERE id = $1 AND user_id = $2`, activityID, userID).Scan(
		&sport, &subSport, &movingTimeS, &avgPowerW, &avgHR, &distanceM, &startedAt); err != nil {
		return fmt.Errorf("load TSS inputs: %w", err)
	}
	th, err := activityThresholds(ctx, s.DB, userID, activityID, sport, subSport, startedAt)
	if err != nil {
		return err
	}

	var src model.EffectiveStreamSources
	if m, err := database.LoadEffectiveStreamSources(ctx, s.DB.Pool, []string{activityID}); err != nil {
		return fmt.Errorf("load TSS stream sources: %w", err)
	} else {
		src = m[activityID]
	}
	points, err := s.loadTSSStreams(ctx, src, activityID)
	if err != nil {
		return err
	}
	streams := DeduplicateStreamsByTimestamp(points)
	power, covers := ExtractPowerStream(points, movingTimeS)
	compute := func(power []float64) *TSSResult {
		return ComputeTSS(sport, subSport, movingTimeS,
			avgPowerW, avgHR, distanceM,
			power, ExtractHRStream(streams),
			ExtractSpeedStream(streams), ExtractGradeStream(streams),
			ExtractGAPStream(streams), th)
	}
	var result *TSSResult
	if covers {
		result = compute(power)
	} else if result = compute(nil); result.ComputedTSS == nil {
		// Without pace and heart rate, power of a part of the activity is
		// the only measure of its load.
		result = compute(power)
	}

	if err := s.DB.UpdateActivityTSS(ctx, userID, activityID,
		result.ComputedTSS, result.ComputedNPW, result.ComputedNGPMps,
		result.ComputedIF, result.TRIMP, result.TSSMethod); err != nil {
		return err
	}
	return s.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "load")
}

// loadTSSStreams loads the stream points the training load reads, with the
// effective speed and grade of the activity. src is the zero value for an
// activity without sources (stored values). Only a successful empty load
// permits the calculation to fall back to session values.
func (s *Service) loadTSSStreams(ctx context.Context, src model.EffectiveStreamSources, activityID string) ([]model.StreamPoint, error) {
	src.ActivityID = activityID
	pts, _, err := s.DB.GetEffectiveStreamPointsPMC(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("load TSS stream: %w", err)
	}
	return pts, nil
}
