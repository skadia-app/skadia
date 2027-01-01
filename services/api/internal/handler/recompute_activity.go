package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// activityRecompute binds the selected work to one activity and its owner.
// Each worker has its own copy, even when the scope map is shared.
type activityRecompute struct {
	h              *Handler
	activityID     string
	userID         string
	scope          recomputeScopeFlags
	bulk           bool
	noMapData      bool     // recomputePlan.noMapData
	skipped        []string // stages that need the missing original recording
	leftOut        []string // parts this server cannot serve (recomputePlan.leftOutFor)
	recordingWrite database.RecordingWrite
	// segments defers the refresh of segments to the end of a bulk run.
	segments *database.SegmentCollector
}

// reprocessActivity refreshes the selected parts of an activity. An empty
// scope selects all normal stages this server can serve (planRecompute, which
// callers that report what is left out use themselves). Speed smoothing is
// always opt-in.
// Bulk runs suppress per-activity analytics and can defer the
// refresh of segments by supplying a collector shared by their workers.
func (h *Handler) reprocessActivity(ctx context.Context, activityID, userID string, scope map[string]bool, smoothWindow int, skipAnalyticsEvent bool, segments *database.SegmentCollector) error {
	plan, err := h.planRecompute(ctx, scope)
	if err != nil {
		return err
	}
	run := activityRecompute{h: h, activityID: activityID, userID: userID, bulk: skipAnalyticsEvent, segments: segments}
	return run.execute(ctx, plan, smoothWindow)
}

func (run *activityRecompute) execute(ctx context.Context, plan recomputePlan, smoothWindow int) error {
	h, activityID, userID := run.h, run.activityID, run.userID
	flags := plan.flags
	if flags.autoTitleOnly() {
		return h.recomputeTitleOnly(ctx, plan, activityID, userID)
	}

	original, err := h.loadRecomputeOriginal(ctx, activityID, userID)
	if flags.doMetrics && (errors.Is(err, errNoOriginalFile) || errors.Is(err, errMultisportParentOriginal)) {
		return run.replayStored(ctx, plan, plan.scope)
	}
	if err != nil {
		return err
	}
	if original.sidecar != nil {
		flags = flags.forSidecar()
	}
	run.scope, run.noMapData = flags, plan.noMapData

	// Parsing can overlap an import. Recheck both the child and parent
	// identities under the writer lock and keep it through reconciliation.
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if lockErr != nil {
		return fmt.Errorf("acquire postprocess lock: %w", lockErr)
	}
	defer unlockPostProcess()
	if err := run.checkOriginal(ctx, original.info); err != nil {
		return err
	}
	if err := h.discardOutdatedMapResults(ctx, userID, activityID, plan.noMapData); err != nil {
		return err
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, flags.pendingRuleSources()...); err != nil {
		return err
	}

	devicesOnly := recomputeDevicesOnly(plan.scope)
	if flags.doDevices {
		if err := run.assignRecorder(ctx, original.data, devicesOnly); err != nil {
			return err
		}
	}
	if devicesOnly {
		return nil
	}

	finalData, err := run.rewriteFromOriginal(ctx, original)
	if err != nil {
		return err
	}
	run.leftOut = plan.leftOutFor(finalData.HasGPS)
	if err := run.enrichActivity(ctx, finalData, smoothWindow); err != nil {
		return err
	}
	return run.reconcileActivity(ctx, finalData)
}

func (h *Handler) recomputeTitleOnly(ctx context.Context, plan recomputePlan, activityID, userID string) error {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return err
	}
	if info == nil || info.UserID != userID {
		return pgx.ErrNoRows
	}
	if info.ImportPending {
		return activityedit.ErrImportPending
	}
	if err := h.renewTitle(ctx, plan, userID, activityID); err != nil {
		return fmt.Errorf("auto title recompute: %w", err)
	}
	return nil
}

// renewTitle builds the title of an activity that is not recomputed otherwise.
// The caller does not hold the activity's post-process lock.
func (h *Handler) renewTitle(ctx context.Context, plan recomputePlan, userID, activityID string) error {
	if plan.noMapData {
		unlock, err := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
		if err != nil {
			return fmt.Errorf("acquire postprocess lock: %w", err)
		}
		defer unlock()
		if err := h.discardOutdatedMapResults(ctx, userID, activityID, plan.noMapData); err != nil {
			return err
		}
	}
	return h.refreshRecomputeTitle(ctx, userID, activityID)
}

