// Package agentimport brings in what an external program reads from another
// service: recordings in the background, and routes at once. The program names
// what an entry is called there, so that it never creates anything twice.
package agentimport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Platform names these imports in the import history and as the source of a sport.
const Platform = "agent"

// TaskKey identifies the recording import for one account.
const TaskKey = "agent.import"

// Why an entry failed.
const (
	FailureUnreadable   = "unreadable"
	FailureTooSlow      = "too_slow"
	FailureNoActivity   = "no_activity"   // a FIT file with something else
	FailureSeveral      = "several"       // several recordings in one file
	FailureNoTime       = "no_time"       // without a beginning or duration, rather a route
	FailureTooLarge     = "too_large"     // more points than a server should hold at once
	FailureFileGone     = "file_gone"     //
	FailureStorageLimit = "storage_limit" // the account has no room for the file
)

// What is left out of a created activity.
const (
	NoteTagsGone      = "tags_gone"      // at least one tag no longer existed
	NoteSportsOfFile  = "sports_of_file" // the sports of a multisport recording are those of the file
	enoughFaults      = 3                // in a row end a run
	settlingAfterStop = 30 * time.Second // to store what an ended run has done
)

// MaxRecordingPoints is the most points of a recording, more than two days with one in
// every second. An import holds several kilobytes for each of them in memory.
const MaxRecordingPoints = 200_000

// RecordingSlot limits a server to one run. A parser keeps its own reference
// until it actually returns, even if the run has stopped waiting for it.
type RecordingSlot struct{ users atomic.Int32 }

func (s *RecordingSlot) acquire() bool { return s == nil || s.users.CompareAndSwap(0, 1) }
func (s *RecordingSlot) retain() {
	if s != nil {
		s.users.Add(1)
	}
}
func (s *RecordingSlot) release() {
	if s != nil {
		s.users.Add(-1)
	}
}

// Recordings imports the recordings that external programs handed over.
type Recordings struct {
	Slot     *RecordingSlot
	DB       *database.DB
	Service  *importer.Service
	Files    shadowfs.ShadowFS // nil without a store for originals
	ReadTime time.Duration     // the longest that reading a file may take
	// Right says whether an access may still create activities.
	Right database.ImportRight
}

// RunResult tells how a run ended.
type RunResult struct {
	Tried int // attempts that were begun
	// Waits means that another import or run works for the account.
	Waits bool
	// Broken means that several attempts in a row failed through no fault of
	// their files.
	Broken bool
}

