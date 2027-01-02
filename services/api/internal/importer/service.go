package importer

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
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
	// LeaveOut says that the activity the service lists the photo for was
	// deleted. Without another one the photo is not queued.
	LeaveOut bool
	// Uploaded says that the user uploaded the photo by hand. Without an activity
	// the user is then asked for it even after discarding the photo before.
	Uploaded bool
	// Tracker is the entry of the photo in the import log. A new question and
	// this entry waiting for it are stored together. All other outcomes are left
	// to the caller. Optional.
	Tracker *database.ImportTracker
	// ListedByService says that the service lists the photo for the activity. A
	// photo that an earlier import attached to the whole multisport recording
	// or to another leg of it then moves to this leg.
	ListedByService bool
	// takenAt is when the photo was taken, as the search for its tour found out.
	takenAt *time.Time
	// tour is the tour that the answer of the user led to. The time of the photo
	// is read in its time zone then.
	tour                     *phototour.Tour
	pendingResolutionEffects *[]func()
	// replacedFileIDs are files that go away once the photo is stored. They do
	// not count towards the quota.
	replacedFileIDs []string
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

	// TrackSources returns the readers of this process for the track
	// analysis, read per import because routing tiles and coverage files may
	// appear or change while the process runs. Optional: nil stands for a
	// process without such readers.
	TrackSources func() enrichment.TrackSources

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
	postImportTimers map[string]*dbaccount.Delayed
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