func (h *Handler) refreshRecomputeTitle(ctx context.Context, userID, activityID string) error {
	if err := enrichment.RunAutoTitle(ctx, h.DB, userID, activityID); err != nil {
		return err
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
	return nil
}

// checkOriginal also refreshes the stored sport in info. It can have been
// corrected or chosen while the original was parsed.
func (r *activityRecompute) checkOriginal(ctx context.Context, info *database.ReprocessInfo) error {
	current, err := r.h.DB.GetActivityReprocessInfo(ctx, r.activityID)
	if err != nil {
		return fmt.Errorf("recheck original: %w", err)
	}
	if current == nil || current.UserID != r.userID || current.ReprocessOriginal != info.ReprocessOriginal {
		return activityedit.ErrOriginalChanged
	}
	if current.ImportPending {
		return activityedit.ErrImportPending
	}
	// The format was resolved from the bytes.
	current.FileFormat = info.FileFormat
	*info = *current
	return nil
}

func (r *activityRecompute) markSourcesReady(ctx context.Context, sources ...string) error {
	return r.h.DB.SetRuleSourcesUnavailable(ctx, r.userID, r.activityID, false, sources...)
}

func (r *activityRecompute) reload(ctx context.Context) (*model.Activity, error) {
	activity, err := r.h.DB.GetActivity(ctx, r.activityID)
	if err != nil {
		return nil, err
	}
	if activity == nil || activity.UserID != r.userID {
		return nil, pgx.ErrNoRows
	}
	return activity, nil
}

// rewriteFromOriginal keeps the parser's sport reference separate from the
// sport used by enrichment, matching and the metadata companion.
func (r *activityRecompute) rewriteFromOriginal(ctx context.Context, original *recomputeOriginal) (*model.ActivityData, error) {
	data, info := original.data, original.info
	if original.sidecar != nil && r.scope.doStage1 {
		existing, err := r.reload(ctx)
		if err != nil {
			return nil, err
		}
		fields := manualSidecarEnrichmentFields(original.sidecar, existing)
		if len(fields) > 0 {
			if err := r.h.DB.UpdateEnrichmentFields(ctx, r.activityID, fields); err != nil {
				slog.Error("reprocess: update title failed", "id", r.activityID, "error", err)
			}
		}
		if _, err := r.h.DB.FillImportedDescription(ctx, r.userID, r.activityID, original.sidecar.Description); err != nil {
			slog.Error("reprocess: fill description failed", "id", r.activityID, "error", err)
		}
	}

	rewriteSport := r.scope.doSportType && !info.SportTypeIsManual
	sportType, subType := prepareReprocessSport(data, info, rewriteSport, r.scope.writesMetrics())
	// Trims and splits affect metrics and metadata. The stream still covers
	// the whole recording; the track is cut when it is written.
	if original.sidecar == nil {
		if err := r.h.keepStoredEditWindow(ctx, r.activityID, info.UserID, data, sportType, subType, info.Merged); err != nil {
			return nil, fmt.Errorf("keep edit window: %w", err)
		}
	}
	pmc.ApplyDeveloperPower(data, model.NewRecordingKind(info.Merged, sportType))

	if r.scope.doStreams {
		if err := r.replaceStreams(ctx, data); err != nil {
			return nil, err
		}
	}
	if err := r.updateMetrics(ctx, original, rewriteSport); err != nil {
		return nil, err
	}
	if r.scope.doSensors && importer.RegisterRecordingSensors(ctx, r.h.DB, r.userID, r.activityID, data, r.recordingWrite) {
		if err := r.markSourcesReady(ctx, "sensors"); err != nil {
			return nil, err
		}
	}
	if rewriteSport && info.SportTypeIsManual {
		// Chosen while the metrics were waiting for the activity.
		rewriteSport, sportType, subType = false, info.SportType, info.SubType
	}

	if r.scope.doDetails {
		r.registerDetailMetadata(ctx, data)
	}
	final := reprocessFinalActivityData(data, info, rewriteSport, sportType, subType)
	if original.sidecar != nil {
		activity, err := r.reload(ctx)
		if err != nil {
			return nil, err
		}
		keepStoredTotalsAbsentFromSidecar(final, activity)
	}
	return final, nil
}

// replayStored handles the stages that can be reconstructed without
// reparsing a whole recording. Report the other requested stages separately
// from failures of the stages that actually ran.
func (r *activityRecompute) replayStored(ctx context.Context, plan recomputePlan, scope map[string]bool) error {
	db := r.h.DB
	unlock, err := db.AcquireActivityPostProcessLock(ctx, r.activityID)
	if err != nil {
		return err
	}
	defer unlock()
	info, err := db.GetActivityReprocessInfo(ctx, r.activityID)
	if err != nil {
		return err
	}
	if info == nil || info.UserID != r.userID {
		return pgx.ErrNoRows
	}
	if info.ImportPending {
		return activityedit.ErrImportPending
	}
	if err := r.h.discardOutdatedMapResults(ctx, r.userID, r.activityID, plan.noMapData); err != nil {
		return err
	}
	remaining := expandRecomputeScopeLeaves(scope)
	aggregated := false
	if info.SportType == "multisport" {
		if aggregated, err = db.AggregateParentMetrics(ctx, r.activityID); err != nil {
			return err
		}
	}
	// A manual multisport entry has no legs. Its own values are repaired like
	// those of any other activity without a file. An imported parent whose
	// legs were all deleted has nothing left to rebuild.
	if !aggregated && (info.SportType != "multisport" || info.FileID == "") {
		if info.FileID != "" || info.ParentFileID != "" {
			return activityedit.ErrOriginalChanged
		}
		source, err := r.h.loadEditTiming(ctx, r.userID, r.activityID, false)
		if err != nil {
			return err
		}
		restored, err := activityedit.RestoreSplitWindow(ctx, db, r.userID, r.activityID, info, source)
		if err != nil {
			return err
		}
		if !restored {
			updated, err := db.ReprocessStoredTimes(ctx, r.userID, r.activityID, info.ReprocessOriginal, source)
			if err != nil {
				return err
			}
			if !updated {
				return errNoOriginalFile
			}
		}
		if err := r.h.recomputeBestEffortsAndRunningForm(ctx, r.userID, r.activityID, info.SportType, true, remaining["running_form"]); err != nil {
			return err
		}
		delete(remaining, "running_form")
		delete(remaining, "best_efforts")
	}
	delete(remaining, "metrics")
	if remaining["auto_title"] {
		if err := r.h.refreshRecomputeTitle(ctx, r.userID, r.activityID); err != nil {
			return err
		}
		delete(remaining, "auto_title")
	}
	r.skipped = slices.Sorted(maps.Keys(remaining))
	if !r.bulk {
		activity, err := r.reload(ctx)
		if err != nil {
			return err
		}
		r.publishRecomputedActivity(activity.SportType, activity.HasGPS)
	}
	return nil
}
