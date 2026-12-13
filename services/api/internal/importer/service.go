package importer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"math"

	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/runningform"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SegmentMatcherFunc is a callback that runs background segment matching and lap detection.
// The handler package provides the concrete implementation.
type SegmentMatcherFunc func(activityID, userID, sportType, subType string, gearID *string, activityDate time.Time)

// ActivityFileRefresher refreshes a linked original activity file path after
// post-processing has populated schema-relevant activity fields.
type ActivityFileRefresher func(ctx context.Context, userID, activityID, fileID string)

type metaCompanionWriter func(ctx context.Context, userID, activityID, fileID string, data *model.ActivityData, activity *model.Activity)

// ActivityPhotoCreateGuard is called after duplicate/replacement classification
// but before storing bytes for a new activity photo row. The returned release
// function, when non-nil, is held until ProcessPhoto finishes.
type ActivityPhotoCreateGuard func(ctx context.Context, userID, activityID string) (release func(), err error)

var ErrActivityPhotoLimitExceeded = errors.New("activity photo limit exceeded")

type PhotoProcessOptions struct {
	EnforceActivityPhotoLimit bool
	NetStorageFileID          string
}

type ActivityPhotoLimitError struct {
	ActivityID string
	Limit      int
	Current    int
}

func (e *ActivityPhotoLimitError) Error() string {
	return fmt.Sprintf("activity photo limit exceeded for activity %s: %d/%d", e.ActivityID, e.Current, e.Limit)
}

func (e *ActivityPhotoLimitError) Is(target error) bool {
	return target == ErrActivityPhotoLimitExceeded
}

// Service holds shared dependencies needed to run post-insert processing steps
// after an activity has been written to the database. It is used by the upload
// handler and will be reused by the cross-platform import pipeline so that all
// import paths go through the same post-processing logic.
type Service struct {
	DB       *database.DB
	ShadowFS shadowfs.ShadowFS

	// Segregated publisher interfaces. Production wires all four fields to the
	// same *event.Publisher; tests can substitute fakes per-method. Each may be
	// nil when NATS is not configured — call sites must guard with a nil-check
	// before publishing.
	ActivityUploadedPublisher event.ActivityUploadedPublisher
	AnalyticsInvalidator      event.AnalyticsInvalidator
	PhotoEmbedPublisher       event.PhotoEmbedPublisher

	// Callback for segment matching that lives in the handler package to
	// avoid circular imports. Optional (nil is safe – the step is skipped).
	SegmentMatcher SegmentMatcherFunc

	// GraphReader returns the tile-level graph for surface enrichment, read
	// per import because routing tiles may appear or change while the
	// process runs. Optional — nil, or a nil result when no tiles are loaded.
	GraphReader func() routing.GraphReader

	// PMC is the PMC service used to immediately compute TSS after import.
	// Optional — nil is safe; TSS will be populated on the next recompute.
	PMC *pmc.Service

	// BestEfforts is the BestEfforts service used to compute effort PRs after import.
	// Optional — nil is safe; best efforts will be populated on the next manual recalc.
	BestEfforts *bestefforts.Service

	// PostImportHook is called once after a successful activity import.
	// Used to trigger fusion queue recompute. Optional — nil is safe.
	PostImportHook func(ctx context.Context, userID string)
	// PostImportDebounce coalesces bursts of successful activity imports before
	// PostImportHook runs. Zero uses the production default.
	PostImportDebounce time.Duration

	// ActivityFileRefresher updates local ShadowFS paths after enrichment/rules
	// have finalized schema-relevant activity fields. Optional — nil is safe.
	ActivityFileRefresher ActivityFileRefresher

	// ActivityPhotoCreateGuard enforces parent media limits for new activity
	// photo rows. It is not called for duplicates, EXIF-only enrichment, or
	// replacements because those do not increase the visible parent count.
	ActivityPhotoCreateGuard ActivityPhotoCreateGuard

	metaCompanionWriter metaCompanionWriter

	// Stage1Deps overrides the external dependencies (WeatherFetcher,
	// ReverseGeocoder) used by RunStage1 in PostProcess. When nil,
	// production defaults are used (real HTTP weather + PostGIS geocoder).
	// Set only in integration tests to avoid network calls.
	Stage1Deps *enrichment.Stage1Deps

	postImportMu     sync.Mutex
	postImportTimers map[string]*time.Timer
	postImportClosed bool
}

// NewService constructs a Service with the provided dependencies.
// segmentMatcher may be nil; the step will be skipped. Publisher interfaces
// are wired by the caller after construction (see cmd/api/main.go) so that
// untyped-nil semantics survive when NATS is unavailable.
func NewService(
	db *database.DB,
	store shadowfs.ShadowFS,
	segmentMatcher SegmentMatcherFunc,
) *Service {
	return &Service{
		DB:             db,
		ShadowFS:       store,
		SegmentMatcher: segmentMatcher,
	}
}

const (
	defaultPostImportDebounce = 15 * time.Second
	postImportHookTimeout     = 30 * time.Second
)

// Close stops and clears all pending debounced post-import timers and prevents
// new timers from being armed during graceful shutdown.
func (s *Service) Close() {
	s.postImportMu.Lock()
	s.postImportClosed = true
	for userID, timer := range s.postImportTimers {
		timer.Stop()
		delete(s.postImportTimers, userID)
	}
	s.postImportMu.Unlock()
}

func (s *Service) schedulePostImportHook(_ context.Context, userID string) {
	if s.PostImportHook == nil || userID == "" {
		return
	}
	delay := s.PostImportDebounce
	if delay <= 0 {
		delay = defaultPostImportDebounce
	}

	s.postImportMu.Lock()
	if s.postImportClosed {
		s.postImportMu.Unlock()
		return
	}
	if s.postImportTimers == nil {
		s.postImportTimers = make(map[string]*time.Timer)
	}
	if existing := s.postImportTimers[userID]; existing != nil {
		existing.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		s.postImportMu.Lock()
		if s.postImportClosed || s.postImportTimers[userID] != timer {
			s.postImportMu.Unlock()
			return
		}
		delete(s.postImportTimers, userID)
		s.postImportMu.Unlock()

		hookCtx, cancel := context.WithTimeout(context.Background(), postImportHookTimeout)
		defer cancel()
		s.PostImportHook(hookCtx, userID)
	})
	s.postImportTimers[userID] = timer
	s.postImportMu.Unlock()
}

