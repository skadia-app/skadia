package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// OriginalStore writes bytes only when the import needs them. Each call
// starts with a fresh reader, including a retry after the owner changed.
type OriginalStore func(ctx context.Context, owner, previous string) (shadowfs.FileRecord, error)

func RecordingStore(fs shadowfs.ShadowFS, userID, name, hash string, content []byte, tags shadowfs.ActivitySchemaTagsInput) OriginalStore {
	contentType := "application/octet-stream"
	if tags.Format == "gpx" || tags.Format == "tcx" {
		contentType = "application/xml"
	}
	return OriginalFileStore(fs, shadowfs.FileEntry{UserID: userID, FileType: "activity", FileName: name, FileHash: hash, SizeBytes: int64(len(content)), ContentType: contentType, Tags: shadowfs.ActivitySchemaTags(tags)}, content)
}

func OriginalFileStore(fs shadowfs.ShadowFS, entry shadowfs.FileEntry, content []byte) OriginalStore {
	if fs == nil {
		return nil
	}
	return func(ctx context.Context, owner, previous string) (shadowfs.FileRecord, error) {
		file := entry
		if owner != "" {
			file.ParentType, file.ParentID = new("activity"), &owner
			file.OncePerContent, file.DistinctUpload = true, true
			file.QuotaCreditFileIDs = []string{previous}
		}
		return fs.Put(ctx, file, bytes.NewReader(content))
	}
}

// FinishError preserves the source error and its public diagnostic while
// distinguishing storage, application and pending post-processing failures.
type FinishError struct {
	Err              error
	Storage, Pending bool
}

func (e *FinishError) Error() string { return e.Err.Error() }
func (e *FinishError) Unwrap() error { return e.Err }

// OriginalStorageError lets each source keep its storage diagnostics.
func OriginalStorageError(err error) error {
	if stage, ok := errors.AsType[*FinishError](err); ok && stage.Storage {
		return stage.Err
	}
	return nil
}

func PendingProcessing(err error) bool {
	stage, ok := errors.AsType[*FinishError](err)
	return ok && stage.Pending
}

type recordingDecision struct {
	oldFile, oldHash, pending, content                              string
	protected, later, current, replace, resume, editsKept, linkOnly bool
}

func textOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func decideRecording(ctx context.Context, q database.Querier, a *model.Activity, data *model.ActivityData, meta ImportMetadata, created bool) (recordingDecision, error) {
	state, err := database.ReadRecordingImportState(ctx, q, a, data.FileHash)
	d := recordingDecision{oldFile: textOf(a.FileID), oldHash: textOf(a.FileHash), pending: textOf(a.ImportPendingHash), later: state.Later, content: state.ActiveHash}
	if err != nil {
		return d, err
	}
	if meta.ParentID != "" && textOf(a.ParentID) != meta.ParentID {
		return d, errors.New("session belongs to a different recording")
	}
	same := !isDifferentFile(a, data)
	d.current = same && state.ActiveHash != "" && (state.ActiveHash == data.FileHash || meta.GeneratedOriginal)
	container := a.SportType == "multisport" && (!state.Standalone || d.pending != data.FileHash)
	if state.Fusion || meta.ParentID == "" && (a.ParentID != nil || container) {
		d.protected = true
		return d, nil
	}
	if state.HashTaken && !d.later {
		return d, database.ErrRecordingChanged
	}
	d.resume, err = d.shouldResume(data.FileHash, meta.ConflictStrategy, created)
	if err != nil || d.resume {
		return d, err
	}
	if same && d.oldFile == "" && !d.later && meta.ParentID == "" && meta.SaveOriginal != nil &&
		meta.ConflictStrategy != StrategySkip && meta.ConflictStrategy != StrategyReplaceAll {
		d.linkOnly = true
		return d, nil
	}
	eligible, err := shouldReplaceRecording(ctx, q, a, data, meta, same)
	if err != nil || !eligible {
		return d, err
	}
	return d.checkReplacement(ctx, q, a, data, same)
}

