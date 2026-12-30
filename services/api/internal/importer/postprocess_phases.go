package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/runningform"
)

// A failure writing dependent recording rows does not cancel independent
// post-processing, but prevents delivery and completion of the import.
type importedContents struct {
	rowsErr error
}

// persistImportedContents prepares the recorded measurements and the inputs
// read by the two import rule phases. recording is the full parsed recording,
// data is the rows stored by this activity, and shown is its displayed part.
func (s *Service) persistImportedContents(
	ctx context.Context,
	userID, activityID string,
	activity *model.Activity,
	recording, data, shown *model.ActivityData,
	fileID, format, filename string,
	options []PostProcessOption,
) (importedContents, error) {
	// Link the original before updating the activity and its referencing rows.
	if !slices.Contains(options, originalLinked) && s.ShadowFS != nil && fileID != "" && activity.ParentID == nil {
		if err := s.DB.LinkActivityOriginalFile(ctx, activityID, fileID, format, filename); err != nil {
			return importedContents{}, fmt.Errorf("link activity original: %w", err)
		}
	} else if fileID == "" && !slices.Contains(options, originalLinked) {
		// An enrichment without a new file must preserve the identity of
		// any existing original, including manual and CSV sidecars.
		if err := s.DB.UpdateActivityFileInfoWithoutStoredFile(ctx, activityID, format, filename); err != nil {
			return importedContents{}, fmt.Errorf("record activity file info: %w", err)
		}
	}

	// Scalar preparation must not start a competing weather writer.
	scalar := *shown
	scalar.IsVirtual, scalar.IsElectric, scalar.IsIndoor = activity.IsVirtual, activity.IsElectric, activity.IsIndoor
	scalar.SportType, scalar.SubType = activity.SportType, ""
	if activity.SubType != nil {
		scalar.SubType = *activity.SubType
	}
	stageErr := enrichment.RunImportStage1(ctx, s.DB, userID, activityID, &scalar, s.Stage1Deps)

	// Only clear dependent rows after the stream, track and privacy mask
	// have all committed. A failed track insert preserves the previous data.
	if err := s.replaceParsedStreams(ctx, activityID, userID, recording, data.Streams); err != nil {
		return importedContents{}, fmt.Errorf("replace streams: %w", err)
	}
	write, rowsErr := s.DB.ReplaceRecordingRows(ctx, userID, activityID, data, shown, database.AllRecordingRows())

	// A previous recorder without verifiable file provenance must remain
	// linked but unavailable to rules until a file establishes its identity.
	recorderOK := activity.RecordingDeviceID == nil && data.RecordingDevice == nil

	if data.RecordingDevice != nil {
		data.RecordingDevice.UserID = userID
		data.RecordingDevice.SeenAt = data.StartedAt
		deviceID, err := s.DB.UpsertHWDevice(ctx, *data.RecordingDevice)
		if err != nil {
			slog.Error("upsert recording device failed", "activity", activityID, "reason", importdiag.LogReason(err))
		} else if deviceID != "" {
			if err := s.DB.SetRecordingDeviceID(ctx, activityID, deviceID); err != nil {
				slog.Error("set recording device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
			} else {
				recorderOK = true
			}
		}
	}

	sensorsOK := rowsErr == nil && RegisterRecordingSensors(ctx, s.DB, userID, activityID, data, write)

	// Developer field definitions (idempotent upsert, no FK dependency)
	if len(data.DeveloperFieldDefs) > 0 {
		if err := s.DB.UpsertDeveloperFieldDefs(ctx, data.DeveloperFieldDefs); err != nil {
			slog.Error("upsert developer field defs failed", "reason", importdiag.LogReason(err))
		}
	}

	// Workout + link to activity
	if data.Workout != nil {
		workoutID, err := s.DB.UpsertWorkout(ctx, userID, *data.Workout, data.WorkoutSteps)
		if err != nil {
			slog.Error("upsert workout failed", "reason", importdiag.LogReason(err))
		} else if workoutID != "" {
			if err := s.DB.SetActivityWorkoutID(ctx, activityID, workoutID); err != nil {
				slog.Error("set activity workout id failed", "reason", importdiag.LogReason(err))
			}
		}
	}

	// Value plausibility: store the parsed totals as file values, check them
	// against the stored stream and write the effective totals before the
	// steps below read them. The stream enrichment re-evaluates them after
	// its lift detection (lift segments are a check input) and before stops,
	// ascents and intervals read the effective stream. Runs without GPS too;
	// the check's eligibility decides. The steps below compute every
	// derived result on the effective stream, so neither call enqueues the
	// stream-only recompute (DerivedFollows).
	if err := s.applyImportedTotals(ctx, activityID, shown, write); err != nil {
		return importedContents{}, errors.Join(rowsErr, fmt.Errorf("apply imported totals: %w", err))
	}
	ready := []string{"totals"}
	if stageErr == nil {
		ready = append(ready, "stage1", "light")
	} else {
		slog.Warn("import scalar enrichment failed", "activity_id", activityID, "reason", importdiag.LogReason(stageErr))
	}
	if sensorsOK {
		ready = append(ready, "sensors")
	}
	if recorderOK {
		ready = append(ready, "recorder")
	}
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, false, ready...); err != nil {
		return importedContents{}, errors.Join(rowsErr, err)
	}
	return importedContents{rowsErr: rowsErr}, nil
}

