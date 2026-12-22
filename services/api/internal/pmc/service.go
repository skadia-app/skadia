package pmc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"time"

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
)

// ErrRecalcLockTimeout means the local wait expired while another
// recalculation held the lock. It does not classify pool or query errors.
var ErrRecalcLockTimeout = errors.New("PMC recalculation lock wait timed out")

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
func (s *Service) RecomputeAllTSS(ctx context.Context, userID string) error {
	ids, err := s.DB.ListActivityIDsForUser(ctx, userID)
	if err != nil {
		return err
	}
	var firstErr error
	for _, id := range ids {
		if err := s.recomputeStoredTSS(ctx, userID, id); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			slog.Warn("recompute activity load failed", "activity_id", id, "error", err)
		}
	}
	// A pending recording must not hold back the rest of the user's curve.
	// Keep reporting the failed input even if the remaining days publish.
	return errors.Join(firstErr, s.RecalculatePMC(ctx, userID, time.Time{}))
}

// The initial scan is only a work list. A replacement can change both
// the session and the effective stream while this job waits its turn.
func (s *Service) recomputeStoredTSS(ctx context.Context, userID, id string) error {
	unlock, err := s.DB.AcquireActivityPostProcessLock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, id, true, "load"); err != nil {
		return err
	}
	var sport, sub int16
	var moving int
	var power, hr, distance *float64
	var started time.Time
	var pending bool
	if err := s.DB.Pool.QueryRow(ctx, `
        SELECT COALESCE(a.fit_sport_id,0), COALESCE(a.fit_sub_sport_id,0), COALESCE(a.moving_time_s,0),
               a.avg_power_w, a.avg_heart_rate, a.distance_m, a.started_at,
               a.import_pending_hash IS NOT NULL OR p.import_pending_hash IS NOT NULL
               OR 'totals'=ANY(a.rule_unavailable_sources)
        FROM activities a LEFT JOIN activities p ON p.id=a.parent_id AND p.user_id=a.user_id
        WHERE a.user_id=$1 AND a.id=$2`, userID, id).Scan(
		&sport, &sub, &moving, &power, &hr, &distance, &started, &pending); err != nil {
		return fmt.Errorf("reload TSS inputs: %w", err)
	}
	if pending {
		return fmt.Errorf("TSS inputs pending for activity %s", id)
	}
	return s.computeTSS(ctx, userID, id, sport, sub, moving, power, hr, distance, started)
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

// RecalculatePMC recalculates PMC (combined + per-sport) from the user's earliest activity
// up to 90 days from now. This satisfies the event.ActivityHandler interface.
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
		return nil // no activities yet, nothing to calculate
	}
	// Start 42 days before the first activity so CTL/ATL can seed properly.
	from := earliest.UTC().Truncate(24*time.Hour).AddDate(0, 0, -42)
	to := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 90)

	// Seed combined CTL/ATL from day before `from`.
	prevCTL, prevATL, err := s.DB.GetPMCDayBefore(ctx, userID, from)
	if err != nil {
		return err
	}

	// Seed per-sport CTL from day before `from`.
	prevSportCTL, err := s.DB.GetPMCSportCTLBefore(ctx, userID, from)
	if err != nil {
		return err
	}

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
	days := CalculateMultiSport(from, to, dailyTSSBySport, prevCTL, prevATL, prevSportCTL)
	if len(days) == 0 {
		return nil
	}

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

	// Delete stale per-sport rows before upserting the freshly computed series.
	// This removes sport-group rows that no longer have any activities (e.g. after
	// a sport-type edit or activity deletion) and prevents phantom sport entries
	// from persisting indefinitely.
	if err := s.DB.DeleteStalePMCSportRows(ctx, userID, from, to); err != nil {
		return fmt.Errorf("pmc: delete stale sport rows: %w", err)
	}

	// Batch upsert.
	if err := s.DB.UpsertPMCDays(ctx, userID, days); err != nil {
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

// ComputeActivityTSS calculates and stores TSS for a single activity.
// Called after FIT import to immediately populate computed_tss.
func (s *Service) ComputeActivityTSS(ctx context.Context, userID, activityID string,
	sport, subSport int16, movingTimeS int, avgPowerW, avgHR, distanceM *float64,
	startedAt time.Time) error {

	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "load"); err != nil {
		return err
	}
	return s.computeTSS(ctx, userID, activityID, sport, subSport, movingTimeS, avgPowerW, avgHR, distanceM, startedAt)
}

func (s *Service) computeTSS(ctx context.Context, userID, activityID string,
	sport, subSport int16, movingTimeS int, avgPowerW, avgHR, distanceM *float64,
	startedAt time.Time) error {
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
	power, covers := ExtractPowerStream(points, sport, movingTimeS)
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

	if err := s.DB.UpdateActivityTSS(ctx, activityID,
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