func (d recordingDecision) firstLink() bool {
	return d.pending != "" && d.oldFile == "" && !d.later
}

func (d recordingDecision) shouldResume(hash string, strategy ConflictStrategy, created bool) (bool, error) {
	if d.pending == "" {
		if created {
			return false, database.ErrRecordingChanged
		}
		return false, nil
	}
	if d.pending != hash {
		return false, errors.New("a different recording is awaiting completion")
	}
	return created || d.later || strategy != StrategyReplaceAll, nil
}

// A summary alone cannot displace a readable recording.
func shouldReplaceRecording(ctx context.Context, q database.Querier, a *model.Activity, data *model.ActivityData, meta ImportMetadata, same bool) (bool, error) {
	if meta.ConflictStrategy == StrategySkip || same && meta.ConflictStrategy != StrategyReplaceAll {
		return false, nil
	}
	if meta.SummaryOnly && a.FileID != nil {
		switch textOf(a.OriginalFileFormat) {
		case "fit", "gpx", "tcx":
			return false, nil
		}
	}
	if meta.ConflictStrategy == StrategyReplaceAll {
		return true, nil
	}
	return database.ImprovesRecording(ctx, q, a, data)
}

func (d recordingDecision) checkReplacement(ctx context.Context, q database.Querier, a *model.Activity, data *model.ActivityData, same bool) (recordingDecision, error) {
	if !same || len(data.Streams) == 0 {
		edited, err := database.IsWindowEdited(ctx, q, a.ID)
		if err != nil {
			return d, err
		}
		if edited {
			d.editsKept = !d.later
			return d, nil
		}
	}
	if len(data.Streams) == 0 {
		hasStreams, err := database.HasStreamPointsTx(ctx, q, a.ID)
		if err != nil {
			return d, fmt.Errorf("check existing streams: %w", err)
		}
		if hasStreams {
			return d, fmt.Errorf("replace activity %s: %w", a.ID, database.ErrEmptyStreamReplacement)
		}
	}
	d.replace = true
	return d, nil
}

type activityFinish struct {
	user, id, format, name  string
	data                    *model.ActivityData
	meta                    ImportMetadata
	created, checkDisplaced bool
	decision                recordingDecision
	file                    shadowfs.FileRecord
}

// FinishActivity owns the interval between discovery and the completion of a
// single recording. Never carry the session lock, connection or processing
// slot across the storage callback, the other parts or post-processing.
func (s *Service) FinishActivity(ctx context.Context, userID string, data *model.ActivityData, raw []byte, format, name string, meta ImportMetadata) (*ActivityResult, error) {
	if len(raw) > 0 && !meta.GeneratedOriginal {
		data.FileHash = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	if data.FileHash == "" {
		return nil, errors.New("recording has no file identity")
	}
	data.FileFormat, data.OriginalName = format, name
	var previousTarget, createdID string
	initial := *data
	for attempt := 0; ; attempt++ {
		*data = initial
		f := activityFinish{user: userID, data: data, meta: meta, format: format, name: name}
		result, err := f.run(ctx, s, raw, previousTarget, createdID)
		if err == nil {
			if f.checkDisplaced {
				s.archiveDisplaced(ctx, userID, f.id, data.FileHash)
			}
			return result, nil
		}
		if attempt == 0 && recordingChanged(err) {
			previousTarget = f.id
			if f.created {
				createdID = f.id
				if meta.Create != nil {
					// It was stored with everything that belongs to it.
					meta.Create, meta.TargetID = nil, f.id
				}
			}
			continue
		}
		if _, ok := errors.AsType[*FinishError](err); !ok {
			err = &FinishError{Err: err}
		}
		return result, err
	}
}

func recordingChanged(err error) bool {
	if stage, ok := errors.AsType[*FinishError](err); ok && stage.Pending {
		return false
	}
	if errors.Is(err, database.ErrRecordingChanged) || errors.Is(err, shadowfs.ErrOriginalOwnerGone) {
		return true
	}
	return fileHashConflict(err)
}

func fileHashConflict(err error) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && e.Code == "23505" && e.ConstraintName == "activities_unique_file_hash"
}