func (s *Service) schedulePostImportHook(ctx context.Context, userID string) {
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
		s.postImportTimers = make(map[string]*dbaccount.Delayed)
	}
	if existing := s.postImportTimers[userID]; existing != nil {
		existing.Stop()
	}
	// The hook runs after the import has returned, with the import's identity.
	var timer *dbaccount.Delayed
	timer = dbaccount.After(ctx, delay, func(work context.Context) {
		s.postImportMu.Lock()
		if s.postImportClosed || s.postImportTimers[userID] != timer {
			s.postImportMu.Unlock()
			return
		}
		delete(s.postImportTimers, userID)
		s.postImportMu.Unlock()

		hookCtx, cancel := context.WithTimeout(work, postImportHookTimeout)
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
// totals call or another stream rewrite runs before it. The recording rows
// follow the stream write. The next totals pass uses all check inputs. Every derived result is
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
		if database.RetryDeadlock(ctx, err, deadlocks) {
			deadlocks++
			continue
		}
		if database.IsDeadlock(err) {
			return err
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
// re-evaluates the activity once all check inputs have been written.
// The elevation model state of the stream write
// was decided together with that write (replaceParsedStreams), so the call
// trusts the stored decision (DEMStreamUnchanged) and cannot carry a stale
// state over a stream rewrite that ran in between.
func (s *Service) applyImportedTotals(ctx context.Context, activityID string, data *model.ActivityData, write database.RecordingWrite) error {
	_, err := s.DB.ApplyActivityTotals(ctx, activityID, database.TotalsOptions{
		File:           FileTotals(data),
		Recording:      write,
		DerivedFollows: true,
	})
	return err
}

type PostProcessOption int

const (
	newImport PostProcessOption = iota
	repeatImport
	originalLinked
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

	contents, err := s.persistImportedContents(ctx, userID, activityID, activity, recording, data, shown, fileID, format, filename, options)
	if err != nil {
		return err
	}
	rowsErr := contents.rowsErr
	activity, err = s.deriveImportedSummary(ctx, userID, activityID, shown, fresh && rowsErr == nil)
	if err != nil {
		return errors.Join(rowsErr, err)
	}
	s.publishImportResults(ctx, userID, activityID, fileID, recording, shown, activity, rowsErr == nil)

	// Independent work can finish, but a failed replacement must keep the
	// pending hash so the next import of this file resumes processing.
	if rowsErr != nil {
		return rowsErr
	}
	slog.Info("activity post-processed", "id", activityID, "format", importdiag.FileFormat(format), "streams", len(data.Streams), "sensors", len(data.Sensors), "has_gps", recording.HasGPS)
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

// ProcessActivity prepares one session of a recording whose original is
// managed separately. Single-file importers use FinishActivity.
func (s *Service) ProcessActivity(ctx context.Context, userID string, data *model.ActivityData, fileBytes []byte, meta ImportMetadata) (result *ActivityResult, retErr error) {
	defer func() {
		if s.PostImportHook != nil && retErr == nil && result != nil && result.Status != "skipped" {
			s.schedulePostImportHook(ctx, userID)
		}
	}()
	id, created, err := s.findOrInsertActivity(ctx, userID, data, fileBytes, &meta)
	if err != nil {
		return nil, err
	}
	if !created {
		return s.processDuplicate(ctx, userID, id, data, meta)
	}
	return s.startActivity(ctx, userID, id, data, meta)
}

func (s *Service) findOrInsertActivity(ctx context.Context, userID string, data *model.ActivityData, fileBytes []byte, meta *ImportMetadata) (string, bool, error) {
	if err := normalizeImportedActivitySport(data); err != nil {
		return "", false, err
	}
	pmc.ApplyDeveloperPower(data, model.NewRecordingKind(false, data.SportType))
	data.ImportPendingHash = ""
	if data.FileHash == "" && len(fileBytes) > 0 {
		data.FileHash = fmt.Sprintf("%x", sha256.Sum256(fileBytes))
	}
	if meta.TargetID != "" {
		return meta.TargetID, false, s.resumeTarget(ctx, userID, data, meta.TargetID)
	}
	if err := s.wantAgain(ctx, userID, nil, meta); err != nil {
		return "", false, err
	}
	// 1. Duplicate check (Tier 1)
	match, err := checkTier1(ctx, s.DB, userID, fileBytes, data, *meta)
	if err != nil {
		return "", false, fmt.Errorf("duplicate check: %w", err)
	}

	if meta.recordingID != "" && (match == nil || match.ExistingActivityID != meta.recordingID) {
		return "", false, database.ErrRecordingChanged
	}
	if match != nil {
		if meta.Create != nil {
			return "", false, &RecordingExistsError{match.ExistingActivityID}
		}
		return match.ExistingActivityID, false, nil
	}

	// Only after the search for an activity: if it was deleted since, the
	// deletion is visible now.
	recording := database.ImportedRecording{FileHash: data.FileHash}
	switch {
	case meta.CompareTimes:
		recording.Start, recording.End = RecordingPeriod([]*model.ActivityData{data})
	case meta.StravaActivityID > 0 && len(data.Streams) > 0:
		// An export can hold the recording a second time in another file.
		recording.Start, recording.End = data.StartedAt, data.EndedAt
	}
	if err := s.admitNew(ctx, userID, recording, meta); err != nil {
		return "", false, err
	}

	// The initial INSERT and the pending marker must commit together.
	data.ImportPendingHash = data.FileHash
	var inserted *model.Activity
	switch {
	case meta.Create != nil:
		inserted, err = s.createActivity(ctx, userID, data, *meta)
	case meta.Trim != nil:
		inserted, err = activityedit.InsertTrimmed(ctx, s.DB, userID, data, meta.ParentID, *meta.Trim)
	case meta.ParentID != "":
		inserted, err = s.DB.InsertActivityWithParent(ctx, userID, data, meta.ParentID)
	default:
		inserted, err = s.DB.InsertActivity(ctx, userID, data)
	}
	if err == nil {
		s.DB.ActivityImported()
		return inserted.ID, true, nil
	}
	if !fileHashConflict(err) {
		return "", false, fmt.Errorf("insert activity: %w", err)
	}
	// A concurrent upload inserted this very file. Only add what this
	// import knows, such as its gear.
	existing, dbErr := s.DB.CheckDuplicate(ctx, userID, data.FileHash)
	if dbErr != nil || existing == nil {
		slog.Warn("unique constraint fired but conflicting activity not found", "user_id", userID, "constraint", "activities_unique_file_hash")
		return "", false, fmt.Errorf("insert activity: %w", err)
	}
	if meta.Create != nil {
		return "", false, &RecordingExistsError{existing.ID}
	}
	if meta.ConflictStrategy == StrategyReplaceAll {
		meta.ConflictStrategy = StrategyEnrichMissing
	}
	slog.Info("concurrent duplicate upload resolved via unique constraint", "existing", existing.ID)
	return existing.ID, false, nil
}

// ErrDeletedRecording means that the account deleted the activity of a recording
// and the import leaves it out.
var ErrDeletedRecording = errors.New("activity of this recording was deleted")

// importedRecording adds to r what meta says about the recording.
func importedRecording(r database.ImportedRecording, meta *ImportMetadata) database.ImportedRecording {
	r.GarminActivityID, r.KomootTourID, r.ParentID, r.WantedSince = meta.GarminActivityID, max(0, meta.KomootTourID), meta.ParentID, meta.WantedSince
	r.Shared = meta.SharedRecording
	r.StravaActivityIDs = slices.DeleteFunc(append([]int64{meta.StravaActivityID}, r.StravaActivityIDs...), func(id int64) bool { return id <= 0 })
	return r
}

// wantAgain comes first in an import that creates deleted activities again. From
// then on its entries no longer count as deleted, even if it is interrupted or
// finds the recording under another entry.
func (s *Service) wantAgain(ctx context.Context, userID string, legIDs []int64, meta *ImportMetadata) error {
	if meta.SkipDeleted {
		return nil
	}
	return s.DB.ForgetDeletedEntries(ctx, userID, importedRecording(database.ImportedRecording{StravaActivityIDs: legIDs}, meta))
}

// admitNew is asked before the import creates an activity for a recording that
// has none. It returns ErrDeletedRecording if the account deleted it and the
// import skips such recordings.
func (s *Service) admitNew(ctx context.Context, userID string, r database.ImportedRecording, meta *ImportMetadata) error {
	if !meta.SkipDeleted {
		return nil
	}
	r = importedRecording(r, meta)
	deleted := meta.legDeleted
	if !deleted {
		var err error
		if deleted, err = s.DB.IsDeletedRecording(ctx, userID, r); err != nil || !deleted {
			return err
		}
	}
	// Its entries can be unknown so far, for example if the recording had been
	// imported from another service.
	if err := s.DB.RememberDeletedEntries(ctx, userID, r); err != nil {
		return err
	}
	return ErrDeletedRecording
}

func (s *Service) startActivity(ctx context.Context, userID, id string, data *model.ActivityData, meta ImportMetadata) (*ActivityResult, error) {
	// Set platform IDs on the new activity (best-effort)
	s.backfillPlatformIDs(ctx, userID, id, meta, false) //nolint:errcheck

	// A failure leaves the import pending, so a retry settles the sport.
	if meta.Create == nil {
		if _, err := s.settleSport(ctx, userID, id, nil, data, meta, false); err != nil {
			return nil, err
		}
	}

	return &ActivityResult{
		ActivityID:          id,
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
	decision, err := decideRecording(ctx, s.DB.Pool, existing, data, meta, false)
	if err != nil {
		return nil, err
	}
	return s.applyDuplicate(ctx, existing, data, meta, decision, nil)
}

func (s *Service) applyDuplicate(ctx context.Context, existing *model.Activity, data *model.ActivityData, meta ImportMetadata, decision recordingDecision, finish *activityFinish) (*ActivityResult, error) {
	id, userID := existing.ID, existing.UserID
	result := &ActivityResult{ActivityID: id, Status: "skipped", Stored: existing, RecordingStored: decision.current}
	if decision.protected {
		result.ProtectedRecording = true
		if existing.ParentID != nil {
			return result, s.offerRecordedGear(ctx, userID, id, data)
		}
		return result, nil
	}
	meta, sameActivity := duplicateMetadata(meta, existing)
	if existing.ImportPendingHash != nil {
		if err := s.preparePendingImport(ctx, result, data, meta, decision, finish == nil, sameActivity); err != nil {
			return nil, err
		}
		if decision.resume {
			return result, nil
		}
	}
	shown, err := s.addDuplicateMetadata(ctx, result, data, meta, sameActivity)
	if err != nil {
		return nil, err
	}
	if meta.ConflictStrategy == StrategySkip {
		return s.finishMetadataImport(ctx, userID, result, meta, data)
	}
	if decision.replace {
		return s.replaceDuplicate(ctx, result, data, shown, meta, finish)
	}
	result.EditsKept = decision.editsKept
	changed, err := s.settleAndEnrich(ctx, userID, existing, shown, meta)
	if err != nil {
		return nil, fmt.Errorf("enrich duplicate: %w", err)
	}
	if changed {
		result.Status = "enriched"
	}
	return s.finishMetadataImport(ctx, userID, result, meta, data)
}

func duplicateMetadata(meta ImportMetadata, existing *model.Activity) (ImportMetadata, bool) {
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
	return meta, sameActivity
}

func (s *Service) preparePendingImport(ctx context.Context, result *ActivityResult, data *model.ActivityData, meta ImportMetadata, decision recordingDecision, renew, sameActivity bool) error {
	existing := result.Stored
	id, userID := existing.ID, existing.UserID

	result.ResumeStorage = existing.FileID == nil && meta.ParentID == "" && !decision.later
	if existing.Title != nil {
		divided, err := s.DB.IsWindowSplit(ctx, id)
		if err != nil {
			return err
		}
		if divided {
			data.Title = "" // it can be that of the recording or of another part
		}
	}

	if !decision.resume {
		return nil
	}

	if renew {
		if err := s.DB.RenewRuleGearHandoff(ctx, userID, id, *existing.ImportPendingHash); err != nil {
			return fmt.Errorf("resume gear handoff: %w", err)
		}
	}
	data.ImportPendingHash = *existing.ImportPendingHash
	result.Status, result.PostProcessRequired = "enriched", true
	result.PlatformIDsBackfilled, _ = s.backfillPlatformIDs(ctx, userID, id, meta, data.IsCommute)
	if sameActivity {
		// Another service can have started the import.
		if _, err := s.fillMissingDescription(ctx, existing, data.Description); err != nil {
			return err
		}
	}
	if _, err := s.settleSport(ctx, userID, id, existing, data, meta, false); err != nil {
		return err
	}
	return nil
}

func (s *Service) addDuplicateMetadata(ctx context.Context, result *ActivityResult, data *model.ActivityData, meta ImportMetadata, sameActivity bool) (*model.ActivityData, error) {
	existing := result.Stored
	id, userID := existing.ID, existing.UserID
	keeps := meta.ConflictStrategy == StrategySkip
	shown := data
	if !keeps {
		cut := s.addedRecording
		if meta.ConflictStrategy == StrategyReplaceAll {
			cut = s.shownRecording
		}
		var err error
		if shown, _, err = cut(ctx, existing, data, false); err != nil {
			return nil, err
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
	return shown, nil
}

func (s *Service) replaceDuplicate(ctx context.Context, result *ActivityResult, data, shown *model.ActivityData, meta ImportMetadata, finish *activityFinish) (*ActivityResult, error) {
	existing := result.Stored
	id, userID := existing.ID, existing.UserID
	result.Status = "enriched"
	if meta.ConflictStrategy == StrategyReplaceAll {
		result.Status = "replaced"
	}
	corrected, err := s.settleSport(ctx, userID, id, existing, shown, meta, true)
	if err != nil {
		return nil, err
	}
	if err := s.replaceActivityLocked(ctx, existing, shown, meta.PreserveExistingSport, finish); err != nil {
		if corrected {
			s.reconcileStoredActivity(ctx, existing)
		}
		return result, fmt.Errorf("replace activity %s: %w", id, err)
	}
	data.ImportPendingHash = shown.ImportPendingHash
	if !shown.Partial {
		data.MovingTimeS, data.TotalsOrigins = shown.MovingTimeS, shown.TotalsOrigins
	}
	result.PostProcessRequired = true
	return result, nil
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
	id := cmp.Or(meta.StravaActivityID, meta.excludedStravaID)
	return stored.StravaActivityID == nil || id == 0 || *stored.StravaActivityID == id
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

// trackSources returns the readers of this process for the track analysis.
func (s *Service) trackSources() enrichment.TrackSources {
	if s.TrackSources == nil {
		return enrichment.TrackSources{}
	}
	return s.TrackSources()
}
