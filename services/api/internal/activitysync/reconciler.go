package activitysync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/runningform"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Reconciler synchronizes derived side effects (effective totals, heatmap,
// Terra Incognita cache, running form, best efforts, .meta sidecar, and
// ShadowFS file path) after an activity mutation from manual edits, automation
// rules, recomputation, or system modifier tag changes. All dependencies are
// nil-safe.
type Reconciler struct {
	// BackfillAssignedTag fills missing sources for newly linked recordings.
	BackfillAssignedTag func(ctx context.Context, userID, tagID string, ids []string)

	DB              *database.DB
	ShadowFS        shadowfs.ShadowFS
	BestEfforts     *bestefforts.Service
	RefreshFilePath func(ctx context.Context, userID, activityID string) error
}

// ReconcileOptions tunes which side effects run and whether best-effort
// recomputation runs inline or asynchronously.
type ReconcileOptions struct {
	RuleChanges database.RuleChanges
	// SyncBestEfforts must be true for batch/loop callers (rule apply,
	// backfill, agent rule apply, bulk tag assign/unassign/merge) to avoid
	// unbounded shutdown.Go goroutine fan-out.
	SyncBestEfforts bool
	// ForceGroupingRefresh repairs derived stores when a committed mutation
	// may be invisible in the snapshots, e.g. after retrying a failed refresh.
	ForceGroupingRefresh bool
	ForceSidecarRefresh  bool
	ForceFilePathRefresh bool
	SkipHeatmap          bool
	SkipSidecar          bool
	SkipFilePath         bool
}

// ReconcileAfterChange compares before and after snapshots of an activity and
// reconciles every affected derived store. Returns the freshest authoritative
// activity snapshot alongside any actionable reconciliation errors.
func (r *Reconciler) ReconcileAfterChange(
	ctx context.Context,
	before, after *model.Activity,
	opts ReconcileOptions,
) (*model.Activity, error) {
	if r == nil || before == nil || after == nil {
		return after, nil
	}

	var errs []error

	// 1. Synchronous totals check before .meta, best efforts, and running form
	//    so every downstream step reads the authoritative effective values.
	//    Always reload when a value-check input changed — even when
	//    EffectiveChanged is false — because a concurrent queued totals worker
	//    may have already committed updated totals after `after` was loaded.
	if r.DB != nil && (opts.ForceGroupingRefresh || opts.RuleChanges.Totals || ValueCheckInputChanged(before, after)) {
		if _, err := r.DB.ApplyActivityTotals(ctx, after.ID, database.TotalsOptions{}); err != nil {
			slog.Warn("activitysync: apply activity totals failed", "activity_id", after.ID, "error", err)
			errs = append(errs, fmt.Errorf("apply activity totals: %w", err))
		}
		refreshed, getErr := r.DB.GetActivity(ctx, after.ID)
		if getErr != nil {
			slog.Warn("activitysync: reload activity after totals failed", "activity_id", after.ID, "error", getErr)
			errs = append(errs, fmt.Errorf("reload activity after totals: %w", getErr))
		} else if refreshed == nil {
			slog.Warn("activitysync: activity missing after totals reload", "activity_id", after.ID)
			errs = append(errs, fmt.Errorf("reload activity after totals: %w", database.ErrNotFound))
		} else {
			after = refreshed
		}
	}

	// 2. Heatmap and Terra Incognita cache (serialized per activity, validates
	//    live eligibility inside one tx, invalidates cache after commit).
	if !opts.SkipHeatmap && r.DB != nil && (opts.ForceGroupingRefresh || opts.RuleChanges.Heatmap || HeatmapInputChanged(before, after)) {
		if err := r.DB.RebuildActivityHeatmapAtomic(ctx, after.UserID, after.ID); err != nil {
			slog.Warn("activitysync: rebuild heatmap failed", "activity_id", after.ID, "error", err)
			errs = append(errs, fmt.Errorf("rebuild heatmap: %w", err))
		}
	}

	// 3+4. Running form (entering or leaving running) and best efforts.
	runRunningForm := r.DB != nil && (opts.ForceGroupingRefresh || opts.RuleChanges.RunningForm || RunningFormInputChanged(before, after))
	runBestEfforts := r.BestEfforts != nil && r.DB != nil && (opts.ForceGroupingRefresh || opts.RuleChanges.BestEfforts || BestEffortInputChanged(before, after))
	inlineBestEfforts := opts.SyncBestEfforts && runBestEfforts
	if inlineBestEfforts || runRunningForm {
		if err := r.ReconcileBestEffortsAndRunningForm(ctx, after.UserID, after.ID, after.SportType, inlineBestEfforts, runRunningForm); err != nil {
			errs = append(errs, err)
		}
	}
	if runBestEfforts && !opts.SyncBestEfforts {
		actID := after.ID
		userID := after.UserID
		sportType := after.SportType
		work, err := r.DB.Accounts.WorkAccount(ctx, userID)
		if err != nil {
			errs = append(errs, err)
		} else {
			shutdown.Cancel("best-efforts-sport-edit:" + actID)
			dbaccount.GoManaged(work, "best-efforts-sport-edit:"+actID, func(runCtx context.Context) {
				if err := r.ReconcileBestEffortsAndRunningForm(runCtx, userID, actID, sportType, true, false); err != nil {
					slog.Warn("activitysync: async best efforts recompute failed", "activity_id", actID, "error", err)
				}
			})
		}
	}

	// 5. .meta sidecar (aligned 1:1 with sidecar.GenerateMetaFull).
	if !opts.SkipSidecar && r.ShadowFS != nil && after.ParentID == nil && after.FileID != nil && *after.FileID != "" {
		if opts.ForceSidecarRefresh || opts.RuleChanges.Sidecar || SidecarInputChanged(before, after) {
			if err := sidecar.WriteMetaCompanionErr(ctx, r.ShadowFS, r.DB, after.UserID, after.ID, *after.FileID, nil, after); err != nil {
				slog.Warn("activitysync: write .meta sidecar failed", "activity_id", after.ID, "file_id", *after.FileID, "error", err)
				errs = append(errs, fmt.Errorf("write .meta sidecar: %w", err))
			}
		}
	}

	// 6. ShadowFS file path refresh.
	if !opts.SkipFilePath && r.RefreshFilePath != nil {
		if opts.ForceFilePathRefresh || opts.RuleChanges.FilePath || FilePathInputChanged(before, after) {
			if err := r.RefreshFilePath(ctx, after.UserID, after.ID); err != nil {
				slog.Warn("activitysync: refresh file path failed", "activity_id", after.ID, "error", err)
				errs = append(errs, fmt.Errorf("refresh file path: %w", err))
			}
		}
	}

	return after, errors.Join(errs...)
}

