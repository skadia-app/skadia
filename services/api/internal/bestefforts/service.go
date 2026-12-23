package bestefforts

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// hashString returns a stable uint32 hash of s using FNV-1a, for advisory lock keys.
func hashString(s string) uint32 {
	var h uint32 = 2166136261
	for i := range len(s) {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

// bestEffortLockBase is the domain prefix for advisory lock keys in the best-efforts domain.
// "BEST" = 0x42455354 as big-endian int32.
const bestEffortLockBase = int64(0x42455354)

// BestEffortLockKey returns a stable per-user int64 advisory lock key.
// Exported so that database adapters can share the same derivation logic.
func BestEffortLockKey(userID string) int64 {
	return bestEffortLockBase ^ int64(hashString(userID))
}

// BestEffortRecord is the data written to and read from persistent storage.
// It mirrors database.BestEffort but lives here to avoid an import cycle
// (database already imports bestefforts for ActivityInfo).
type BestEffortRecord struct {
	ID             string
	UserID         string
	ActivityID     string
	Category       string
	SportGroup     string
	ElapsedTimeS   *int
	ValueNumeric   *float64
	AchievedAt     time.Time
	StreamStartIdx *int
	StreamEndIdx   *int
	Suspicious     bool
}

// BestEffortRankedRecord is a BestEffortRecord decorated with a per-user rank.
type BestEffortRankedRecord struct {
	BestEffortRecord
	Rank int
}

type RecalcProgress struct {
	Done                    int
	Total                   int
	LastProcessedActivityID string
}

// RecalcProgressFunc runs synchronously under the recalculation lock. Use
// the supplied context for progress writes and discard it on return.
type RecalcProgressFunc func(context.Context, RecalcProgress)

// Store is the persistence interface required by Service.
// It is implemented by *database.DB via adapter methods; the interface lives
// here to break the import cycle that would arise if service.go imported the
// database package (which already imports bestefforts for ActivityInfo).
type Store interface {
	ReplaceBestEffortsForActivities(ctx context.Context, userID string, activityIDs []string, records []BestEffortRecord) error

	DeleteBestEffortsForActivity(ctx context.Context, userID, activityID string) error
	// DeleteOrphanedBestEfforts removes best_efforts rows whose activity_id is not
	// in keepActivityIDs. Used by RecalcAll to purge stale rows after a full upsert
	// pass without ever leaving the table empty.
	DeleteOrphanedBestEfforts(ctx context.Context, userID string, keepActivityIDs []string) error
	// AcquireBestEffortLock returns the context for queries under the user
	// lock. Use it synchronously and always call unlock when done.
	AcquireBestEffortLock(ctx context.Context, userID string) (context.Context, func(), error)
	GetBestEffortsForActivityRec(ctx context.Context, activityID, userID string) ([]BestEffortRankedRecord, error)
	// GetBestEffortRecalcActivities replaces the former GetBestEffortRecalcIDs +
	// GetBestEffortActivityInfo pair used in RecalcAll. A single query returns
	// all eligible activities with full metadata, eliminating the N+1 pattern.
	GetBestEffortRecalcActivities(ctx context.Context, userID string) ([]ActivityInfo, error)
	// GetBestEffortActivityInfo is retained for single-activity compute paths
	// (e.g. triggered after import or edit).
	GetBestEffortActivityInfo(ctx context.Context, activityID string) (*ActivityInfo, error)
	// GetEffectiveStreamPointsLightweight fetches only the columns accessed by
	// the Compute* functions (time, distance_m, altitude_m, power_w,
	// gps_accuracy_m) with the effective cumulative distance of src. Used by
	// RecalcAll (via generics BestEffortPoint interface) for ~16× less data
	// transfer compared to full StreamPoint.
	GetEffectiveStreamPointsLightweight(ctx context.Context, src model.EffectiveStreamSources) ([]model.StreamPointLight, error)
}

// Service coordinates best-effort computation and persistence for a single
// activity or a full recalculation across all activities of a user.
type Service struct {
	Store Store
}

const bestEffortRecalcBatchLimit = 1000

func computeBestEffortRecords[T model.BestEffortPoint](info ActivityInfo, stream []T) []BestEffortRecord {
	sportGroup := DetermineSportGroup(info.SportType, info.SubType, info.IsIndoor, info.IsVirtual, info.IsElectric)
	if sportGroup == "" {
		return nil
	}
	return computeBestEffortRecordsForSportGroup(info, stream, sportGroup)
}

func computeBestEffortRecordsForSportGroup[T model.BestEffortPoint](info ActivityInfo, stream []T, sportGroup string) []BestEffortRecord {
	categories := CategoriesFor(sportGroup)
	// TODO(lift-indices): populate liftIndices from ski-lift segment stream indices once
	// the Python ML "lifts" enrichment module is migrated to Go and stores per-stream
	// start/end indices in the database. Currently activity_climbs stores only
	// distance-based ranges (start_distance_m / end_distance_m) with no stream index
	// mapping, so lift exclusion for elevation best efforts cannot be applied yet.
	liftIndices := map[int]bool{}

	// Compute stuck-power regions once for the whole stream so that every power
	// category can reuse the result without re-scanning.
	medianPower := medianPowerFromStream(stream)
	power := NewPowerTimeline(stream)
	stuckRegions := findStuckPowerRegions(stream, medianPower, 120.0, 2.0)

	var efforts []BestEffortRecord
	for _, cat := range categories {
		var result *EffortResult

		switch {
		case cat.DistanceM > 0:
			result = ComputeDistanceBestEffort(stream, cat)
		case cat.ElevationM > 0:
			result = ComputeElevationBestEffort(stream, cat, liftIndices)
		case cat.DurationS > 0:
			result = ComputePowerBestEffort(power, cat, stuckRegions)
		case cat.Type == TypeValueSuperlative:
			result = ComputeSuperlative(cat, info.DistanceM, info.ElevationGainM, info.BiggestClimbM, float64(info.ElapsedTimeS))
		}

		if result == nil {
			continue
		}

		record := BestEffortRecord{
			ID:             uuid.New().String(),
			UserID:         info.UserID,
			ActivityID:     info.ID,
			Category:       result.Category,
			SportGroup:     sportGroup,
			ValueNumeric:   new(result.ValueNumeric),
			AchievedAt:     info.StartedAt,
			StreamStartIdx: new(result.StreamStartIdx),
			StreamEndIdx:   new(result.StreamEndIdx),
			Suspicious:     result.Suspicious,
		}
		// Superlatives are ranked purely by value_numeric DESC. ComputeSuperlative
		// fills ElapsedTimeS with the activity's total duration, which has no meaning
		// for the ranking — and because bestEffortPerformanceOrderSQL sorts
		// elapsed_time_s ASC first, storing it would let the shortest activity win
		// every superlative.
		// Leave NULL so the ranking falls through to value_numeric DESC.
		if cat.Type != TypeValueSuperlative {
			record.ElapsedTimeS = new(result.ElapsedTimeS)
		}
		efforts = append(efforts, record)
	}
	return efforts
}

// ComputeForActivity reuses a stream already loaded by import or fusion.
// Re-read eligibility and grouping after waiting for any concurrent writer.
func (s *Service) ComputeForActivity(ctx context.Context, info ActivityInfo, stream []model.StreamPoint) ([]BestEffortRankedRecord, error) {
	return s.RecomputeActivity(ctx, info.UserID, info.ID, func(context.Context) ([]model.StreamPoint, error) {
		return stream, nil
	})
}

// RecomputeActivity serializes fresh eligibility lookup, stream loading,
// atomic replacement, and ineligible/obsolete-group cleanup under a single
// per-user blocking advisory lock.
//
// Under lock contention with another worker for the same user, it waits until
// the lock becomes available or ctx is cancelled. If ctx expires before the
// lock is obtained, no database rows are modified or deleted and an explicit
// error is returned. The stream loader must use its supplied context only
// for the duration of the call.
func (s *Service) RecomputeActivity(
	ctx context.Context,
	userID, activityID string,
	loadStream func(ctx context.Context) ([]model.StreamPoint, error),
) ([]BestEffortRankedRecord, error) {
	ctx, unlock, err := s.Store.AcquireBestEffortLock(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("acquire best effort lock: %w", err)
	}
	defer unlock()

	info, err := s.Store.GetBestEffortActivityInfo(ctx, activityID)
	if err != nil {
		return nil, fmt.Errorf("get best effort activity info: %w", err)
	}
	if info == nil {
		if err := s.Store.DeleteBestEffortsForActivity(ctx, userID, activityID); err != nil {
			return nil, fmt.Errorf("delete ineligible best efforts for activity %s: %w", activityID, err)
		}
		return nil, nil
	}
	if info.UserID != userID {
		return nil, nil
	}

	sportGroup := DetermineSportGroup(info.SportType, info.SubType, info.IsIndoor, info.IsVirtual, info.IsElectric)
	if sportGroup == "" {
		if err := s.Store.DeleteBestEffortsForActivity(ctx, info.UserID, info.ID); err != nil {
			return nil, fmt.Errorf("delete stale best efforts for unsupported activity %s: %w", info.ID, err)
		}
		return nil, nil
	}

	var stream []model.StreamPoint
	if loadStream != nil {
		stream, err = loadStream(ctx)
		if err != nil {
			return nil, fmt.Errorf("load best effort stream for activity %s: %w", info.ID, err)
		}
	}

	efforts := computeBestEffortRecordsForSportGroup(*info, stream, sportGroup)
	if err := s.Store.ReplaceBestEffortsForActivities(ctx, info.UserID, []string{info.ID}, efforts); err != nil {
		return nil, fmt.Errorf("replace best efforts for activity %s: %w", info.ID, err)
	}

	return s.Store.GetBestEffortsForActivityRec(ctx, info.ID, info.UserID)
}

// RecalcAll recomputes all best-effort records for a user without first
// emptying the table.
//
// Instead of deleting everything first (which leaves an empty table on crash),
// it replaces rows in committed batches and then removes orphaned rows for
// activities that are no longer eligible. A later batch failure can leave
// already replaced batches committed; stale-row cleanup only runs after every
// batch succeeds. A blocking advisory lock prevents a concurrent
// ComputeForActivity call from racing with the bulk recompute.
//
// progressFn is called after committed replacement batches and once at the end.
// progressFn may be nil.
func (s *Service) RecalcAll(ctx context.Context, userID string, progressFn RecalcProgressFunc) error {
	return s.RecalcAllFromCheckpoint(ctx, userID, "", progressFn)
}

func (s *Service) RecalcAllFromCheckpoint(ctx context.Context, userID, afterActivityID string, progressFn RecalcProgressFunc) error {
	// Acquire per-user advisory lock on a pinned connection — blocks until no
	// other RecalcAll or ComputeForActivity is running for this user.
	ctx, unlock, err := s.Store.AcquireBestEffortLock(ctx, userID)
	if err != nil {
		return fmt.Errorf("acquire best effort lock: %w", err)
	}
	defer unlock()

	// E-1: single query instead of GetBestEffortRecalcIDs + per-activity
	// GetBestEffortActivityInfo — eliminates the N+1 DB round-trips.
	activities, err := s.Store.GetBestEffortRecalcActivities(ctx, userID)
	if err != nil {
		return fmt.Errorf("get recalc activities: %w", err)
	}

	return recalcAllLoadedActivities(ctx, s.Store, userID, activities, bestEffortRecalcBatchLimit, afterActivityID, progressFn)
}

func recalcAllLoadedActivities(ctx context.Context, store Store, userID string, activities []ActivityInfo, batchLimit int, afterActivityID string, progressFn RecalcProgressFunc) error {
	if batchLimit <= 0 {
		batchLimit = bestEffortRecalcBatchLimit
	}

	total := len(activities)
	processedIDs := make([]string, 0, total)
	startIndex := 0
	if afterActivityID != "" {
		for i, activity := range activities {
			processedIDs = append(processedIDs, activity.ID)
			if activity.ID == afterActivityID {
				startIndex = i + 1
				break
			}
		}
		if startIndex == 0 {
			processedIDs = processedIDs[:0]
		}
	}
	pendingIDs := make([]string, 0, batchLimit)
	pendingRecords := make([]BestEffortRecord, 0, batchLimit)

	flush := func() error {
		if len(pendingIDs) == 0 {
			return nil
		}
		activityIDs := uniqueStringsPreserveOrder(pendingIDs)
		if err := store.ReplaceBestEffortsForActivities(ctx, userID, activityIDs, pendingRecords); err != nil {
			return fmt.Errorf("replace best efforts for %d activities: %w", len(activityIDs), err)
		}
		processedIDs = append(processedIDs, activityIDs...)
		if progressFn != nil {
			progressFn(ctx, RecalcProgress{
				Done:                    len(processedIDs),
				Total:                   total,
				LastProcessedActivityID: processedIDs[len(processedIDs)-1],
			})
		}
		pendingIDs = pendingIDs[:0]
		pendingRecords = pendingRecords[:0]
		return nil
	}

	// Report total immediately so the UI can show progress (e.g. "0 / 442")
	if progressFn != nil {
		lastProcessedActivityID := ""
		if len(processedIDs) > 0 {
			lastProcessedActivityID = processedIDs[len(processedIDs)-1]
		}
		progressFn(ctx, RecalcProgress{Done: len(processedIDs), Total: total, LastProcessedActivityID: lastProcessedActivityID})
	}

	for _, info := range activities[startIndex:] {
		// Use lightweight stream (5 columns) — ~16× less data than full StreamPoint.
		stream, err := store.GetEffectiveStreamPointsLightweight(ctx, info.Effective)
		if err != nil {
			return fmt.Errorf("get stream points for %s: %w", info.ID, err)
		}

		pendingIDs = append(pendingIDs, info.ID)
		pendingRecords = append(pendingRecords, computeBestEffortRecords(info, stream)...)

		if len(pendingIDs) >= batchLimit || len(pendingRecords) >= batchLimit {
			if err := flush(); err != nil {
				return err
			}
		}
	}

	if err := flush(); err != nil {
		return err
	}

	// Remove stale rows for activities that are no longer eligible (deleted,
	// excluded, etc.). Safe here because we hold the advisory lock and all
	// current eligible activities have already been upserted above.
	if err := store.DeleteOrphanedBestEfforts(ctx, userID, processedIDs); err != nil {
		return fmt.Errorf("delete orphaned best efforts: %w", err)
	}

	if progressFn != nil {
		lastProcessedActivityID := ""
		if len(processedIDs) > 0 {
			lastProcessedActivityID = processedIDs[len(processedIDs)-1]
		}
		progressFn(ctx, RecalcProgress{Done: total, Total: total, LastProcessedActivityID: lastProcessedActivityID})
	}

	return nil
}

func uniqueStringsPreserveOrder(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}