func (f *activityFinish) discover(ctx context.Context, s *Service, raw []byte, createdID string) error {
	var err error
	f.id, f.created, err = s.findOrInsertActivity(ctx, f.user, f.data, raw, &f.meta)
	if err != nil {
		return err
	}
	if !f.created {
		f.created = f.id == createdID
		return nil
	}
	// Without original storage, the insert itself accepts the recording.
	if f.meta.SaveOriginal == nil && s.ShadowFS == nil {
		s.recordProfile(ctx, f.user, f.data)
	}
	_, err = s.startActivity(ctx, f.user, f.id, f.data, f.meta)
	return err
}

func (f *activityFinish) run(ctx context.Context, s *Service, raw []byte, previousTarget, createdID string) (*ActivityResult, error) {
	if err := f.discover(ctx, s, raw, createdID); err != nil {
		return nil, err
	}
	if f.meta.KeepExisting && !f.created {
		if kept, err := f.keep(ctx, s); err != nil || kept != nil {
			return kept, err
		}
	}
	duplicate, err := f.precheck(ctx, s, previousTarget)
	if err != nil || duplicate != nil {
		return duplicate, err
	}
	d := f.decision
	if err := f.store(ctx, s); err != nil {
		return &ActivityResult{ActivityID: f.id}, &FinishError{Err: err, Storage: true}
	}
	if f.file.ID != "" && f.file.ID != d.oldFile {
		defer s.archiveImport(ctx, f.user, f.id, d.oldFile, f.file)
	}
	result, err := f.apply(ctx, s, raw)
	if err != nil {
		return result, err
	}
	// Only the attempt that committed the first link can contribute, even
	// when another worker inserted the row or later finishes processing.
	if f.file.ID != "" && d.firstLink() {
		s.recordProfile(ctx, f.user, f.data)
	}
	if !result.ShouldPostProcess() {
		if result.Status != "skipped" {
			s.schedulePostImportHook(ctx, f.user)
		}
		return result, nil
	}
	if err = s.PostProcess(ctx, f.user, f.id, f.data, f.file.ID, f.format, f.name, result.Origin(), originalLinked); err != nil {
		return result, &FinishError{Err: err, Pending: true}
	}
	result.RecordingStored = f.file.ID != ""
	result.RecordingReplaced = d.replace && d.oldHash != f.data.FileHash && d.pending == ""
	result.Completed = d.pending != "" && !f.created
	return result, nil
}

// keep returns the result for an activity that stays as it is, nil if this file
// completes its import.
func (f *activityFinish) keep(ctx context.Context, s *Service) (*ActivityResult, error) {
	stored, err := s.DB.GetActivity(ctx, f.id)
	if err != nil {
		return nil, err
	}
	if stored == nil || stored.UserID != f.user {
		return nil, database.ErrRecordingChanged
	}
	if textOf(stored.ImportPendingHash) == f.data.FileHash {
		return nil, nil
	}
	return &ActivityResult{ActivityID: f.id, Status: "skipped", Stored: stored}, nil
}

func (f *activityFinish) store(ctx context.Context, s *Service) error {
	d := f.decision
	if d.later || !d.resume && !d.replace && !d.linkOnly {
		return nil
	}
	if d.current {
		f.file = shadowfs.FileRecord{ID: d.oldFile, FileHash: &d.content, Reused: true}
		return nil
	}
	if f.meta.SaveOriginal == nil {
		if d.oldFile != "" || s.ShadowFS != nil {
			return errors.New("cannot replace recording without storing its original")
		}
		return nil
	}
	var err error
	f.file, err = f.meta.SaveOriginal.save(ctx, f.id, d.oldFile)
	return err
}