// Run works through the open entries of an account, one after another, until all
// have had their turn, the time is over or ctx ends. What is left over is for the
// next run, also one of another process. It also removes files that nothing needs.
func (i Recordings) Run(ctx context.Context, userID string, until time.Time, progress func(done, all int)) (result RunResult, err error) {
	if !i.Slot.acquire() {
		return result, &tasks.SkippedError{Reason: "recording_import_busy", RetryAfter: time.Minute}
	}
	defer i.Slot.release()
	run, err := i.DB.BeginImportRun(ctx, userID)
	if run == nil {
		return RunResult{Waits: err == nil}, err
	}
	defer run.End()
	open, err := run.Open(ctx)
	if err != nil {
		return result, err
	}
	faults := 0
	for n, origin := range open {
		if progress != nil {
			progress(n, len(open))
		}
		if ctx.Err() != nil || !time.Now().Before(until) {
			break
		}
		if result.Waits, err = i.DB.ImportRunning(ctx, userID); err != nil || result.Waits {
			break
		}
		tried, fault, err := i.advance(ctx, run, userID, origin)
		if tried {
			result.Tried++
		}
		if errors.Is(err, importutil.ErrReadingTooLong) {
			// The attempt has a permanent result, but the parser may still be busy.
			break
		}
		if errors.Is(err, database.ErrImportAttemptOver) {
			result.Waits = true // another run has taken over
			return result, nil
		}
		if err != nil {
			return result, err
		}
		if !fault {
			faults = 0
		} else if faults++; faults == enoughFaults {
			result.Broken = true
			break
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = i.DB.RemoveAgentFiles(ctx, userID)
	}
	return result, err
}

// advance takes an entry as far as it goes now, with at most one attempt. fault means
// that something other than the file is to blame for a failure.
func (i Recordings) advance(ctx context.Context, run *database.ImportRun, userID, origin string) (tried, fault bool, err error) {
	// Gear of an earlier attempt, the attempt, its gear, and what follows from that.
	for range 4 {
		step, err := run.Decide(ctx, origin, i.Right, !tried)
		switch {
		case err != nil:
			return tried, fault, err
		case step.Attempt != nil:
			tried = true
			if fault, err = i.attempt(ctx, userID, step.Attempt); err != nil {
				return tried, fault, err
			}
		case step.SettleGear != "":
			if err := i.Service.SettleImportedGear(ctx, userID, step.SettleGear); err != nil {
				slog.Error("agent import: gear not settled", "error", importutil.LogReason(err))
				return tried, true, ctx.Err()
			}
		default:
			return tried, fault, nil
		}
	}
	return tried, fault, nil
}

// attempt carries out an attempt and stores how it ended. After an error the run
// must not go on.
func (i Recordings) attempt(ctx context.Context, userID string, attempt *database.ImportAttempt) (fault bool, err error) {
	started := time.Now()
	start, failure := i.importFile(ctx, userID, attempt)
	if errors.Is(failure, database.ErrImportAttemptOver) || errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost) {
		return false, database.ErrImportAttemptOver
	}
	end, known := outcome(failure)
	if !known {
		if ctx.Err() != nil {
			end.Returned = errors.Is(context.Cause(ctx), tasks.ErrCauseShutdown)
		} else {
			fault = true
			slog.Error("agent import: recording not imported", "error", importutil.LogReason(failure))
		}
	}
	settling, cancel := afterStop(ctx)
	defer cancel()
	if err := i.DB.EndImportAttempt(settling, userID, attempt, end); err != nil {
		return fault, err
	}
	if !end.Returned {
		i.report(settling, userID, attempt.TargetID, start, end, failure, time.Since(started))
	}
	if end.Detail == FailureTooSlow {
		return false, importutil.ErrReadingTooLong
	}
	return fault, ctx.Err()
}

// afterStop returns a context to store what was done, also if ctx has ended.
func afterStop(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settlingAfterStop)
}

// fileError is a failure that another attempt with the same file would repeat.
type fileError struct{ reason string }

func (e *fileError) Error() string { return "the file cannot be imported: " + e.reason }

// similarError names an activity that covers the time of the recording, or a route
// with almost the same course.
type similarError struct{ id string }

func (e *similarError) Error() string { return "something similar exists" }

// outcome tells what the result of an import means for the entry. Anything else
// leaves it open for another attempt.
func outcome(err error) (end database.ImportOutcome, known bool) {
	if err == nil {
		return end, true
	}
	if exists, ok := errors.AsType[*importer.RecordingExistsError](err); ok {
		return database.ImportOutcome{ExistingID: exists.ActivityID}, true
	}
	if similar, ok := errors.AsType[*similarError](err); ok {
		return database.ImportOutcome{Reason: database.ImportSimilar, SimilarID: similar.id}, true
	}
	if file, ok := errors.AsType[*fileError](err); ok {
		return database.ImportOutcome{Reason: database.ImportFailed, Detail: file.reason}, true
	}
	switch {
	case errors.Is(err, importer.ErrDeletedRecording), errors.Is(err, importer.ErrLegsKept):
		return database.ImportOutcome{Reason: database.ImportDeleted}, true
	case errors.Is(err, database.ErrImportAccessEnded):
		return database.ImportOutcome{Reason: database.ImportCancelled}, true
	}
	return end, false
}