// ReconcileBestEffortsAndRunningForm runs lock-safe best-effort eligibility,
// replacement, and cleanup alongside running-form recomputation or clearing,
// sharing at most one effective stream load between both steps.
func (r *Reconciler) ReconcileBestEffortsAndRunningForm(
	ctx context.Context,
	userID, activityID, sportType string,
	doBestEfforts, doRunningForm bool,
) error {
	if r == nil || r.DB == nil {
		return nil
	}

	var errs []error
	needBestEfforts := doBestEfforts && r.BestEfforts != nil
	cat := sport.CategoryForSport(sportType)
	needRunningForm := doRunningForm && cat.Key == "run" && sportType == "running"

	if doRunningForm && !needRunningForm {
		if err := r.DB.UpdateRunningForm(ctx, activityID, nil, nil, nil, nil, nil, nil); err != nil {
			slog.Warn("activitysync: clear running form failed", "activity_id", activityID, "error", err)
			errs = append(errs, fmt.Errorf("clear running form: %w", err))
		}
	}

	if !needBestEfforts && !needRunningForm {
		return errors.Join(errs...)
	}

	var (
		streamLoaded bool
		sharedStream []model.StreamPoint
		sharedErr    error
	)
	loadStream := func(loadCtx context.Context) ([]model.StreamPoint, error) {
		if !streamLoaded {
			sharedStream, _, sharedErr = r.DB.GetEffectiveStreamPoints(loadCtx, activityID)
			streamLoaded = true
		}
		return sharedStream, sharedErr
	}

	if needBestEfforts {
		_, err := r.BestEfforts.RecomputeActivity(ctx, userID, activityID, loadStream)
		if err != nil {
			slog.Warn("activitysync: recompute best efforts failed", "activity_id", activityID, "error", err)
			errs = append(errs, fmt.Errorf("recompute best efforts: %w", err))
		}
	}

	if needRunningForm {
		stream, streamErr := loadStream(ctx)
		if streamErr != nil {
			slog.Warn("activitysync: load streams for running form failed", "activity_id", activityID, "error", streamErr)
			errs = append(errs, fmt.Errorf("load running form streams: %w", streamErr))
		} else if rfResult := runningform.Compute(stream); rfResult != nil {
			tier := rfResult.Tier
			dutyFactor := nilIfNaN(rfResult.DutyFactor)
			verticalRatio := nilIfNaN(rfResult.VerticalRatio)
			gctAsymmetry := nilIfNaN(rfResult.GCTAsymmetry)
			fatigueDuty := nilIfNaN(rfResult.FatigueDuty)
			fatigueVR := nilIfNaN(rfResult.FatigueVR)
			if err := r.DB.UpdateRunningForm(ctx, activityID,
				dutyFactor, verticalRatio, gctAsymmetry,
				fatigueDuty, fatigueVR, &tier); err != nil {
				slog.Warn("activitysync: update running form failed", "activity_id", activityID, "error", err)
				errs = append(errs, fmt.Errorf("update running form: %w", err))
			}
		}
	}

	return errors.Join(errs...)
}

