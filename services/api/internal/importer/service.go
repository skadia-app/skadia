package importer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/runningform"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// SegmentMatcherFunc runs matching and detection, recording each source independently.
// The handler package provides the concrete implementation.
type SegmentMatcherFunc func(ctx context.Context, activity *model.Activity) (segments, laps error)

// ActivityFileRefresher refreshes a linked original activity file path after
// post-processing has populated schema-relevant activity fields.
type ActivityFileRefresher func(ctx context.Context, userID, activityID, fileID string)

type metaCompanionWriter func(ctx context.Context, userID, activityID, fileID string, data *model.ActivityData, activity *model.Activity)

// ActivityPhotoCreateGuard is called after duplicate/replacement classification
// but before storing bytes for a new activity photo row. The returned release
// function, when non-nil, is held until ProcessPhoto finishes.
type ActivityPhotoCreateGuard func(ctx context.Context, userID, activityID string) (release func(), err error)

var ErrActivityPhotoLimitExceeded = importdiag.ErrActivityPhotoLimitExceeded

type PhotoProcessOptions struct {
	EnforceActivityPhotoLimit bool
	NetStorageFileID          string
	pendingResolutionEffects  *[]func()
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
// are wired by the caller after construction (see cmd/api/handler_wiring.go) so that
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
//
// streams are the points the activity stores: all of the recording, or those of
// its part if it was split off.
func (s *Service) replaceParsedStreams(ctx context.Context, activityID, userID string, recording *model.ActivityData, streams []model.StreamPoint) error {
	// The elevation model rewrite replaces the altitude pointers in place;
	// the parsed ones are kept for the fallback.
	parsed := make([]*float64, len(streams))
	for i := range streams {
		parsed[i] = streams[i].AltitudeM
	}
	var demTotals database.TotalsChange
	keepRecorded := false
	deadlocks := 0
	for {
		demTotals = database.TotalsChange{}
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
			if err := s.DB.ReplaceTrackTx(ctx, tx, activityID, userID, recording); err != nil {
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
		if err != nil {
			// A rolled-back transaction may have modified the in-memory
			// altitude pointers. Always restart from the parsed recording.
			for i := range streams {
				streams[i].AltitudeM = parsed[i]
			}
		}
		// Independent activities may contend when their first writes
		// create the same stream chunk. Replay only this aborted transaction,
		// before any post-commit callbacks or rule deliveries.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "40P01" {
			if deadlocks >= 3 {
				return err
			}
			delay := (20 * time.Millisecond) << deadlocks
			deadlocks++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay + rand.N(delay)):
				continue
			}
		}
		if err != nil && totalsErr != nil && st == database.DEMStreamApplied && ctx.Err() == nil {
			slog.Warn("postprocess: totals after the elevation model failed; storing the recorded altitude with the elevation model fallback", "activity_id", activityID, "reason", importdiag.LogReason(totalsErr))
			keepRecorded = true
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	if err := s.DB.AfterTotalsChange(ctx, demTotals); err != nil {
		slog.Warn("postprocess: after totals change failed (non-fatal)", "activity_id", activityID, "reason", importdiag.LogReason(err))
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
const (
	ArchivePreviousOriginal PostProcessOption = iota
	newImport
	repeatImport
)

// PostProcess serializes file linkage, replacement and derived writes through
// the two rule phases. Only explicit new-import provenance permits delivery.
// An unfinished import of a divided recording is completed as a whole, whichever
// source brings the file again: the later parts first, activityID last.
func (s *Service) PostProcess(
	ctx context.Context,
	userID, activityID string,
	data *model.ActivityData,
	fileID, format, filename string,
	options ...PostProcessOption,
) error {
	if data.ImportPendingHash != "" {
		if err := s.finishLaterParts(ctx, userID, activityID, data, fileID, format, filename); err != nil {
			s.abortGearImport(ctx, userID, activityID)
			return err
		}
	}
	return s.postProcess(ctx, userID, activityID, data, fileID, format, filename, options...)
}

// postProcess is PostProcess for one activity. recording is always the whole
// one, also for an activity that was split off it.
func (s *Service) postProcess(
	ctx context.Context,
	userID, activityID string,
	recording *model.ActivityData,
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
	// data holds the rows the activity stores.
	data, later := recording, false
	if activity.FileHash == nil {
		if later, err = s.DB.IsRecordingPart(ctx, userID, activityID, recording.FileHash); err != nil {
			return err
		}
	}
	// A second worker may have finished while this attempt stored its
	// original or waited for the lock. Never clear a completed recording.
	if hash := recording.ImportPendingHash; hash != "" {
		if activity.ImportPendingHash == nil && (later || activity.FileHash != nil && *activity.FileHash == hash) {
			return nil
		}
		if activity.ImportPendingHash == nil || *activity.ImportPendingHash != hash || hash != recording.FileHash {
			return fmt.Errorf("postprocess import identity changed")
		}
	}

	// Replacement already registered the previous gear. Once identity has
	// been verified, an early failure must release that registration too.
	gearStarted := recording.ImportPendingHash != ""
	gearFinished := false
	defer func() {
		if gearStarted && !gearFinished {
			s.abortGearImport(ctx, userID, activityID)
		}
	}()

	// The values follow the part the activity shows. Points, laps and the other
	// rows are stored for the whole recording. A later part has only its own points.
	shown, keepsRecording, err := s.shownRecording(ctx, activity, recording, false)
	if err != nil {
		return fmt.Errorf("postprocess: %w", err)
	}
	if keepsRecording {
		return errors.New("postprocess: another recording cannot replace that of an edited activity")
	}
	if later {
		fileID = "" // it belongs to the first part
		if data, err = s.rowsOfLaterPart(ctx, activity, recording); err != nil {
			return err
		}
	}

	// Guard against wiping child tables / stored streams when an incoming
	// replacement carries no stream points for an activity that already has streams.
	if len(data.Streams) == 0 {
		hasStreams, checkErr := s.DB.HasStreamPoints(ctx, activityID)
		if checkErr != nil {
			return fmt.Errorf("postprocess check existing streams: %w", checkErr)
		}
		if hasStreams {
			slog.Warn("postprocess: refusing empty stream replacement for activity with stored streams", "activity_id", activityID)
			return fmt.Errorf("postprocess activity %s: %w", activityID, database.ErrEmptyStreamReplacement)
		}
	}

	fresh := slices.Contains(options, newImport) && !slices.Contains(options, repeatImport)
	gear, err := s.DB.BeginRuleGearImport(ctx, userID, activityID, database.RecordedGear{Items: recording.ImportGearIDs})
	if err != nil {
		return fmt.Errorf("begin gear import: %w", err)
	}
	recording.ImportGearOutcome.Add(gear)
	gearStarted = true
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, recording.ImportGearUnavailable && len(recording.ImportGearIDs) == 0 && activity.GearID == nil, "gear"); err != nil {
		return fmt.Errorf("mark gear source: %w", err)
	}
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, activityID, true, database.ImportRuleSources()...); err != nil {
		return fmt.Errorf("mark import inputs: %w", err)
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
		return fmt.Errorf("replace streams: %w", err)
	}
	if err := s.clearPostProcessData(ctx, activityID, shown.Partial); err != nil {
		return err
	}

	g, gCtx := errgroup.WithContext(ctx)
	sensorsOK := true
	// A previous recorder without verifiable file provenance must remain
	// linked but unavailable to rules until a file establishes its identity.
	recorderOK := activity.RecordingDeviceID == nil && data.RecordingDevice == nil

	// Independent inserts (all best-effort, logged only)
	g.Go(func() error {
		if len(data.RRIntervals) > 0 {
			if err := s.DB.InsertRRIntervals(gCtx, activityID, data.RRIntervals); err != nil {
				slog.Error("insert rr intervals failed", "reason", importdiag.LogReason(err))
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSensors(gCtx, activityID, data.Sensors); err != nil {
			sensorsOK = false
			slog.Error("insert sensors failed", "reason", importdiag.LogReason(err))
		}
		// Register Recording Device
		if data.RecordingDevice != nil {
			data.RecordingDevice.UserID = userID
			data.RecordingDevice.SeenAt = data.StartedAt
			deviceID, err := s.DB.UpsertHWDevice(gCtx, *data.RecordingDevice)
			if err != nil {
				slog.Error("upsert recording device failed", "activity", activityID, "reason", importdiag.LogReason(err))
			} else if deviceID != "" {
				if err := s.DB.SetRecordingDeviceID(gCtx, activityID, deviceID); err != nil {
					slog.Error("set recording device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
				} else {
					recorderOK = true
				}
			}
		}
		// Register Sensor Devices
		for _, sensor := range data.Sensors {
			if sensor.DeviceUpsert == nil {
				sensorsOK = false
				continue
			}
			sensor.DeviceUpsert.UserID = userID
			sensor.DeviceUpsert.SeenAt = data.StartedAt
			deviceID, err := s.DB.UpsertHWDevice(gCtx, *sensor.DeviceUpsert)
			if err != nil {
				sensorsOK = false
				slog.Error("upsert sensor device failed", "activity", activityID, "reason", importdiag.LogReason(err))
				continue
			}
			if deviceID == "" {
				sensorsOK = false
			} else {
				if err := s.DB.SetSensorDeviceID(gCtx, activityID, sensor, deviceID); err != nil {
					sensorsOK = false
					slog.Error("set sensor device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
				}
			}
		}
		// Register Developer App Sensors
		if err := s.DB.InsertDeveloperApps(gCtx, activityID, data.DeveloperApps); err != nil {
			sensorsOK = false
			slog.Error("insert developer apps failed", "activity", activityID, "reason", importdiag.LogReason(err))
		}
		for _, app := range data.DeveloperApps {
			deviceID, err := s.DB.UpsertHWDevice(gCtx, model.DeviceUpsert{
				UserID:      userID,
				Type:        "sensor",
				ProductName: app.AppName,
				SeenAt:      data.StartedAt,
			})
			if err != nil {
				sensorsOK = false
				slog.Error("upsert developer app device failed", "activity", activityID, "reason", importdiag.LogReason(err))
				continue
			}
			if deviceID == "" {
				sensorsOK = false
			} else {
				if err := s.DB.SetDeveloperAppDeviceID(gCtx, activityID, app.ApplicationID, deviceID); err != nil {
					sensorsOK = false
					slog.Error("set developer app device id failed", "activity", activityID, "reason", importdiag.LogReason(err))
				}
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertLaps(gCtx, activityID, data.Laps); err != nil {
			slog.Error("insert laps failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSplits(gCtx, activityID, data.Splits); err != nil {
			slog.Error("insert splits failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertSplitSummaries(gCtx, activityID, data.SplitSummaries); err != nil {
			slog.Error("insert split summaries failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertLengths(gCtx, activityID, data.Lengths); err != nil {
			slog.Error("insert lengths failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertClimbProEvents(gCtx, activityID, data.ClimbProEvents); err != nil {
			slog.Error("insert climb pro events failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if len(shown.TimeInZoneData) > 0 {
			if err := s.DB.SaveTimeInZones(gCtx, activityID, nil, nil, shown.TimeInZoneData); err != nil {
				slog.Error("save time in zones failed", "reason", importdiag.LogReason(err))
			}
		}
		for lapID, zones := range data.LapTimeInZones {
			id := lapID
			if err := s.DB.SaveTimeInZones(gCtx, activityID, &id, nil, zones); err != nil {
				slog.Warn("save lap time-in-zone", "lap_id", id, "reason", importdiag.LogReason(err))
			}
		}
		for slID, zones := range data.SegmentLapTimeInZones {
			id := slID
			if err := s.DB.SaveTimeInZones(gCtx, activityID, nil, &id, zones); err != nil {
				slog.Warn("save segment-lap time-in-zone", "segment_lap_id", id, "reason", importdiag.LogReason(err))
			}
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityEvents(gCtx, activityID, data.Events); err != nil {
			slog.Error("insert activity events failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivitySets(gCtx, activityID, data.Sets); err != nil {
			slog.Error("insert activity sets failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityJumps(gCtx, activityID, data.Jumps); err != nil {
			slog.Error("insert activity jumps failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivityHrData(gCtx, activityID, data.HrData); err != nil {
			slog.Error("insert activity hr data failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if err := s.DB.InsertActivitySegmentLaps(gCtx, activityID, data.SegmentLaps); err != nil {
			slog.Error("insert activity segment laps failed", "reason", importdiag.LogReason(err))
		}
		return nil
	})

	g.Go(func() error {
		if data.DiveSettings != nil {
			data.DiveSettings.ActivityID = activityID
			if err := s.DB.InsertDiveSettings(gCtx, *data.DiveSettings); err != nil {
				slog.Error("insert dive settings failed", "reason", importdiag.LogReason(err))
			}
		}
		if len(data.DiveGases) > 0 {
			for i := range data.DiveGases {
				data.DiveGases[i].ActivityID = activityID
			}
			if err := s.DB.InsertDiveGases(gCtx, data.DiveGases); err != nil {
				slog.Error("insert dive gases failed", "reason", importdiag.LogReason(err))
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
	if err := s.applyImportedTotals(ctx, activityID, shown); err != nil {
		return fmt.Errorf("apply imported totals: %w", err)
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
		return err
	}

	activity, err = s.processRulePhases(ctx, userID, activityID, shown, fresh)
	if err != nil {
		return fmt.Errorf("postprocess rules: %w", err)
	}
	if err := s.DB.RebuildActivityHeatmapAtomic(ctx, userID, activityID); err != nil {
		return fmt.Errorf("import heatmap: %w", err)
	}

	// Best Efforts + Running Form share a single stream load.
	// Running Form is valid for canonical running subtypes, including trail,
	// indoor, track, and virtual runs when the imported stream carries running dynamics.
	isRunning := activity.SportType == "running"
	if !isRunning {
		if err := s.DB.UpdateRunningForm(ctx, activityID, nil, nil, nil, nil, nil, nil); err != nil {
			return fmt.Errorf("clear running form: %w", err)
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

	// Publish NATS events
	if s.ActivityUploadedPublisher != nil {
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
		effectiveFileID := fileID
		if effectiveFileID == "" && activity != nil && activity.FileID != nil {
			effectiveFileID = *activity.FileID
		}
		s.writeMetaCompanionAndRefreshActivityFile(ctx, userID, activityID, effectiveFileID, shown, activity)
	}

	slog.Info("activity post-processed", "id", activityID, "format", importdiag.FileFormat(format), "streams", len(data.Streams), "sensors", len(data.Sensors), "has_gps", recording.HasGPS)
	// Bump the fusion cache invalidation sequence/timestamp now that GPS streams
	// and tracks are committed (covering immediate GET /fusion-queue runs that
	// happened before InsertStreams committed, as well as StrategyReplaceAll),
	// then re-arm the trailing post-import debounce.
	if recording.HasGPS && s.DB != nil {
		if err := s.DB.InvalidateFusionCache(ctx, userID); err != nil {
			slog.Warn("activity post-processed: invalidate fusion cache failed", "user_id", userID, "reason", importdiag.LogReason(err))
		}
	}
	if recording.ImportPendingHash != "" {
		if err := s.DB.CompleteActivityImport(ctx, userID, activityID, recording.ImportPendingHash); err != nil {
			return fmt.Errorf("finish activity import: %w", err)
		}
	}
	// A rule can have settled the gear in the meantime.
	if err := s.offerOpenGear(ctx, userID, activityID, recording, false); err != nil {
		return err
	}
	if err := s.DB.FinishRuleGearImport(ctx, userID, activityID, fresh); err != nil {
		return fmt.Errorf("complete gear import: %w", err)
	}
	gearFinished = true
	if replacedFileID != "" {
		if err := s.ShadowFS.Archive(ctx, userID, replacedFileID, fileID); err != nil {
			slog.Warn("archive old activity file failed", "reason", importdiag.LogReason(err))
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

// clearPostProcessData removes the rows of the previous recording.
func (s *Service) clearPostProcessData(ctx context.Context, activityID string, partial bool) error {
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

	if err := s.DB.DeleteRecordedTimeInZones(ctx, activityID, partial); err != nil {
		return err
	}
	deletes := []struct {
		name string
		sql  string
	}{
		{"rr intervals", `DELETE FROM activity_rr_intervals WHERE activity_id = $1`},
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
	pmc.ApplyDeveloperPower(data, model.NewRecordingKind(false, data.SportType))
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
	switch {
	case meta.Trim != nil:
		inserted, err = activityedit.InsertTrimmed(ctx, s.DB, userID, data, meta.ParentID, *meta.Trim)
	case meta.ParentID != "":
		inserted, err = s.DB.InsertActivityWithParent(ctx, userID, data, meta.ParentID)
	default:
		inserted, err = s.DB.InsertActivity(ctx, userID, data)
	}
	if err != nil {
		// Unique constraint violation: concurrent upload of identical file — treat as duplicate.
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" && pgErr.ConstraintName == "activities_unique_file_hash" {
			existing, dbErr := s.DB.CheckDuplicate(ctx, userID, data.FileHash)
			if dbErr == nil && existing != nil {
				slog.Info("concurrent duplicate upload resolved via unique constraint", "existing", existing.ID)
				// The other import wrote this very file. Never replace it, but
				// still add what only this import knows, such as its gear.
				if meta.ConflictStrategy == StrategyReplaceAll {
					meta.ConflictStrategy = StrategyEnrichMissing
				}
				return s.processDuplicate(ctx, userID, existing.ID, data, meta)
			}
			slog.Warn("unique constraint fired but conflicting activity not found", "user_id", userID, "constraint", pgErr.ConstraintName)
		}
		return nil, fmt.Errorf("insert activity: %w", err)
	}

	// Set platform IDs on the new activity (best-effort)
	s.backfillPlatformIDs(ctx, userID, inserted.ID, meta, false) //nolint:errcheck

	// A failure leaves the import pending, so a retry settles the sport.
	if _, err := s.settleSport(ctx, userID, inserted.ID, nil, data, meta, false); err != nil {
		return nil, err
	}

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
	result := &ActivityResult{ActivityID: id, Status: "skipped", Stored: existing}
	if meta.ParentID != "" && (existing.ParentID == nil || *existing.ParentID != meta.ParentID) {
		return nil, fmt.Errorf("session belongs to a different recording")
	}
	fusionResult, err := s.DB.IsFusionResult(ctx, userID, id)
	if err != nil {
		return nil, fmt.Errorf("check fusion result: %w", err)
	}
	if fusionResult {
		result.ProtectedRecording = true
		return result, nil
	}
	// An individual export identifies the child, never the whole recording.
	// Keep its original, platform IDs and membership intact, even on replace.
	if meta.ParentID == "" && existing.ParentID != nil {
		result.ProtectedRecording = true
		return result, s.offerRecordedGear(ctx, userID, result.ActivityID, data)
	}
	if meta.ParentID == "" && existing.SportType == "multisport" {
		if existing.ImportPendingHash == nil || *existing.ImportPendingHash != data.FileHash {
			result.ProtectedRecording = true
			return result, nil
		}
		standalone, err := s.DB.IsStandaloneImport(ctx, userID, id)
		if err != nil {
			return nil, fmt.Errorf("check standalone recording: %w", err)
		}
		if !standalone {
			result.ProtectedRecording = true
			return result, nil
		}
	}
	sameActivity := describes(meta, existing)
	if !sameActivity {
		// Another activity of the service has the same recording.
		meta.PlatformSport = nil
	}
	// The platform setters use COALESCE. An already known identifier is
	// not a metadata change and must not turn a skip into a gear update.
	if existing.GarminActivityID != nil {
		meta.GarminActivityID = 0
	}
	if existing.StravaActivityID != nil {
		meta.StravaActivityID = 0
	}
	if existing.KomootTourID != nil {
		meta.KomootTourID = 0
	}
	later := false
	if existing.FileHash == nil {
		if later, err = s.DB.IsRecordingPart(ctx, userID, id, data.FileHash); err != nil {
			return nil, err
		}
	}
	if existing.ImportPendingHash != nil {
		resumed, err := s.resumeImport(ctx, existing, data, meta, sameActivity, later, result)
		if err != nil {
			return nil, err
		}
		if resumed {
			return result, nil
		}
	}

	keeps := meta.ConflictStrategy == StrategySkip
	shown, keepsRecording := data, false
	if !keeps {
		// Before the first write, as it fails if the part has no points left.
		cut := s.addedRecording
		if meta.ConflictStrategy == StrategyReplaceAll {
			cut = s.shownRecording
		}
		if shown, keepsRecording, err = cut(ctx, existing, data, false); err != nil {
			return nil, err
		}
	}
	if meta.ConflictStrategy == StrategyReplaceAll && len(data.Streams) == 0 && !keepsRecording {
		hasStreams, err := s.DB.HasStreamPoints(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("check existing streams: %w", err)
		}
		if hasStreams {
			return nil, fmt.Errorf("replace activity %s: %w", id, database.ErrEmptyStreamReplacement)
		}
	}
	result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, userID, id, meta, data.IsCommute && !keeps)
	if len(result.PlatformIDsBackfilled) > 0 {
		result.Status = "enriched"
	}
	if sameActivity && !keeps {
		filled, err := s.fillMissingDescription(ctx, existing, data.Description)
		if err != nil {
			return nil, err
		}
		titled, err := s.fillLegTitle(ctx, result, data.Title)
		if err != nil {
			return nil, err
		}
		if filled || titled {
			result.Status = "enriched"
		}
	}
	if keeps {
		return s.finishMetadataImport(ctx, userID, result, meta, data)
	}
	replaces := meta.ConflictStrategy == StrategyReplaceAll
	if !replaces {
		richness, err := s.compareStreamRichness(ctx, data, id)
		if err != nil {
			return nil, fmt.Errorf("compare stream richness: %w", err)
		}
		replaces = richness > 0
	}
	if !replaces || keepsRecording {
		result.EditsKept = replaces && !later // the points it keeps are those of this file
		changed, err := s.settleAndEnrich(ctx, userID, existing, shown, meta)
		if err != nil {
			return nil, fmt.Errorf("enrich duplicate: %w", err)
		}
		if changed {
			result.Status = "enriched"
		}
		return s.finishMetadataImport(ctx, userID, result, meta, data)
	}
	result.Status = "enriched"
	if meta.ConflictStrategy == StrategyReplaceAll {
		result.Status = "replaced"
	}
	corrected, err := s.settleSport(ctx, userID, id, existing, shown, meta, true)
	if err != nil {
		return nil, err
	}
	if err := s.replaceActivityLocked(ctx, existing, shown, meta.PreserveExistingSport); err != nil {
		if corrected {
			s.reconcileStoredActivity(ctx, existing)
		}
		return nil, fmt.Errorf("replace activity %s: %w", id, err)
	}
	data.ImportPendingHash = shown.ImportPendingHash
	if !shown.Partial {
		data.MovingTimeS, data.TotalsOrigins = shown.MovingTimeS, shown.TotalsOrigins
	}
	result.PostProcessRequired = true
	return result, nil
}

// resumeImport prepares an unfinished import to be completed with data. It
// reports false if the recording is replaced instead, which only the one with
// the file can be. later marks an activity that was split off.
func (s *Service) resumeImport(ctx context.Context, existing *model.Activity, data *model.ActivityData, meta ImportMetadata, sameActivity, later bool, result *ActivityResult) (bool, error) {
	id, userID, pending := existing.ID, existing.UserID, *existing.ImportPendingHash
	if pending != data.FileHash {
		return false, fmt.Errorf("a different recording is awaiting completion")
	}
	result.ResumeStorage = existing.FileID == nil && meta.ParentID == "" && !later
	if existing.Title != nil {
		divided, err := s.DB.IsWindowSplit(ctx, id)
		if err != nil {
			return false, err
		}
		if divided {
			data.Title = "" // it can be that of the recording or of another part
		}
	}
	if meta.ConflictStrategy == StrategyReplaceAll && !later {
		return false, nil
	}
	if err := s.DB.RenewRuleGearHandoff(ctx, userID, id, pending); err != nil {
		return false, fmt.Errorf("resume gear handoff: %w", err)
	}
	data.ImportPendingHash = pending
	result.Status, result.PostProcessRequired = "enriched", true
	result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, userID, id, meta, data.IsCommute)
	if sameActivity {
		// Another service can have started the import.
		if _, err := s.fillMissingDescription(ctx, existing, data.Description); err != nil {
			return false, err
		}
	}
	if _, err := s.settleSport(ctx, userID, id, existing, data, meta, false); err != nil {
		return false, err
	}
	return true, nil
}

// fillMissingDescription spares most repeated imports the query, as they bring
// nothing new.
func (s *Service) fillMissingDescription(ctx context.Context, stored *model.Activity, description string) (bool, error) {
	if stored.Description != nil {
		return false, nil
	}
	return s.DB.FillImportedDescription(ctx, stored.UserID, stored.ID, description)
}

// fillLegTitle names a leg that has just been linked. An import that finds the
// recording only as a whole leaves its legs without a title.
func (s *Service) fillLegTitle(ctx context.Context, linked *ActivityResult, title string) (bool, error) {
	if title == "" || linked.Stored.ParentID == nil || len(linked.PlatformIDsBackfilled) == 0 {
		return false, nil
	}
	return s.DB.FillImportedLegTitle(ctx, linked.Stored.UserID, linked.ActivityID, title)
}

// describes reports whether the imported text belongs to the stored activity.
// Another activity of the service can share the recording.
func describes(meta ImportMetadata, stored *model.Activity) bool {
	return stored.StravaActivityID == nil || meta.StravaActivityID == 0 || *stored.StravaActivityID == meta.StravaActivityID
}

// finishMetadataImport runs under the duplicate's activity lock. A Garmin
// duplicate can fill an empty gear list regardless of metadata changes, unless
// the user chose to ignore existing activities. Otherwise only an actual
// metadata enrichment brings gear without a new stream. Keep user assignments
// and refresh all items without delivering gear rules. Gear that is not
// assigned here is offered.
func (s *Service) finishMetadataImport(ctx context.Context, userID string, result *ActivityResult, meta ImportMetadata, data *model.ActivityData) (*ActivityResult, error) {
	before := result.Stored
	if before == nil {
		var err error
		before, err = s.DB.GetActivity(ctx, result.ActivityID)
		if err != nil {
			return nil, fmt.Errorf("read metadata snapshot: %w", err)
		}
	}
	// Refresh from the final committed row, including gear, even if a later
	// metadata step reports an error after another step has committed.
	defer s.reconcileStoredActivity(ctx, before)

	if len(data.ImportGearIDs) == 0 {
		return result, s.offerRecordedGear(ctx, userID, result.ActivityID, data)
	}
	if meta.SourcePlatform == "garmin" && meta.ConflictStrategy != StrategySkip {
		gear, err := s.DB.BackfillActivityGear(ctx, userID, result.ActivityID, data.ImportGearIDs)
		if err != nil {
			return nil, fmt.Errorf("backfill activity gear: %w", err)
		}
		if gear.Linked {
			result.Status = "enriched"
		}
		data.ImportGearOutcome.Add(gear)
	}
	if meta.SourcePlatform == "garmin" || result.Status != "enriched" {
		return result, s.offerRecordedGear(ctx, userID, result.ActivityID, data)
	}
	gear, err := s.DB.BeginRuleGearImport(ctx, userID, result.ActivityID, database.RecordedGear{Items: data.ImportGearIDs})
	if err != nil {
		return nil, fmt.Errorf("assign metadata gear: %w", err)
	}
	data.ImportGearOutcome.Add(gear)
	if err := s.DB.SetRuleSourcesUnavailable(ctx, userID, result.ActivityID, false, "gear"); err != nil {
		s.abortGearImport(ctx, userID, result.ActivityID)
		return nil, fmt.Errorf("mark metadata gear available: %w", err)
	}
	if err := s.DB.FinishRuleGearImport(ctx, userID, result.ActivityID, false); err != nil {
		s.abortGearImport(ctx, userID, result.ActivityID)
		return nil, fmt.Errorf("refresh metadata gear: %w", err)
	}
	return result, nil
}

// offerRecordedGear proposes the gear a source names for an activity that was
// already there and has no primary gear.
func (s *Service) offerRecordedGear(ctx context.Context, userID, activityID string, data *model.ActivityData) error {
	return settleOffer(ctx, userID, activityID, data, false, s.DB.OfferRecordedGear)
}

// offerOpenGear proposes the gear a source leaves open, after the rest is
// settled. withLegs is that of database.RecordedGear.
func (s *Service) offerOpenGear(ctx context.Context, userID, activityID string, data *model.ActivityData, withLegs bool) error {
	return settleOffer(ctx, userID, activityID, data, withLegs, s.DB.OfferOpenGear)
}

func settleOffer(ctx context.Context, userID, activityID string, data *model.ActivityData, withLegs bool, offer func(context.Context, string, string, database.RecordedGear) (model.GearOutcome, error)) error {
	outcome, err := offer(ctx, userID, activityID, database.RecordedGear{Items: data.ImportGearIDs, Candidates: data.ImportGearCandidates, WithLegs: withLegs})
	if err != nil {
		return fmt.Errorf("propose recorded gear: %w", err)
	}
	data.ImportGearOutcome.Add(outcome)
	return nil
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
// commute is set if Strava marks the activity as a commute.
// Returns the list of column names that were successfully written.
func (s *Service) backfillPlatformIDs(ctx context.Context, userID, activityID string, meta ImportMetadata, commute bool) ([]string, error) {
	var backfilled []string
	if meta.GarminActivityID > 0 {
		if err := s.DB.SetActivityGarminID(ctx, activityID, meta.GarminActivityID); err != nil {
			slog.Warn("backfill garmin_activity_id failed", "activity", activityID, "reason", importdiag.LogReason(err))
		} else {
			backfilled = append(backfilled, "garmin_activity_id")
		}
	}
	if meta.StravaActivityID > 0 {
		if err := s.DB.SetActivityStravaID(ctx, userID, activityID, meta.StravaActivityID, commute); err != nil {
			slog.Warn("backfill strava_activity_id failed", "activity", activityID, "reason", importdiag.LogReason(err))
		} else {
			backfilled = append(backfilled, "strava_activity_id")
		}
	}
	if meta.KomootTourID > 0 {
		if err := s.DB.SetActivityKomootTourID(ctx, activityID, meta.KomootTourID); err != nil {
			slog.Warn("backfill komoot_tour_id failed", "activity", activityID, "reason", importdiag.LogReason(err))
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
		if sp.PowerW != nil || activityutil.DeveloperPower(sp.DeveloperFields) != nil {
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
