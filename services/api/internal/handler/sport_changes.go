package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// Keep the immediate refresh of an explicit choice. A worker can take over
// every unacknowledged activity, including after an interrupted request.
func (h *Handler) refreshChosenSports(ctx context.Context, userID string, ids []string, skipFilePath bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), database.SportChoiceRefreshTimeout)
	defer cancel()
	job := &database.LeaseJob{JobType: database.JobTypeSportChanges, UserID: userID}
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		item, err := h.DB.ClaimSportChange(ctx, userID, id)
		if err == nil && item != nil {
			err = h.attemptSportChange(ctx, job, item, skipFilePath)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("recording %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (h *Handler) runSportChangeJob(ctx context.Context, job *database.LeaseJob, workerID string, ttl time.Duration) error {
	run, err := h.startUserLeaseRun(ctx, job, workerID, ttl)
	if run == nil {
		return err
	}
	db := h.DB
	defer run.Close()
	budget := newLeaseShortRun()
	for !budget.spent() {
		if run.Ctx().Err() != nil {
			return run.Stopped()
		}
		item, err := db.ClaimSportChange(run.Ctx(), job.UserID, "")
		if err != nil {
			return run.Error(err, silentLeaseJob)
		}
		if item == nil {
			break
		}
		if _, err := run.Begin(item.Version); err != nil {
			return run.Error(errors.Join(err, db.DelaySportChange(run.Ctx(), job.UserID, item, false)), silentLeaseJob)
		}
		if err := h.attemptSportChange(run.Ctx(), job, item, false); err != nil {
			return run.Error(err, silentLeaseJob)
		}
		if run.Ctx().Err() != nil {
			return run.Stopped()
		}
		budget.items++
		if err := run.Advance(); err != nil {
			return run.Error(err, silentLeaseJob)
		}
	}
	if err := run.Complete(database.LeaseJobCompletion{Notify: silentLeaseJob}); err != nil {
		return err
	}
	h.restartQueuedLeaseJob(ctx, database.JobTypeSportChanges, job.UserID, 0, db.CountSportChanges, db.InsertSportChangeJob)
	return nil
}

// A panic in either the immediate or the scheduled refresh affects only
// this recording. On a clean exit release any work that is still pending.
func (h *Handler) attemptSportChange(ctx context.Context, job *database.LeaseJob, item *database.SportChange, skipFilePath bool) error {
	err := database.RecoverLeaseItem(job, item.ActivityID, func() error {
		return h.refreshSportChange(ctx, job.UserID, item, skipFilePath)
	})
	if err == nil && !skipFilePath {
		return nil
	}
	busy := database.IsRecordingGroupBusy(err) || errors.Is(err, pmc.ErrRecalcLockTimeout) || errors.Is(err, errCompanionChanged)
	if err != nil {
		slog.Warn("sport refresh will retry", "activity_id", item.ActivityID, "error", err)
	}
	return h.DB.DelaySportChange(ctx, job.UserID, item, err != nil && !busy && ctx.Err() == nil)
}

func (h *Handler) refreshSportChange(ctx context.Context, userID string, item *database.SportChange, skipFilePath bool) error {
	id := item.ActivityID
	lockCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	unlock, err := h.DB.AcquireActivityPostProcessLock(lockCtx, id)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) {
		return database.ErrFusionOperationInProgress
	}
	if err != nil {
		return err
	}
	defer unlock()
	if err := database.CheckGroupRestoreTx(ctx, h.DB.Pool, userID); err != nil {
		return err
	}
	info, err := h.DB.GetActivityReprocessInfo(ctx, id)
	if err != nil || info == nil || info.UserID != userID {
		return err
	}
	if info.ImportPending || info.TotalsUnavailable {
		return database.ErrFusionOperationInProgress
	}
	recording, missing := h.sportRecording(ctx, item, info)
	if missing != nil && !classifyOriginalFileError(missing).permanent {
		return missing
	}
	act, segments, err := h.DB.ApplySportChange(ctx, item, info, recording)
	if err != nil {
		return fmt.Errorf("apply sport to totals: %w", err)
	}
	res, err := h.recomputeStreamDerivedLocked(ctx, database.DerivedRecomputeItem{ActivityID: id}, userID)
	if err != nil {
		return err
	}
	if err := h.DB.RebuildActivityHeatmapAtomic(ctx, userID, id); err != nil {
		return err
	}
	if err := errors.Join(h.refreshCrossActivityResults(ctx, userID, segments, res.Curve)...); err != nil {
		return err
	}
	// Do not acknowledge missing storage. A later mount can restore the
	// original, including its format-specific timing.
	if missing != nil || skipFilePath {
		return missing
	}
	if refresh := h.activitySync().RefreshFilePath; refresh != nil {
		if err := refresh(ctx, userID, id); err != nil {
			return err
		}
	}
	if err := h.writeActivityMetaCompanion(ctx, userID, id); err != nil {
		return err
	}
	return h.DB.FinishSportChange(ctx, item, act)
}

// Edits use only the retained points. A missing original uses stored points,
// but a transient failure to read an existing original must be retried.
func (h *Handler) sportRecording(ctx context.Context, item *database.SportChange, info *database.ReprocessInfo) (*model.ActivityData, error) {
	if !item.MovingTime || info.FileID == "" || info.Merged {
		return nil, nil
	}
	id := item.ActivityID
	edited, err := database.IsWindowEdited(ctx, h.DB.Pool, id)
	if err != nil || edited {
		return nil, err
	}
	if info.FileFormat == "manual" || info.FileFormat == "strava_csv" {
		return nil, nil
	}
	loaded, raw, err := h.loadOriginalActivityFile(ctx, id)
	if err != nil {
		return nil, err
	}
	if loaded.UserID != info.UserID || loaded.ReprocessOriginal != info.ReprocessOriginal {
		return nil, database.ErrFusionOperationInProgress
	}
	data, err := importutil.ParseRecording(loaded, raw)
	if err != nil {
		// Parsing verifies the hash before decoding. The file reference
		// is checked again under lock before applying the stored points.
		slog.Warn("sport refresh: using stored points for an unusable recording", "activity_id", id, "error", err)
		return nil, nil
	}
	if len(data.Streams) < 2 {
		return nil, nil
	}
	return data, nil
}