func (store OriginalStore) save(ctx context.Context, id, previous string) (shadowfs.FileRecord, error) {
	file, err := store(ctx, id, previous)
	if err == nil && file.ID == "" {
		err = errors.New("missing original file")
	}
	return file, err
}

func (f *activityFinish) precheck(ctx context.Context, s *Service, previous string) (*ActivityResult, error) {
	unlock, err := s.acquirePostProcessLocks(ctx, f.id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	a, err := s.DB.GetActivity(ctx, f.id)
	if err != nil {
		return nil, err
	}
	if a == nil || a.UserID != f.user {
		return nil, database.ErrRecordingChanged
	}
	same := textOf(a.FileHash) == f.data.FileHash
	f.checkDisplaced = same && a.FileID != nil
	if f.created && a.ImportPendingHash == nil {
		// A second import can complete this insertion during storage.
		stored, err := s.DB.HasRecordingOriginal(ctx, f.user, f.id, f.data.FileHash)
		if err != nil {
			return nil, err
		}
		if !stored {
			return nil, database.ErrRecordingChanged
		}
		return &ActivityResult{ActivityID: f.id, Status: "created", RecordingStored: true}, nil
	}
	if !f.created && same {
		// The hash owner wins over a conflicting source ID, including one
		// claimed during storage. Do not copy metadata between the two.
		taken, err := f.meta.excludeForeignIDs(ctx, s.DB, f.user, f.id)
		if err != nil {
			return nil, err
		}
		if (previous != "" && previous != f.id || taken) && textOf(a.ImportPendingHash) != f.data.FileHash {
			return &ActivityResult{Status: "skipped", ActivityID: f.id, Stored: a}, nil
		}
	}
	f.decision, err = decideRecording(ctx, s.DB.Pool, a, f.data, f.meta, f.created)
	return nil, err
}

func (f *activityFinish) check(ctx context.Context, q database.Querier, a *model.Activity) error {
	if a == nil || a.UserID != f.user {
		return database.ErrRecordingChanged
	}
	current, err := decideRecording(ctx, q, a, f.data, f.meta, f.created)
	if err != nil {
		return err
	}
	if current != f.decision {
		return database.ErrRecordingChanged
	}
	return nil
}

func (f *activityFinish) confirmTarget(ctx context.Context, s *Service, raw []byte) (*model.Activity, error) {
	if !f.created && f.meta.TargetID == "" {
		match, err := checkTier1(ctx, s.DB, f.user, raw, f.data, f.meta)
		if err != nil {
			return nil, err
		}
		if match == nil || match.ExistingActivityID != f.id {
			return nil, database.ErrRecordingChanged
		}
	}
	existing, err := s.DB.GetActivity(ctx, f.id)
	if err != nil {
		return nil, err
	}
	if err = f.check(ctx, s.DB.Pool, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (f *activityFinish) apply(ctx context.Context, s *Service, raw []byte) (*ActivityResult, error) {
	unlock, err := s.acquirePostProcessLocks(ctx, f.id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	existing, err := f.confirmTarget(ctx, s, raw)
	if err != nil {
		return nil, err
	}
	// Keep the first link and its source details in order. A failure before
	// linking retries the details. With original storage enabled, a linked
	// replacement cannot repeat first-import actions.
	if prepare := f.meta.PrepareFirstImport; prepare != nil && f.decision.firstLink() {
		if err := prepare(ctx, f.id); err != nil {
			return &ActivityResult{ActivityID: f.id}, &FinishError{Err: err, Pending: true}
		}
	}
	var result *ActivityResult
	if f.created {
		result = &ActivityResult{ActivityID: f.id, Status: "created", PostProcessRequired: true}
	} else {
		result, err = s.applyDuplicate(ctx, existing, f.data, f.meta, f.decision, f)
	}
	if err == nil && (f.decision.linkOnly || f.decision.resume && !f.decision.later) {
		err = f.commit(ctx, s.DB, f.data)
		if err == nil && f.decision.linkOnly {
			result.RecordingStored = true
			s.writeLinkedCompanion(ctx, f.user, f.id, f.file.ID)
		}
	}
	return result, err
}

// A link-only import has no post-processing pass to write the companion.
// Read the committed fields, including any edits and metadata additions.
func (s *Service) writeLinkedCompanion(ctx context.Context, user, id, file string) {
	a, err := s.DB.GetActivity(ctx, id)
	if err != nil || a == nil || a.UserID != user || textOf(a.FileID) != file {
		return
	}
	s.writeMetaCompanionAndRefreshActivityFile(ctx, user, id, file, nil, a)
}

func (f *activityFinish) commit(ctx context.Context, db *database.DB, shown *model.ActivityData) error {
	link := database.ActivityOriginalLink{UserID: f.user, ActivityID: f.id, FileID: f.file.ID, Format: f.format, Filename: f.name}
	if link.FileID != "" {
		hash := f.data.FileHash
		if f.meta.GeneratedOriginal {
			hash = textOf(f.file.FileHash)
		}
		link.RequireActiveContent = &hash
	}
	change, err := db.CommitRecordingImport(ctx, database.RecordingImport{
		Link: link, Replace: f.decision.replace, LinkOnly: f.decision.linkOnly, PreserveSport: f.meta.PreserveExistingSport,
		Check: func(q database.Querier, a *model.Activity) error { return f.check(ctx, q, a) },
	}, shown)
	if err != nil {
		return err
	}
	if f.decision.replace {
		if err := db.AfterTotalsChange(ctx, change); err != nil {
			return &FinishError{Err: err, Pending: true}
		}
	}
	return nil
}

// A previous import may have stopped between completion and archival.
func (s *Service) archiveDisplaced(ctx context.Context, user, id, hash string) {
	s.withArchiveLock(ctx, user, id, func(ctx context.Context, current string) {
		candidates, err := s.DB.DisplacedOriginals(ctx, user, id, hash)
		if err != nil {
			return
		}
		for _, old := range candidates {
			s.archiveUnused(ctx, user, old, current)
		}
	})
}

func (s *Service) archiveImport(ctx context.Context, user, id, previous string, file shadowfs.FileRecord) {
	s.withArchiveLock(ctx, user, id, func(ctx context.Context, current string) {
		// A further replacement may already have displaced this one too.
		s.archiveUnused(ctx, user, previous, current)
		if !file.Reused {
			s.archiveUnused(ctx, user, file.ID, current)
		}
	})
}

// Read the committed link again, even after an uncertain commit or a
// disconnected client. Archive rechecks references under the file lock.
func (s *Service) withArchiveLock(ctx context.Context, user, id string, archive func(context.Context, string)) {
	if s.ShadowFS == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	unlock, err := s.acquirePostProcessLocks(ctx, id)
	if err != nil {
		slog.Warn("lock activity for archive failed", "reason", importdiag.LogReason(err))
		return
	}
	defer unlock()
	a, err := s.DB.GetActivity(ctx, id)
	if err != nil || a != nil && a.UserID != user {
		return
	}
	var current string
	if a != nil {
		current = textOf(a.FileID)
	}
	archive(ctx, current)
}

func (s *Service) archiveUnused(ctx context.Context, user, candidate, current string) {
	if candidate == "" || candidate == current {
		return
	}
	free, err := database.UnreferencedFileIDs(ctx, s.DB.Pool, user, []string{candidate})
	if err != nil || len(free) == 0 {
		return
	}
	if err := s.ShadowFS.Archive(ctx, user, candidate, current); err != nil {
		slog.Warn("archive old activity file failed", "reason", importdiag.LogReason(err))
	}
}