// ValueCheckInputChanged reports whether any activity field that feeds
// effective totals plausibility changed between before and after.
func ValueCheckInputChanged(before, after *model.Activity) bool {
	return !before.SameSport(after)
}

// HeatmapInputChanged reports whether any field affecting heatmap rows or
// Terra Incognita changed.
func HeatmapInputChanged(before, after *model.Activity) bool {
	return before.HasGPS != after.HasGPS ||
		before.IsGroupSecondary != after.IsGroupSecondary ||
		before.Counting.Excluded("heatmap") != after.Counting.Excluded("heatmap") ||
		before.IsVirtual != after.IsVirtual ||
		before.SportType != after.SportType ||
		!samePtr(before.SubType, after.SubType)
}

// BestEffortInputChanged reports whether an input of the best efforts changed.
// Leaving an activity out of the records is none: the rankings check that when
// they are read.
func BestEffortInputChanged(before, after *model.Activity) bool {
	return !before.SameSport(after)
}

// RunningFormInputChanged reports whether an activity entered or left the
// running sport type.
func RunningFormInputChanged(before, after *model.Activity) bool {
	return (before.SportType == "running") != (after.SportType == "running")
}

// SidecarInputChanged reports whether any field persisted by
// sidecar.GenerateMetaFull changed between before and after.
func SidecarInputChanged(before, after *model.Activity) bool {
	return !before.SameSport(after) ||
		!samePtr(before.Title, after.Title) ||
		before.TitleIsManual != after.TitleIsManual ||
		!samePtr(before.Description, after.Description) ||
		!slices.Equal(before.Tags, after.Tags) ||
		!samePtr(before.GearID, after.GearID) ||
		before.Visibility != after.Visibility ||
		before.HideMap != after.HideMap ||
		!slices.Equal(before.ManualFields, after.ManualFields) ||
		!maps.EqualFunc(before.DataVisibility, after.DataVisibility, func(a, b any) bool { return reflect.DeepEqual(a, b) }) ||
		!samePtr(before.WorkoutFeel, after.WorkoutFeel) ||
		!samePtr(before.WorkoutRpe, after.WorkoutRpe) ||
		before.IsManualEntry != after.IsManualEntry ||
		!samePtr(before.Source, after.Source) ||
		!maps.Equal(before.Counting, after.Counting) ||
		before.IsCommute != after.IsCommute ||
		before.ExcludeLiftSubtraction != after.ExcludeLiftSubtraction ||
		!samePtr(before.LocationLat, after.LocationLat) ||
		!samePtr(before.LocationLng, after.LocationLng) ||
		!samePtr(before.DistanceM, after.DistanceM) ||
		!samePtr(before.ElevationGainM, after.ElevationGainM)
}

// FilePathInputChanged reports whether any field that can affect the ShadowFS
// activity file path schema changed.
func FilePathInputChanged(before, after *model.Activity) bool {
	return !before.SameSport(after) ||
		!samePtr(before.Title, after.Title) ||
		!slices.Equal(before.Tags, after.Tags)
}

func samePtr[T comparable](a, b *T) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func nilIfNaN(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}
