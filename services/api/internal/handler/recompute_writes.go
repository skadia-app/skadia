package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A device-only request reports a protected assignment. A broader run keeps
// the configured recorder and proceeds with the remaining scopes.
func (r *activityRecompute) assignRecorder(ctx context.Context, data *model.ActivityData, devicesOnly bool) error {
	d := data.RecordingDevice
	if d == nil || (model.IsExportedRecorder(d.Type, d.ManufacturerID, d.ProductID) && data.SourceDevice == "") {
		return nil
	}
	if err := r.h.DB.SetRuleSourcesUnavailable(ctx, r.userID, r.activityID, true, "recorder"); err != nil {
		return err
	}
	d.UserID, d.SeenAt = r.userID, data.StartedAt
	if err := r.h.DB.ReprocessRecordingDevice(ctx, r.activityID, *d, r.bulk); err != nil {
		if devicesOnly || !errors.Is(err, database.ErrRecorderConfigured) {
			return fmt.Errorf("reprocess recording device: %w", err)
		}
		slog.Warn("reprocess: kept configured recording device", "activity_id", r.activityID)
		return nil
	}
	return r.markSourcesReady(ctx, "recorder")
}

// Commit streams, track and any elevation decision together. If the elevation
// model lacks coverage, the decision falls back to the recorded altitude.
func (r *activityRecompute) replaceStreams(ctx context.Context, data *model.ActivityData) error {
	var demTotals database.TotalsChange
	err := r.h.DB.WithActivityStreamsLock(ctx, r.activityID, func(tx pgx.Tx) error {
		demStream, _, err := r.h.DB.ReapplyDEMToParsedStreamsTx(ctx, tx, r.activityID, data.Streams)
		if err != nil {
			return err
		}
		if err := r.h.replaceStreamsAndTrackTx(ctx, tx, r.activityID, r.userID, data); err != nil {
			return err
		}
		if demStream != database.DEMStreamUnchanged {
			ch, err := r.h.DB.ApplyActivityTotalsTx(ctx, tx, r.activityID, database.TotalsOptions{
				DEMStream:         demStream,
				Bulk:              r.bulk,
				AltitudeRewritten: true,
			})
			if err != nil {
				return fmt.Errorf("apply totals after DEM: %w", err)
			}
			demTotals = ch
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := r.h.DB.AfterTotalsChange(ctx, demTotals); err != nil {
		return fmt.Errorf("after totals change: %w", err)
	}
	return nil
}

func (r *activityRecompute) registerDetailMetadata(ctx context.Context, data *model.ActivityData) {
	// Developer field definitions (idempotent upsert)
	if len(data.DeveloperFieldDefs) > 0 {
		if err := r.h.DB.UpsertDeveloperFieldDefs(ctx, data.DeveloperFieldDefs); err != nil {
			slog.Warn("reprocess: upsert developer field defs failed", "id", r.activityID, "error", err)
		}
	}

	// Workout + link to activity
	if data.Workout != nil {
		workoutID, err := r.h.DB.UpsertWorkout(ctx, r.userID, *data.Workout, data.WorkoutSteps)
		if err != nil {
			slog.Warn("reprocess: upsert workout failed", "id", r.activityID, "error", err)
		} else if workoutID != "" {
			if err := r.h.DB.SetActivityWorkoutID(ctx, r.activityID, workoutID); err != nil {
				slog.Warn("reprocess: set activity workout id failed", "id", r.activityID, "error", err)
			}
		}
	}
}

// The metrics transaction owns the complete selection when it rewrites
// timing evidence. Without metrics, the recording writer queues a recheck
// before the separate totals pass.
func (r *activityRecompute) updateMetrics(ctx context.Context, original *recomputeOriginal, rewriteSport bool) error {
	rows := database.RecordingRows{
		Details:         r.scope.doDetails,
		Bulk:            r.bulk,
		Sensors:         r.scope.doSensors,
		KeepLapsIfEmpty: r.scope.doDetails && !r.scope.writesMetrics(),
		// Stream reprocessing retains existing intervals when the file has none.
		RRIntervals: r.scope.doStreams && len(original.data.RRIntervals) > 0,
	}
	if !r.scope.writesMetrics() {
		write, err := r.h.DB.ReplaceRecordingRows(ctx, r.userID, r.activityID, original.data, original.data, rows)
		if err != nil {
			return err
		}
		r.recordSkippedRows(write)
		// Totals depend on streams, timer events and sensor data.
		if r.scope.replacesChildRows() {
			if _, err := r.h.DB.ApplyActivityTotals(ctx, r.activityID, database.TotalsOptions{Bulk: r.bulk, Recording: write}); err != nil {
				return fmt.Errorf("apply totals: %w", err)
			}
		}
		return nil
	}

	// Only a requested, non-manual sport rewrite may sync the modifier tags.
	var err error
	if original.sidecar != nil {
		err = r.h.DB.UpdateSidecarActivityMetrics(ctx, r.activityID, original.data, database.SidecarMetricsOptions{
			IncludeSportAndModifiers: rewriteSport,
			Bulk:                     r.bulk,
			ManualEntry:              original.info.FileFormat == "manual",
		})
	} else {
		var write database.RecordingWrite
		write, err = r.h.DB.ReplayParserMetrics(ctx, r.activityID, original.info, original.data, rewriteSport, rows)
		if err == nil {
			r.recordSkippedRows(write)
		}
	}
	if err != nil {
		return fmt.Errorf("update metrics: %w", err)
	}
	return nil
}

func (r *activityRecompute) recordSkippedRows(write database.RecordingWrite) {
	r.recordingWrite = write
	if write.SkippedSensors || write.SkippedApps {
		r.skipped = append(r.skipped, "sensors")
	}
	if write.SkippedIntervals {
		r.skipped = append(r.skipped, "streams")
	}
	if write.SkippedDetails {
		stage := "details"
		if !r.scope.doDetails {
			stage = "metrics"
		}
		r.skipped = append(r.skipped, stage)
	}
}
