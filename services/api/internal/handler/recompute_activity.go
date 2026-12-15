package handler

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// activityRecompute binds the selected work to one activity and its owner.
// Each worker has its own copy, even when the scope map is shared.
type activityRecompute struct {
	h          *Handler
	activityID string
	userID     string
	scope      recomputeScopeFlags
	bulk       bool
}

// reprocessActivity refreshes the selected parts of an activity. An empty
// scope selects all normal stages. Speed smoothing is always opt-in.
// Bulk runs suppress per-activity analytics and can defer segment ranking
// by supplying a collector shared by their workers.
func (h *Handler) reprocessActivity(ctx context.Context, activityID, userID string, scope map[string]bool, smoothWindow int, skipAnalyticsEvent bool, segColl *segCollector) error {
	if key, reason := h.recomputeScopeUnavailableReason(ctx, scope); key != "" {
		return fmt.Errorf("feature %s unavailable: %s", key, reason)
	}
	flags := buildRecomputeScopeFlags(scope)
	if flags.autoTitleOnly() {
		return h.recomputeTitleOnly(ctx, activityID, userID)
	}

	original, err := h.loadRecomputeOriginal(ctx, activityID, userID)
	if err != nil {
		return err
	}
	if original.sidecar != nil {
		flags = flags.forSidecar()
	}
	run := activityRecompute{
		h: h, activityID: activityID, userID: userID, scope: flags, bulk: skipAnalyticsEvent,
	}

	// Parsing can overlap an import. Recheck both the child and parent
	// identities under the writer lock and keep it through reconciliation.
	unlockPostProcess, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, activityID)
	if lockErr != nil {
		return fmt.Errorf("acquire postprocess lock: %w", lockErr)
	}
	defer unlockPostProcess()
	if err := run.checkOriginal(ctx, original.info.ReprocessOriginal); err != nil {
		return err
	}
	if err := h.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, flags.pendingRuleSources()...); err != nil {
		return err
	}

	devicesOnly := recomputeDevicesOnly(scope)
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
	if err := run.enrichActivity(ctx, finalData, smoothWindow); err != nil {
		return err
	}
	return run.reconcileActivity(ctx, finalData, segColl)
}

func (h *Handler) recomputeTitleOnly(ctx context.Context, activityID, userID string) error {
	info, err := h.DB.GetActivityReprocessInfo(ctx, activityID)
	if err != nil {
		return err
	}
	if info == nil || info.UserID != userID {
		return pgx.ErrNoRows
	}
	if info.ImportPending {
		return errReprocessPending
	}
	if err := h.refreshRecomputeTitle(ctx, userID, activityID); err != nil {
		return fmt.Errorf("auto title recompute: %w", err)
	}
	return nil
}

func (h *Handler) refreshRecomputeTitle(ctx context.Context, userID, activityID string) error {
	if err := enrichment.RunAutoTitle(ctx, h.DB, userID, activityID); err != nil {
		return err
	}
	h.refreshActivityFilePathBestEffort(ctx, userID, activityID, "")
	return nil
}

func (r *activityRecompute) checkOriginal(ctx context.Context, original database.ReprocessOriginal) error {
	current, err := r.h.DB.GetActivityReprocessInfo(ctx, r.activityID)
	if err != nil {
		return fmt.Errorf("recheck original: %w", err)
	}
	if current == nil || current.UserID != r.userID || current.ReprocessOriginal != original {
		return errReprocessChanged
	}
	if current.ImportPending {
		return errReprocessPending
	}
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
				slog.Error("reprocess: update title/description failed", "id", r.activityID, "error", err)
			}
		}
	}

	rewriteSport := r.scope.doSportType && !info.SportTypeIsManual
	sportType, subType := prepareReprocessSport(data, info, rewriteSport, r.scope.writesMetrics())
	// Trims and splits affect metrics and metadata. The stream and track
	// still cover the whole recording.
	if original.sidecar == nil {
		if err := r.h.keepStoredEditWindow(ctx, r.activityID, info.UserID, data, sportType, subType); err != nil {
			return nil, fmt.Errorf("keep edit window: %w", err)
		}
	}

	if r.scope.doStreams {
		if err := r.replaceStreams(ctx, data); err != nil {
			return nil, err
		}
	}
	if r.scope.doSensors {
		if err := r.replaceSensors(ctx, data); err != nil {
			return nil, err
		}
	}
	if r.scope.doDetails {
		if err := r.replaceDetails(ctx, data); err != nil {
			return nil, err
		}
	}
	if err := r.updateMetrics(ctx, original, rewriteSport); err != nil {
		return nil, err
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