// importFile imports the file of an attempt. It also returns when the recording
// began, zero if the file could not be read.
func (i Recordings) importFile(ctx context.Context, userID string, attempt *database.ImportAttempt) (start time.Time, err error) {
	file, err := i.DB.ImportFile(ctx, userID, attempt)
	if errors.Is(err, database.ErrAgentFileUnknown) {
		return start, &fileError{FailureFileGone}
	}
	if err != nil {
		return start, err
	}
	name := "recording." + file.Format
	sessions, err := i.read(ctx, file, name)
	if err != nil {
		return start, err
	}
	start, _ = importer.RecordingPeriod(sessions)
	meta := importer.ImportMetadata{
		SourcePlatform: Platform, ConflictStrategy: importer.StrategySkip, PreserveExistingSport: true,
		SkipDeleted: true, KeepExisting: true, CompareTimes: true, TargetID: attempt.TargetID,
	}
	if attempt.TargetID == "" {
		i.describe(ctx, userID, attempt, file, sessions, &meta)
	}
	if len(sessions) > 1 {
		tags := importer.MultisportActivitySchemaTagsInput(file.Format, Platform, sessions)
		meta.SaveOriginal = importer.RecordingStore(i.Files, userID, name, file.Hash, file.Content, tags)
		_, err := i.Service.ProcessMultisport(ctx, userID, sessions, file.Content, file.Hash, file.Format, name, meta)
		return start, err
	}
	tags := importer.ActivitySchemaTagsInputFromData(file.Format, Platform, sessions[0])
	meta.SaveOriginal = importer.RecordingStore(i.Files, userID, name, file.Hash, file.Content, tags)
	_, err = i.Service.FinishActivity(ctx, userID, sessions[0], file.Content, file.Format, name, meta)
	return start, err
}

// report inserts only a terminal history row. An attempt that lost ownership
// never reaches this point and a crash cannot leave a running entry behind.
func (i Recordings) report(ctx context.Context, userID, target string, start time.Time, end database.ImportOutcome, failure error, duration time.Duration) {
	entry := model.ImportLogEntry{UserID: userID, SourcePlatform: Platform, ImportType: new(model.ImportTypeActivity), DurationMs: new(int(duration.Milliseconds()))}
	if !start.IsZero() {
		entry.StartedAt = &start
	}
	switch {
	case failure == nil:
		entry.Status, entry.ActivityID = "completed", new(target)
	case end.Reason == database.ImportDeleted:
		entry.Status, entry.SkipReason = "skipped", new("deleted")
	case end.ExistingID != "" || end.SimilarID != "":
		entry.Status, entry.SkipReason, entry.ActivityID = "skipped", new("duplicate"), new(end.ExistingID+end.SimilarID)
	default:
		entry.Status, entry.ErrorMsg = "error", new(importutil.SafeErrorReason(failure))
	}
	if _, err := i.DB.InsertImportLog(ctx, entry); err != nil {
		slog.Warn("could not record import history", "reason", importutil.LogReason(err))
	}
}

// read returns the recording in a file, or a *fileError if it has none that can be
// imported as a whole.
func (i Recordings) read(ctx context.Context, file *database.AgentFile, name string) ([]*model.ActivityData, error) {
	if file.Format == "fit" && garmin.HoldsNoActivity(file.Content) {
		return nil, &fileError{FailureNoActivity}
	}
	i.Slot.retain()
	sessions, err := importutil.ReadWithin(ctx, i.ReadTime, func() ([]*model.ActivityData, error) {
		defer i.Slot.release()
		if holdsTooMuch(file.Format, file.Content) {
			return nil, &fileError{FailureTooLarge}
		}
		return importutil.ParseImport(file.Content, name, file.Format)
	})
	if tooLarge, ok := errors.AsType[*fileError](err); ok {
		return nil, tooLarge
	}
	switch {
	case errors.Is(err, importutil.ErrUnreadable):
		return nil, &fileError{FailureUnreadable}
	case errors.Is(err, importutil.ErrReadingTooLong):
		return nil, &fileError{FailureTooSlow}
	case err != nil:
		return nil, err
	}
	points := 0
	for _, data := range sessions {
		if data.MoreRecordings {
			return nil, &fileError{FailureSeveral}
		}
		points += len(data.Streams)
	}
	if points > MaxRecordingPoints {
		return nil, &fileError{FailureTooLarge}
	}
	if start, _ := importer.RecordingPeriod(sessions); start.IsZero() {
		return nil, &fileError{FailureNoTime}
	}
	return sessions, nil
}