// deriveImportedSummary applies the rules before reading the derived, effective
// stream. Best efforts and running form continue to share that single read.
func (s *Service) deriveImportedSummary(ctx context.Context, userID, activityID string, shown *model.ActivityData, fresh bool) (*model.Activity, error) {
	activity, err := s.processRulePhases(ctx, userID, activityID, shown, fresh)
	if err != nil {
		return nil, fmt.Errorf("postprocess rules: %w", err)
	}
	if err := s.DB.RebuildActivityHeatmapAtomic(ctx, userID, activityID); err != nil {
		return nil, fmt.Errorf("import heatmap: %w", err)
	}

	// Best Efforts + Running Form share a single stream load.
	// Running Form is valid for canonical running subtypes, including trail,
	// indoor, track, and virtual runs when the imported stream carries running dynamics.
	isRunning := activity.SportType == "running"
	if !isRunning {
		if err := s.DB.UpdateRunningForm(ctx, activityID, nil, nil, nil, nil, nil, nil); err != nil {
			return nil, fmt.Errorf("clear running form: %w", err)
		}
	}
	if s.BestEfforts != nil || isRunning {
		// Effective per-point distance (best efforts); running form reads no
		// governed column and shares the load.
		stream, _, streamErr := s.DB.GetEffectiveStreamPoints(ctx, activityID)

		if s.BestEfforts != nil {
			if streamErr != nil {
				slog.Warn("postprocess: get stream points for best efforts failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(streamErr))
			} else {
				info, err := s.DB.GetBestEffortActivityInfo(ctx, activityID)
				if err != nil {
					slog.Warn("postprocess: get best effort activity info failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(err))
				} else if info != nil {
					if _, err := s.BestEfforts.ComputeForActivity(ctx, *info, stream); err != nil {
						slog.Warn("postprocess: compute best efforts failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(err))
					}
				}
			}
		}

		if isRunning {
			if streamErr != nil {
				slog.Warn("postprocess: get stream points for running form failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(streamErr))
			} else if rfResult := runningform.Compute(stream); rfResult != nil {
				tier := rfResult.Tier
				dutyFactor := nilIfNaN(rfResult.DutyFactor)
				verticalRatio := nilIfNaN(rfResult.VerticalRatio)
				gctAsymmetry := nilIfNaN(rfResult.GCTAsymmetry)
				fatigueDuty := nilIfNaN(rfResult.FatigueDuty)
				fatigueVR := nilIfNaN(rfResult.FatigueVR)
				if err := s.DB.UpdateRunningForm(ctx, activityID,
					dutyFactor, verticalRatio, gctAsymmetry,
					fatigueDuty, fatigueVR, &tier); err != nil {
					slog.Warn("postprocess: update running form failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(err))
				}
			}
		}
	}
	return activity, nil
}

// publishImportResults performs the existing best-effort notifications and file
// metadata refresh, even if recording rows could not be replaced. The upload
// event alone requires successfully stored rows.
func (s *Service) publishImportResults(
	ctx context.Context,
	userID, activityID, fileID string,
	recording, shown *model.ActivityData,
	activity *model.Activity,
	rowsReady bool,
) {
	// Publish NATS events
	if rowsReady && s.ActivityUploadedPublisher != nil {
		evt := event.ActivityUploadedEvent{
			ActivityID: activityID,
			UserID:     userID,
			SportType:  activity.SportType,
			HasGPS:     activity.HasGPS,
		}
		if err := s.ActivityUploadedPublisher.PublishActivityUploaded(evt); err != nil {
			slog.Error("event publish failed", "reason", importdiag.LogReason(err))
		}
	}
	if s.AnalyticsInvalidator != nil {
		if err := s.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("analytics invalidate failed", "user_id", userID, "reason", importdiag.LogReason(err))
		}
	}

	// Write .meta v3 companion sidecar (backup/restore without DB).
	// Skip for multisport children — they share the parent's file.
	isChild := activity != nil && activity.ParentID != nil
	if !isChild {
		s.writeMetaCompanionAndRefreshActivityFile(ctx, userID, activityID, fileID, shown, activity)
	}

	// Bump the fusion cache invalidation sequence/timestamp now that GPS streams
	// and tracks are committed (covering immediate GET /fusion-queue runs that
	// happened before InsertStreams committed, as well as StrategyReplaceAll),
	// then re-arm the trailing post-import debounce.
	if recording.HasGPS && s.DB != nil {
		if err := s.DB.InvalidateFusionCache(ctx, userID); err != nil {
			slog.Warn("activity post-processed: invalidate fusion cache failed", "user_id", userID, "reason", importdiag.LogReason(err))
		}
	}
}