// replaceParsedStreams stores the parsed stream points, track and privacy mask in
// one transaction under the activity's stream lock (inner to
// activity_postprocess:<id>): the replacement deletes and inserts
// atomically, so concurrent writers cannot interleave clear and insert.
//
// While the elevation decision is dem, the elevation model is re-applied to
// the parsed altitude first (stored only when it covers every GPS point),
// and the decision is evaluated against the outcome in the same
// transaction: the model altitude clears a dem_unavailable fallback, the
// recorded altitude sets it. Stored altitude and decision therefore never
// disagree after a commit, even when the post-processing stops before its
// totals call or another stream rewrite runs before it. The parallel groups
// may still be writing check inputs (sensors, track); the totals call after
// them re-evaluates with the complete inputs. Every derived result is
// recomputed by the post-processing itself (DerivedFollows).
//
// A failing totals call after the model altitude was applied does not fail
// the import: the transaction is rolled back and the parsed stream is
// stored again with its recorded altitude, which records the
// dem_unavailable fallback (DEMStreamUncorrected); a later rewrite applies
// the elevation model again. Only when that totals call fails as well is
// the error returned, because recorded altitude under a dem decision
// without the fallback would contradict the decision.
//
// Lock order: stream lock → decision rows (ReapplyDEMToParsedStreamsTx) →
// activity row (streams_rev, then ApplyActivityTotalsTx), the order of every
// other writer of decision rows.
func (s *Service) replaceParsedStreams(ctx context.Context, activityID, userID string, data *model.ActivityData) error {
	streams := data.Streams
	// The elevation model rewrite replaces the altitude pointers in place;
	// the parsed ones are kept for the fallback.
	parsed := make([]*float64, len(streams))
	for i := range streams {
		parsed[i] = streams[i].AltitudeM
	}
	var demTotals database.TotalsChange
	keepRecorded := false
	for {
		var st database.DEMStreamState
		var totalsErr error
		err := s.DB.WithActivityStreamsLock(ctx, activityID, func(tx pgx.Tx) error {
			var err error
			if keepRecorded {
				st, err = s.DB.KeepRecordedAltitudeForParsedStreamsTx(ctx, tx, activityID)
			} else {
				st, _, err = s.DB.ReapplyDEMToParsedStreamsTx(ctx, tx, activityID, streams)
			}
			if err != nil {
				return err
			}
			if err := s.DB.ReplaceStreamsTx(ctx, tx, activityID, streams); err != nil {
				return err
			}
			if err := s.DB.ReplaceTrackTx(ctx, tx, activityID, userID, data); err != nil {
				return fmt.Errorf("replace track: %w", err)
			}
			if st == database.DEMStreamUnchanged {
				return nil
			}
			ch, err := s.applyTotalsAfterElevationModelTx(ctx, tx, activityID, st)
			if err != nil {
				totalsErr = fmt.Errorf("apply totals after elevation model: %w", err)
				return totalsErr
			}
			demTotals = ch
			return nil
		})
		if err != nil && totalsErr != nil && st == database.DEMStreamApplied && ctx.Err() == nil {
			slog.Warn("postprocess: totals after the elevation model failed; storing the recorded altitude with the elevation model fallback",
				"activity_id", activityID, "error", totalsErr)
			for i := range streams {
				streams[i].AltitudeM = parsed[i]
			}
			keepRecorded = true
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	if err := s.DB.AfterTotalsChange(ctx, demTotals); err != nil {
		slog.Warn("postprocess: after totals change failed (non-fatal)", "activity_id", activityID, "error", err)
	}
	return nil
}

// replaceStreamsTotalsFault, when set (tests only), is called before the
// totals call of replaceParsedStreams with the elevation model state; an
// error it returns stands in for a failing totals call.
var replaceStreamsTotalsFault func(st database.DEMStreamState) error

// applyTotalsAfterElevationModelTx is the totals call of replaceParsedStreams
// for the elevation model state st of its stream write.
func (s *Service) applyTotalsAfterElevationModelTx(ctx context.Context, tx pgx.Tx, activityID string, st database.DEMStreamState) (database.TotalsChange, error) {
	if replaceStreamsTotalsFault != nil {
		if err := replaceStreamsTotalsFault(st); err != nil {
			return database.TotalsChange{}, err
		}
	}
	return s.DB.ApplyActivityTotalsTx(ctx, tx, activityID, database.TotalsOptions{
		DEMStream:         st,
		AltitudeRewritten: true,
		DerivedFollows:    true,
	})
}

// applyImportedTotals stores the parsed totals as file values and
// re-evaluates the activity once the parallel post-processing groups have
// written every check input. The elevation model state of the stream write
// was decided together with that write (replaceParsedStreams), so the call
// trusts the stored decision (DEMStreamUnchanged) and cannot carry a stale
// state over a stream rewrite that ran in between.
func (s *Service) applyImportedTotals(ctx context.Context, activityID string, data *model.ActivityData) error {
	_, err := s.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{
		File:           FileTotals(data),
		DerivedFollows: true,
	})
	return err
}

type PostProcessOption int

// ArchivePreviousOriginal archives only the original displaced by this
// successful upload, while the activity lock is still held.
const ArchivePreviousOriginal PostProcessOption = iota

// PostProcess runs all post-insert steps for a newly stored activity:
//  1. Phase 0 (sequential): original file linkage + Stage 1 Enrichment + ApplyRulesToActivity
//  2. Phase 1: replace streams and track atomically, then refresh in parallel:
//     Heatmap, RR-Intervals, Sensors+Devices, Laps, Splits, SplitSummaries,
//     Lengths, ClimbPro, TimeInZones, Events, Sets, Jumps, HrData, SegmentLaps
//  3. DeveloperFieldDefs, Workout + Link, Stream-Enrichment, NATS Events, Shadow FS, Segment-Matching
func (s *Service) PostProcess(
	ctx context.Context,
	userID, activityID string,
	data *model.ActivityData,
	fileID, format, filename string,
	options ...PostProcessOption,
) error {
	// Serialize the entire PostProcess pipeline per activity (local keyed lock
	// + bounded semaphore + cross-replica session advisory lock, strictly outer
	// to activity_streams:<id>) so concurrent imports/re-imports cannot
	// interleave clear + insert or starve the DB connection pool.
	unlockPostProcess, err := s.acquirePostProcessLocks(ctx, activityID)
	if err != nil {
		return err
	}
	defer unlockPostProcess()

	// Resolve activity from DB to get full model (GearID etc.)
	activity, err := s.DB.GetActivity(ctx, activityID)
	if err != nil {
		return fmt.Errorf("postprocess load activity: %w", err)
	}
	if activity == nil || activity.UserID != userID {
		return fmt.Errorf("postprocess load activity: %w", pgx.ErrNoRows)
	}
	// A second worker may have finished while this attempt stored its
	// original or waited for the lock. Never clear a completed recording.
	if hash := data.ImportPendingHash; hash != "" {
		if activity.ImportPendingHash == nil && activity.FileHash != nil && *activity.FileHash == hash {
			return nil
		}
		if activity.ImportPendingHash == nil || *activity.ImportPendingHash != hash || hash != data.FileHash {
			return fmt.Errorf("postprocess import identity changed")
		}
	}

	// Settle equipment recorded by the assignment trigger before giving up
	// the activity lock, even if a later import step fails or is cancelled.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.DB.FinishRuleGearImport(cleanup, userID, activityID, false); err != nil {
			slog.Error("finish gear import", "activity_id", activityID, "error", err)
		}
	}()

	// Guard against wiping child tables / stored streams when an incoming
	// replacement carries no stream points for an activity that already has streams.
	if len(data.Streams) == 0 {
		hasStreams, checkErr := s.DB.HasStreamPoints(ctx, activityID)
		if checkErr != nil {
			return fmt.Errorf("postprocess check existing streams: %w", checkErr)
		}
		if hasStreams {
			slog.Warn("postprocess: refusing empty stream replacement for activity with stored streams",
				"activity_id", activityID)
			return fmt.Errorf("postprocess activity %s: %w", activityID, database.ErrEmptyStreamReplacement)
		}
	}

	// Link the original before parallel writers update the same activity
	// and insert referencing rows. Concurrent lock upgrades can deadlock
	// and leave the stored file without its matching format.
	var replacedFileID string
	if s.ShadowFS != nil && fileID != "" && activity.ParentID == nil {
		if err := s.DB.LinkActivityOriginalFile(ctx, activityID, fileID, format, filename); err != nil {
			return fmt.Errorf("link activity original: %w", err)
		}
		if activity.FileID != nil && *activity.FileID != fileID && slices.Contains(options, ArchivePreviousOriginal) {
			replacedFileID = *activity.FileID
		}
	} else if fileID == "" {
		// An enrichment without a new file must preserve the identity of
		// any existing original, including manual and CSV sidecars.
		if err := s.DB.UpdateActivityFileInfoWithoutStoredFile(ctx, activityID, format, filename); err != nil {
			return fmt.Errorf("record activity file info: %w", err)
		}
	}

	// ── Phase 0 (sequential, MUST run first) ──────────────────────────────
	// RunStage1 + ApplyRulesToActivity set metadata used by subsequent steps.

	// Run for all activities (GPS and non-GPS): Weather/TimeOfDay/Sunrise have internal GPS guards.
	// Non-GPS activities still benefit from TRIMP, Intensity, EF, VI etc.
	// skipStreamEnrichment=true: activity_streams is written in Phase 1 (InsertStreams).
	// RunStreamEnrichment is called explicitly in Phase 2 after g.Wait().
	// skipGeo=true: activity_tracks is written in Phase 1 (InsertTrack).
	// RunImportGeo is called explicitly in Phase 2 after g.Wait().
	enrichment.RunStage1(ctx, s.DB, userID, activityID, data, true, true, s.graphReader(), true, s.Stage1Deps)

	if allRules, err := s.DB.ListRules(ctx, userID); err == nil {
		if rulesErr := automation.ApplyRulesToActivity(ctx, s.DB, activityID, userID, allRules, "on_import"); rulesErr != nil {
			if errors.Is(rulesErr, automation.ErrRulesEnginePaused) {
				slog.Warn("postprocess: on_import rules skipped because rules engine is paused", "activity_id", activityID, "error", rulesErr)
			} else {
				slog.Warn("postprocess: on_import rules failed", "activity_id", activityID, "error", rulesErr)
			}
		}
	}

	// Only clear dependent rows after the stream, track and privacy mask
	// have all committed. A failed track insert preserves the previous data.
	if err := s.replaceParsedStreams(ctx, activityID, userID, data); err != nil {
		return fmt.Errorf("replace streams: %w", err)
	}
	if err := s.clearPostProcessData(ctx, activityID); err != nil {
		return err
	}

	g, gCtx := errgroup.WithContext(ctx)
	g.Go(func() error {
		// Weather stream refinement (background, non-blocking)
		if enrichment.NeedsStreamRefinement(data.HasGPS, data.MinElevationM, data.MaxElevationM, data.ElapsedTimeS) {
			go s.runWeatherStreamRefinement(activityID, userID, data)
		}

		if err := s.DB.DeleteHeatmapData(gCtx, activityID); err != nil {
			return fmt.Errorf("clear heatmap data: %w", err)
		}
		if err := s.DB.DeleteSegmentEffortsByActivity(gCtx, activityID); err != nil {
			return fmt.Errorf("clear segment efforts: %w", err)
		}
		// Heatmap (best-effort, logged only; skip for heatmap-excluded and group-secondary activities)
		if len(data.TrackPoints) >= 2 && !activity.ExcludeFromHeatmap && !activity.IsGroupSecondary {
			var subTypePtr *string
			if data.SubType != "" {
				subTypePtr = &data.SubType
			}
			interval, _ := s.DB.GetUserHeatmapInterval(gCtx, userID)
			if err := s.DB.InsertHeatmapData(gCtx, userID, activityID, data.SportType, subTypePtr, data.StartedAt, interval); err != nil {
				slog.Error("insert heatmap data failed", "error", err)
			}
			s.DB.InvalidateTerraIncognitaCache(gCtx, userID)
		}

		return nil
	})

	// Independent inserts (all best-effort, logged only)
	g.Go(func() error {
		if len(data.RRIntervals) > 0 {
			if err := s.DB.InsertRRIntervals(gCtx, activityID, data.RRIntervals); err != nil {
				slog.Error("insert rr intervals failed", "error", err)
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSensors(gCtx, activityID, data.Sensors); err != nil {
			slog.Error("insert sensors failed", "error", err)
		}
		// Register Recording Device
		if data.RecordingDevice != nil {
			data.RecordingDevice.UserID = userID
			data.RecordingDevice.SeenAt = data.StartedAt
			deviceID, err := s.DB.UpsertHWDevice(gCtx, *data.RecordingDevice)
			if err != nil {
				slog.Error("upsert recording device failed", "activity", activityID, "error", err)
			} else if deviceID != "" {
				if err := s.DB.SetRecordingDeviceID(gCtx, activityID, deviceID); err != nil {
					slog.Error("set recording device id failed", "activity", activityID, "error", err)
				}
			}
		}
		// Register Sensor Devices
		for _, sensor := range data.Sensors {
			if sensor.DeviceUpsert == nil {
				continue
			}
			sensor.DeviceUpsert.UserID = userID
			sensor.DeviceUpsert.SeenAt = data.StartedAt
			deviceID, err := s.DB.UpsertHWDevice(gCtx, *sensor.DeviceUpsert)
			if err != nil {
				slog.Error("upsert sensor device failed", "activity", activityID, "error", err)
				continue
			}
			if deviceID != "" {
				if err := s.DB.SetSensorDeviceID(gCtx, activityID, sensor, deviceID); err != nil {
					slog.Error("set sensor device id failed", "activity", activityID, "error", err)
				}
			}
		}
		// Register Developer App Sensors
		if err := s.DB.InsertDeveloperApps(gCtx, activityID, data.DeveloperApps); err != nil {
			slog.Error("insert developer apps failed", "activity", activityID, "error", err)
		}
		for _, app := range data.DeveloperApps {
			deviceID, err := s.DB.UpsertHWDevice(gCtx, model.DeviceUpsert{
				UserID:      userID,
				Type:        "sensor",
				ProductName: app.AppName,
				SeenAt:      data.StartedAt,
			})
			if err != nil {
				slog.Error("upsert developer app device failed", "activity", activityID, "error", err)
				continue
			}
			if deviceID != "" {
				if err := s.DB.SetDeveloperAppDeviceID(gCtx, activityID, app.ApplicationID, deviceID); err != nil {
					slog.Error("set developer app device id failed", "activity", activityID, "error", err)
				}
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertLaps(gCtx, activityID, data.Laps); err != nil {
			slog.Error("insert laps failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSplits(gCtx, activityID, data.Splits); err != nil {
			slog.Error("insert splits failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSplitSummaries(gCtx, activityID, data.SplitSummaries); err != nil {
			slog.Error("insert split summaries failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertLengths(gCtx, activityID, data.Lengths); err != nil {
			slog.Error("insert lengths failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertClimbProEvents(gCtx, activityID, data.ClimbProEvents); err != nil {
			slog.Error("insert climb pro events failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if len(data.TimeInZoneData) > 0 {
			if err := s.DB.SaveTimeInZones(gCtx, activityID, nil, nil, data.TimeInZoneData); err != nil {
				slog.Error("save time in zones failed", "error", err)
			}
		}
		for lapID, zones := range data.LapTimeInZones {
			id := lapID
			if err := s.DB.SaveTimeInZones(gCtx, activityID, &id, nil, zones); err != nil {
				slog.Warn("save lap time-in-zone", "err", err, "lap_id", id)
			}
		}
		for slID, zones := range data.SegmentLapTimeInZones {
			id := slID
			if err := s.DB.SaveTimeInZones(gCtx, activityID, nil, &id, zones); err != nil {
				slog.Warn("save segment-lap time-in-zone", "err", err, "segment_lap_id", id)
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityEvents(gCtx, activityID, data.Events); err != nil {
			slog.Error("insert activity events failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivitySets(gCtx, activityID, data.Sets); err != nil {
			slog.Error("insert activity sets failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityJumps(gCtx, activityID, data.Jumps); err != nil {
			slog.Error("insert activity jumps failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityHrData(gCtx, activityID, data.HrData); err != nil {
			slog.Error("insert activity hr data failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivitySegmentLaps(gCtx, activityID, data.SegmentLaps); err != nil {
			slog.Error("insert activity segment laps failed", "error", err)
		}
		return nil
	})

	g.Go(func() error {
		if data.DiveSettings != nil {
			data.DiveSettings.ActivityID = activityID
			if err := s.DB.InsertDiveSettings(gCtx, *data.DiveSettings); err != nil {
				slog.Error("insert dive settings failed", "error", err)
			}
		}
		if len(data.DiveGases) > 0 {
			for i := range data.DiveGases {
				data.DiveGases[i].ActivityID = activityID
			}
			if err := s.DB.InsertDiveGases(gCtx, data.DiveGases); err != nil {
				slog.Error("insert dive gases failed", "error", err)
			}
		}
		return nil
	})

	// Wait for all dependent writes before recomputing derived data.
	if err := g.Wait(); err != nil {
		return err
	}

	// ── Phase 2 (post-parallel) ───────────────────────────────────────────

	// Developer field definitions (idempotent upsert, no FK dependency)
	if len(data.DeveloperFieldDefs) > 0 {
		if err := s.DB.UpsertDeveloperFieldDefs(ctx, data.DeveloperFieldDefs); err != nil {
			slog.Error("upsert developer field defs failed", "error", err)
		}
	}

	// Workout + link to activity
	if data.Workout != nil {
		workoutID, err := s.DB.UpsertWorkout(ctx, userID, *data.Workout, data.WorkoutSteps)
		if err != nil {
			slog.Error("upsert workout failed", "error", err)
		} else if workoutID != "" {
			if err := s.DB.SetActivityWorkoutID(ctx, activityID, workoutID); err != nil {
				slog.Error("set activity workout id failed", "error", err)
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
	if err := s.applyImportedTotals(ctx, activityID, data); err != nil {
		slog.Warn("postprocess: apply activity totals failed (non-fatal)", "activity_id", activityID, "error", err)
	}

	// Stream-Enrichment runs AFTER InsertStreams (Phase 1) to avoid race condition
	// where activity_streams is still empty.
	if data.HasGPS {
		var streamSettings enrichment.StreamEnrichmentSettings
		if s, err := s.DB.GetEnrichmentSettings(ctx, userID); err != nil {
			slog.Warn("postprocess: could not load enrichment settings for stream enrichment", "user_id", userID, "error", err)
			streamSettings = enrichment.AllStreamEnabled()
		} else {
			streamSettings = enrichment.StreamSettingsFromModel(s)
		}
		streamSettings.DerivedFollows = true
		if err := enrichment.RunStreamEnrichment(ctx, s.DB, userID, activityID, streamSettings); err != nil {
			slog.Warn("postprocess: stream enrichment failed (non-fatal)", "activity_id", activityID, "error", err)
		}
	}

	// Geo queries read activity_tracks.track_full after InsertTrack.
	if data.HasGPS {
		enrichment.RunImportGeo(ctx, s.DB, userID, activityID, data.SportType, data.IsVirtual, s.graphReader())
	}
	if err := s.DB.RefreshActivityVisitedCountries(ctx, activityID); err != nil {
		slog.Warn("postprocess: refresh visited countries failed", "activity_id", activityID, "error", err)
	}

	if err := enrichment.RunAutoTitle(ctx, s.DB, userID, activityID); err != nil {
		slog.Warn("postprocess: auto title failed (non-fatal)", "activity_id", activityID, "error", err)
	}

	// Trigger on_enrichment_complete rules after all synchronous enrichment steps finish.
	if allRules, err := s.DB.ListRules(ctx, userID); err == nil {
		if rulesErr := automation.ApplyRulesToActivity(ctx, s.DB, activityID, userID, allRules, "on_enrichment_complete"); rulesErr != nil {
			if errors.Is(rulesErr, automation.ErrRulesEnginePaused) {
				slog.Warn("on_enrichment_complete rules skipped because rules engine is paused", "activity_id", activityID, "error", rulesErr)
			} else {
				slog.Warn("on_enrichment_complete rules failed", "activity_id", activityID, "error", rulesErr)
			}
		}
	}

	if freshActivity, err := s.DB.GetActivity(ctx, activityID); err == nil && freshActivity != nil {
		activity = freshActivity
	} else if err != nil {
		slog.Warn("postprocess: refresh activity snapshot failed before sidecar write", "activity_id", activityID, "error", err)
	}

	// Compute TSS immediately after import so computed_tss is populated
	// without requiring a manual recompute. Runs after InsertStreams (Phase 1)
	// so power/HR/speed streams are available for stream-based TSS methods.
	if s.PMC != nil {
		sport := data.FitSportID
		sub := data.FitSubSportID
		var avgPower, avgHR, distM *float64
		if data.AvgPowerW > 0 {
			v := data.AvgPowerW
			avgPower = &v
		}
		if data.AvgHeartRate > 0 {
			v := data.AvgHeartRate
			avgHR = &v
		}
		// Distance and moving time are the effective totals of the
		// refreshed snapshot (ApplyActivityTotals above).
		movingS := 0
		if activity.MovingTimeS != nil {
			movingS = *activity.MovingTimeS
		}
		if activity.DistanceM != nil && *activity.DistanceM > 0 {
			v := *activity.DistanceM
			distM = &v
		}
		if err := s.PMC.ComputeActivityTSS(ctx, userID, activityID,
			sport, sub, movingS, avgPower, avgHR, distM, data.StartedAt); err != nil {
			slog.Warn("postprocess: ComputeActivityTSS failed (non-fatal)", "activity_id", activityID, "error", err)
		}
	}

	// Best Efforts + Running Form share a single stream load.
	// Running Form is valid for canonical running subtypes, including trail,
	// indoor, track, and virtual runs when the imported stream carries running dynamics.
	isRunning := data.SportType == "running"
	if s.BestEfforts != nil || isRunning {
		// Effective per-point distance (best efforts); running form reads no
		// governed column and shares the load.
		stream, _, streamErr := s.DB.GetEffectiveStreamPoints(ctx, activityID)

		if s.BestEfforts != nil {
			if streamErr != nil {
				slog.Warn("postprocess: get stream points for best efforts failed (non-fatal)", "activity_id", activityID, "error", streamErr)
			} else {
				info, err := s.DB.GetBestEffortActivityInfo(ctx, activityID)
				if err != nil {
					slog.Warn("postprocess: get best effort activity info failed (non-fatal)", "activity_id", activityID, "error", err)
				} else if info != nil {
					if _, err := s.BestEfforts.ComputeForActivity(ctx, *info, stream); err != nil {
						slog.Warn("postprocess: compute best efforts failed (non-fatal)", "activity_id", activityID, "error", err)
					}
				}
			}
		}

		if isRunning {
			if streamErr != nil {
				slog.Warn("postprocess: get stream points for running form failed (non-fatal)", "activity_id", activityID, "error", streamErr)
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
					slog.Warn("postprocess: update running form failed (non-fatal)", "activity_id", activityID, "error", err)
				}
			}
		}
	}

	// Publish NATS events
	if s.ActivityUploadedPublisher != nil {
		evt := event.ActivityUploadedEvent{
			ActivityID: activityID,
			UserID:     userID,
			SportType:  data.SportType,
			HasGPS:     data.HasGPS,
		}
		if err := s.ActivityUploadedPublisher.PublishActivityUploaded(evt); err != nil {
			slog.Error("event publish failed", "error", err)
		}
	}
	if s.AnalyticsInvalidator != nil {
		if err := s.AnalyticsInvalidator.PublishAnalyticsInvalidate(userID); err != nil {
			slog.Warn("analytics invalidate failed", "user_id", userID, "error", err)
		}
	}

	// Segment matching + lap detection (non-blocking background goroutine)
	if data.HasGPS && s.SegmentMatcher != nil {
		var gearIDPtr *string
		if activity.GearID != nil {
			gearIDPtr = activity.GearID
		}
		sportType := data.SportType
		subType := data.SubType
		startedAt := activity.StartedAt
		matcher := s.SegmentMatcher
		go matcher(activityID, userID, sportType, subType, gearIDPtr, startedAt)
	}

	// Write .meta v3 companion sidecar (backup/restore without DB).
	// Skip for multisport children — they share the parent's file.
	isChild := activity != nil && activity.ParentID != nil
	if !isChild {
		effectiveFileID := fileID
		if effectiveFileID == "" && activity != nil && activity.FileID != nil {
			effectiveFileID = *activity.FileID
		}
		s.writeMetaCompanionAndRefreshActivityFile(ctx, userID, activityID, effectiveFileID, data, activity)
	}

	slog.Info("activity post-processed",
		"id", activityID,
		"sport", data.SportType,
		"format", format,
		"streams", len(data.Streams),
		"sensors", len(data.Sensors),
		"has_gps", data.HasGPS,
	)
	// Bump the fusion cache invalidation sequence/timestamp now that GPS streams
	// and tracks are committed (covering immediate GET /fusion-queue runs that
	// happened before InsertStreams committed, as well as StrategyReplaceAll),
	// then re-arm the trailing post-import debounce.
	if data.HasGPS && s.DB != nil {
		if err := s.DB.InvalidateFusionCache(ctx, userID); err != nil {
			slog.Warn("activity post-processed: invalidate fusion cache failed", "user_id", userID, "error", err)
		}
	}
	if data.ImportPendingHash != "" {
		if err := s.DB.CompleteActivityImport(ctx, userID, activityID, data.ImportPendingHash); err != nil {
			return fmt.Errorf("finish activity import: %w", err)
		}
	}
	if replacedFileID != "" {
		if err := s.ShadowFS.Archive(ctx, userID, replacedFileID, fileID); err != nil {
			slog.Warn("archive old activity file failed", "error", err)
		}
	}
	s.schedulePostImportHook(ctx, userID)
	return nil
}

func (s *Service) writeMetaCompanionAndRefreshActivityFile(
	ctx context.Context,
	userID, activityID, effectiveFileID string,
	data *model.ActivityData,
	activity *model.Activity,
) {
	if effectiveFileID == "" && activity != nil && activity.FileID != nil {
		effectiveFileID = *activity.FileID
	}
	if effectiveFileID == "" {
		return
	}
	writeMeta := s.metaCompanionWriter
	if writeMeta == nil {
		writeMeta = func(ctx context.Context, userID, activityID, effectiveFileID string, data *model.ActivityData, activity *model.Activity) {
			sidecar.WriteMetaCompanion(ctx, s.ShadowFS, s.DB, userID, activityID, effectiveFileID, data, activity)
		}
	}
	writeMeta(ctx, userID, activityID, effectiveFileID, data, activity)
	if s.ActivityFileRefresher != nil {
		s.ActivityFileRefresher(ctx, userID, activityID, effectiveFileID)
	}
}

// runWeatherStreamRefinement re-fetches weather with summit/midpoint GPS after streams are inserted.
// Runs as a fire-and-forget goroutine with its own background context.
func (s *Service) runWeatherStreamRefinement(activityID, userID string, data *model.ActivityData) {
	ctx2, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	prefs := model.DefaultWeatherPrefs()
	var minPtr, maxPtr *float64
	if data.MinElevationM != 0 {
		v := data.MinElevationM
		minPtr = &v
	}
	if data.MaxElevationM != 0 {
		v := data.MaxElevationM
		maxPtr = &v
	}

	var summitLat, summitLng *float64
	var summitAlt float64
	var summitAt *time.Time
	var midLat, midLng, midMeanAlt float64
	var midAt *time.Time

	c := enrichment.DetermineWeatherCase(data.ElapsedTimeS, data.MinElevationM, data.MaxElevationM, prefs)
	if c == enrichment.CaseMountain {
		if slat, slng, salt, sat, ok := enrichment.SummitPoint(ctx2, s.DB.Pool, activityID); ok {
			summitLat, summitLng, summitAlt = &slat, &slng, salt
			summitAt = &sat
		}
	}
	if c == enrichment.CaseMountain || c == enrichment.CaseLong {
		if mlat, mlng, malt, mat, ok := enrichment.MidpointGPS(ctx2, s.DB.Pool, activityID); ok {
			midLat, midLng, midMeanAlt = mlat, mlng, malt
			midAt = &mat
		}
	}

	reqs := enrichment.BuildWeatherRequests(
		data.StartLat, data.StartLng, data.StartedAt,
		data.ElapsedTimeS, minPtr, maxPtr,
		summitLat, summitLng, summitAlt,
		midLat, midLng, midMeanAlt,
		summitAt, midAt,
		prefs,
	)
	readings, err := enrichment.FetchWeatherReadings(ctx2, reqs)
	if err != nil {
		slog.Warn("stream weather refinement fetch failed", "activity_id", activityID, "error", err)
		return
	}
	if err := s.DB.InsertWeatherReadings(ctx2, activityID, readings); err != nil {
		slog.Warn("stream weather refinement insert failed", "activity_id", activityID, "error", err)
	} else {
		weatherPrefs, _ := s.DB.GetWeatherPrefs(ctx2, userID)
		if weatherPrefs.AutoTags {
			var allWeatherTags []string
			for _, r := range readings {
				allWeatherTags = append(allWeatherTags, r.Tags...)
			}
			if err := s.DB.SyncWeatherTagsToActivityTags(ctx2, activityID, userID, allWeatherTags); err != nil {
				slog.Warn("stream weather refinement: sync weather tags failed", "activity_id", activityID, "error", err)
			}
		}
	}
}

func (s *Service) clearPostProcessData(ctx context.Context, activityID string) error {
	cleanups := []struct {
		name string
		fn   func(context.Context, string) error
	}{
		{"sensors", s.DB.DeleteSensors},
		{"developer apps", s.DB.DeleteDeveloperApps},
		{"laps", s.DB.DeleteLaps},
		{"splits", s.DB.DeleteSplits},
		{"split summaries", s.DB.DeleteSplitSummaries},
		{"lengths", s.DB.DeleteLengths},
		{"climb pro events", s.DB.DeleteClimbProEvents},
		{"events", s.DB.DeleteActivityEvents},
		{"sets", s.DB.DeleteActivitySets},
		{"jumps", s.DB.DeleteActivityJumps},
		{"hr data", s.DB.DeleteActivityHrData},
		{"segment laps", s.DB.DeleteActivitySegmentLaps},
	}
	for _, cleanup := range cleanups {
		if err := cleanup.fn(ctx, activityID); err != nil {
			return fmt.Errorf("clear %s: %w", cleanup.name, err)
		}
	}

	deletes := []struct {
		name string
		sql  string
	}{
		{"rr intervals", `DELETE FROM activity_rr_intervals WHERE activity_id = $1`},
		{"time in zones", `DELETE FROM activity_time_in_zone WHERE activity_id = $1`},
		{"dive gases", `DELETE FROM activity_dive_gases WHERE activity_id = $1`},
		{"dive settings", `DELETE FROM activity_dive_settings WHERE activity_id = $1`},
	}
	for _, del := range deletes {
		if _, err := s.DB.Pool.Exec(ctx, del.sql, activityID); err != nil {
			return fmt.Errorf("clear %s: %w", del.name, err)
		}
	}
	return nil
}

// ProcessActivity is the central entry point for all cross-platform imports.
// It runs duplicate detection (Tier 1), then either enriches/replaces an existing
// activity or inserts a new one. Platform IDs are backfilled in all cases.
func (s *Service) ProcessActivity(ctx context.Context, userID string, data *model.ActivityData, fileBytes []byte, meta ImportMetadata) (result *ActivityResult, retErr error) {
	defer func() {
		if s.PostImportHook != nil && retErr == nil && result != nil && result.Status != "skipped" {
			s.schedulePostImportHook(ctx, userID)
		}
	}()
	if err := normalizeImportedActivitySport(data); err != nil {
		return nil, err
	}
	data.ImportPendingHash = ""
	if data.FileHash == "" && len(fileBytes) > 0 {
		data.FileHash = fmt.Sprintf("%x", sha256.Sum256(fileBytes))
	}
	// 1. Duplicate check (Tier 1)
	match, err := checkTier1(ctx, s.DB, userID, fileBytes, data, meta)
	if err != nil {
		return nil, fmt.Errorf("duplicate check: %w", err)
	}

	if match != nil {
		return s.processDuplicate(ctx, userID, match.ExistingActivityID, data, meta)
	}

	// The initial INSERT and the pending marker must commit together.
	data.ImportPendingHash = data.FileHash
	var inserted *model.Activity
	if meta.ParentID != "" {
		inserted, err = s.DB.InsertActivityWithParent(ctx, userID, data, meta.ParentID)
	} else {
		inserted, err = s.DB.InsertActivity(ctx, userID, data)
	}
	if err != nil {
		// Unique constraint violation: concurrent upload of identical file — treat as duplicate.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" && pgErr.ConstraintName == "activities_unique_file_hash" {
			existing, dbErr := s.DB.CheckDuplicate(ctx, userID, data.FileHash)
			if dbErr == nil && existing != nil {
				slog.Info("concurrent duplicate upload resolved via unique constraint", "existing", existing.ID)
				meta.ConflictStrategy = StrategySkip
				return s.processDuplicate(ctx, userID, existing.ID, data, meta)
			}
			slog.Warn("unique constraint fired but conflicting activity not found", "user_id", userID, "constraint", pgErr.ConstraintName)
		}
		return nil, fmt.Errorf("insert activity: %w", err)
	}

	// Set platform IDs on the new activity (best-effort)
	s.backfillPlatformIDs(ctx, inserted.ID, meta) //nolint:errcheck

	return &ActivityResult{
		ActivityID:          inserted.ID,
		Status:              "created",
		PostProcessRequired: true,
	}, nil
}

// processDuplicate classifies a retry under the same lock as the writer.
// Only the exact original can resume a partial import. A GPS or platform
// match alone never grants permission to replace a different pending file.
func (s *Service) processDuplicate(ctx context.Context, userID, id string, data *model.ActivityData, meta ImportMetadata) (*ActivityResult, error) {
	unlock, err := s.acquirePostProcessLocks(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	existing, err := s.DB.GetActivity(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing == nil || existing.UserID != userID {
		return nil, pgx.ErrNoRows
	}
	result := &ActivityResult{ActivityID: id, Status: "skipped"}
	if meta.ParentID != "" && (existing.ParentID == nil || *existing.ParentID != meta.ParentID) {
		return nil, fmt.Errorf("session belongs to a different recording")
	}
	// An individual export identifies the child, never the whole recording.
	// Keep its original, platform IDs and membership intact, even on replace.
	if meta.ParentID == "" && existing.ParentID != nil {
		return result, nil
	}
	if meta.ParentID == "" && existing.SportType == "multisport" {
		if existing.ImportPendingHash == nil || *existing.ImportPendingHash != data.FileHash {
			return result, nil
		}
		standalone, err := s.DB.IsStandaloneImport(ctx, userID, id)
		if err != nil {
			return nil, fmt.Errorf("check standalone recording: %w", err)
		}
		if !standalone {
			return result, nil
		}
	}
	if pending := existing.ImportPendingHash; pending != nil {
		if *pending != data.FileHash {
			return nil, fmt.Errorf("a different recording is awaiting completion")
		}
		result.ResumeStorage = existing.FileID == nil && meta.ParentID == ""
		if meta.ConflictStrategy != StrategyReplaceAll {
			data.ImportPendingHash = *pending
			result.Status, result.PostProcessRequired = "enriched", true
			result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, id, meta)
			return result, nil
		}
	}

	if meta.ConflictStrategy == StrategyReplaceAll && len(data.Streams) == 0 {
		hasStreams, err := s.DB.HasStreamPoints(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("check existing streams: %w", err)
		}
		if hasStreams {
			return nil, fmt.Errorf("replace activity %s: %w", id, database.ErrEmptyStreamReplacement)
		}
	}
	result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, id, meta)
	if len(result.PlatformIDsBackfilled) > 0 {
		result.Status = "enriched"
	}
	switch meta.ConflictStrategy {
	case StrategySkip:
		return result, nil
	case StrategyReplaceAll:
		result.Status = "replaced"
	default:
		count, err := EnrichActivity(ctx, s.DB, id, existing, data)
		if err != nil {
			return nil, fmt.Errorf("enrich duplicate: %w", err)
		}
		if count > 0 {
			result.Status = "enriched"
		}
		richness, err := s.compareStreamRichness(ctx, data, id)
		if err != nil {
			return nil, fmt.Errorf("compare stream richness: %w", err)
		}
		if richness <= 0 {
			return result, nil
		}
		result.Status = "enriched"
	}
	if err := ReplaceActivity(ctx, s.DB, id, data); err != nil {
		return nil, fmt.Errorf("replace activity %s: %w", id, err)
	}
	result.PostProcessRequired = true
	return result, nil
}

func normalizeImportedActivitySport(data *model.ActivityData) error {
	if data == nil {
		return fmt.Errorf("activity data is nil")
	}
	if data.SportType == "" {
		return fmt.Errorf("sport_type is required")
	}
	tuple, patch, err := sport.NormalizeSportTupleForImport(data.SportType, data.SubType)
	if err != nil {
		return err
	}
	data.SportType = tuple.SportType
	data.SubType = tuple.SubType
	modifiers := sport.ApplyModifierPatch(sport.ModifierValues{
		IsElectric: data.IsElectric,
		IsIndoor:   data.IsIndoor,
		IsVirtual:  data.IsVirtual,
	}, patch)
	data.IsElectric = modifiers.IsElectric
	data.IsIndoor = modifiers.IsIndoor
	data.IsVirtual = modifiers.IsVirtual
	return nil
}

// backfillPlatformIDs sets Garmin/Strava/Komoot IDs on an activity using
// COALESCE semantics (existing values are never overwritten by the DB functions).
// Returns the list of column names that were successfully written.
func (s *Service) backfillPlatformIDs(ctx context.Context, activityID string, meta ImportMetadata) ([]string, error) {
	var backfilled []string
	if meta.GarminActivityID > 0 {
		if err := s.DB.SetActivityGarminID(ctx, activityID, meta.GarminActivityID); err != nil {
			slog.Warn("backfill garmin_activity_id failed", "activity", activityID, "err", err)
		} else {
			backfilled = append(backfilled, "garmin_activity_id")
		}
	}
	if meta.StravaActivityID > 0 {
		if err := s.DB.SetActivityStravaID(ctx, activityID, meta.StravaActivityID); err != nil {
			slog.Warn("backfill strava_activity_id failed", "activity", activityID, "err", err)
		} else {
			backfilled = append(backfilled, "strava_activity_id")
		}
	}
	if meta.KomootTourID > 0 {
		if err := s.DB.SetActivityKomootTourID(ctx, activityID, meta.KomootTourID); err != nil {
			slog.Warn("backfill komoot_tour_id failed", "activity", activityID, "err", err)
		} else {
			backfilled = append(backfilled, "komoot_tour_id")
		}
	}
	return backfilled, nil
}

// nilIfNaN returns nil when f is NaN, otherwise a pointer to f.
func nilIfNaN(f float64) *float64 {
	if math.IsNaN(f) {
		return nil
	}
	return &f
}

// compareStreamRichness returns a positive value if newData has more filled
// stream sensor columns than the existing activity's stored streams.
// It counts the distinct sensor channels present in newData.Streams and
// compares against the same count from the existing activity in the DB.
// A positive result means the new data is richer and child tables should be replaced.
func (s *Service) compareStreamRichness(ctx context.Context, newData *model.ActivityData, existingActivityID string) (int, error) {
	if newData == nil {
		return 0, nil
	}
	// Count distinct non-nil sensor channels in new data
	var hasHR, hasCadence, hasPower, hasTemp, hasAlt, hasSpeed bool
	for _, sp := range newData.Streams {
		if sp.HeartRate != nil {
			hasHR = true
		}
		if sp.Cadence != nil {
			hasCadence = true
		}
		if sp.PowerW != nil {
			hasPower = true
		}
		if sp.TemperatureC != nil {
			hasTemp = true
		}
		if sp.AltitudeM != nil {
			hasAlt = true
		}
		if sp.SpeedMS != nil {
			hasSpeed = true
		}
	}
	newCount := 0
	if hasHR {
		newCount++
	}
	if hasCadence {
		newCount++
	}
	if hasPower {
		newCount++
	}
	if hasTemp {
		newCount++
	}
	if hasAlt {
		newCount++
	}
	if hasSpeed {
		newCount++
	}

	// Fetch existing channel count from DB
	existingCount, err := s.DB.CountStreamChannels(ctx, existingActivityID)
	if err != nil {
		return 0, err
	}

	return newCount - existingCount, nil
}

// graphReader returns the current tile graph, nil when none is loaded.
func (s *Service) graphReader() routing.GraphReader {
	if s.GraphReader == nil {
		return nil
	}
	return s.GraphReader()
}