// describe adds what the program says about the recording, and lets the activity
// be created together with it.
func (i Recordings) describe(ctx context.Context, userID string, attempt *database.ImportAttempt, file *database.AgentFile, sessions []*model.ActivityData, meta *importer.ImportMetadata) {
	details := attempt.Details
	switch {
	case len(sessions) > 1:
		meta.RecordingTitle, meta.RecordingDescription = details.Title, details.Description
		if details.Sport != "" {
			attempt.Notes = append(attempt.Notes, NoteSportsOfFile)
		}
	default:
		if details.Title != "" {
			sessions[0].Title = details.Title
		}
		if details.Description != "" {
			sessions[0].Description = details.Description
		}
		if details.Sport != "" {
			meta.PlatformSport = &importer.PlatformSport{
				Source: Platform, Corrects: true, Reported: importer.SportSnapshot{Sport: details.Sport, SubType: details.SubType},
			}
			meta.PlatformSport.Apply(sessions[0])
		}
	}
	start, end := importer.RecordingPeriod(sessions)
	meta.Create = func(ctx context.Context, insert func(context.Context, pgx.Tx) (string, error)) error {
		if err := i.admit(ctx, userID, details, start, end, int64(len(file.Content))); err != nil {
			return err
		}
		return i.create(ctx, userID, attempt, insert)
	}
}

// admit refuses a recording next to something similar or without room for its file.
func (i Recordings) admit(ctx context.Context, userID string, details database.ImportDetails, start, end time.Time, size int64) error {
	if !details.EvenIfSimilar {
		similar, err := i.DB.FindOverlappingRecording(ctx, userID, start, end)
		if err != nil {
			return err
		}
		if similar != "" {
			return &similarError{similar}
		}
	}
	err := shadowfs.CheckQuota(ctx, i.Files, shadowfs.FileEntry{UserID: userID, FileType: "activity", SizeBytes: size})
	if errors.Is(err, shadowfs.ErrQuotaExceeded) {
		return &fileError{FailureStorageLimit}
	}
	return err
}

// create stores the activity with its tags as the target of the entry.
func (i Recordings) create(ctx context.Context, userID string, attempt *database.ImportAttempt, insert func(context.Context, pgx.Tx) (string, error)) error {
	notes, wanted := attempt.Notes, attempt.Details.TagIDs
	return i.DB.CreateImportTarget(ctx, userID, attempt, i.Right, func(tx pgx.Tx) (string, error) {
		attempt.Notes = notes
		var tags []database.ImportedTag
		if len(wanted) > 0 {
			// Tags come before activities, like in every change of them.
			err := database.LockUserTagAutomationLifecycleTx(ctx, tx, userID)
			if err != nil {
				return "", err
			}
			if tags, err = database.LockImportedTagsTx(ctx, tx, userID, wanted); err != nil {
				return "", err
			}
		}
		id, err := insert(ctx, tx)
		if err != nil {
			return "", err
		}
		if err := database.AddImportedTagsTx(ctx, tx, userID, id, tags); err != nil {
			return "", fmt.Errorf("tags of imported activity: %w", err)
		}
		if len(tags) < len(wanted) {
			attempt.Notes = append(slices.Clip(notes), NoteTagsGone)
		}
		return id, nil
	})
}
