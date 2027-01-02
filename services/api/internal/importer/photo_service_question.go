package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// A photo that is on no activity waits in the import queue, with one question
// for each file. All ways into the library come through here: a new question is
// created, an existing one is brought up to date, and questions about a photo
// that has found its activity are closed. The caller holds the photo lock of
// the account.

// photoSearch is what the search for the activity of a photo led to.
type photoSearch struct {
	takenAt *time.Time
	// matches is the activity of the photo if there is exactly one. Several
	// ones are suggestions for the user.
	matches []database.ActivityTimeMatch
}

// searchPhotoActivity looks for the activity of a photo by its time. An upload
// only takes an activity the photo was taken during, an import the closest one.
func (s *Service) searchPhotoActivity(ctx context.Context, userID string, file photoFile, uploaded bool) (photoSearch, error) {
	takenAt, err := PhotoSearchTime(ctx, s.DB, userID, file.own.TakenAt)
	if err != nil {
		return photoSearch{}, fmt.Errorf("read time of a photo: %w", err)
	}
	if takenAt == nil {
		takenAt = file.source.TakenAt
	}
	search := photoSearch{takenAt: takenAt}
	if takenAt == nil {
		return search, nil
	}
	if uploaded {
		search.matches, err = s.DB.FindActivitiesCoveringTime(ctx, userID, *takenAt)
	} else {
		var id string
		if id, err = s.DB.FindActivityIDAtTime(ctx, userID, *takenAt); id != "" {
			search.matches = []database.ActivityTimeMatch{{ID: id}}
		}
	}
	if err != nil {
		return photoSearch{}, fmt.Errorf("find activity of a photo: %w", err)
	}
	return search, nil
}

func (p photoSearch) questionType() string {
	switch {
	case p.takenAt == nil:
		return "image_no_exif"
	case len(p.matches) > 0:
		return "image_ambiguous"
	}
	return "image_no_match"
}

// describe writes to the metadata of a question what the user sees of the photo
// and which activities are suggested, in place of what it said before.
func (p photoSearch) describe(metadata map[string]any, file photoFile) {
	for _, key := range []string{"taken_at", "lat", "lng", "location_source", "candidate_ids", "ambiguous_candidates"} {
		delete(metadata, key)
	}
	maps.Copy(metadata, photoQueueMetadata(file, p.takenAt))
	if len(p.matches) > 0 {
		ids := make([]string, len(p.matches))
		for i, match := range p.matches {
			ids[i] = match.ID
		}
		metadata["candidate_ids"] = ids
	}
}

// askAboutPhoto leaves a photo without an activity with one question, unless
// the user is not to be asked.
func (s *Service) askAboutPhoto(ctx context.Context, userID string, file photoFile, search photoSearch, opts PhotoProcessOptions) (*OrphanResult, error) {
	var entry *database.ImportTracker
	if opts.Uploaded {
		entry = opts.Tracker // The entry of an import says that it skipped the photo.
	}
	question, err := s.refreshPhotoQuestion(ctx, userID, file, &search, entry)
	if err != nil {
		return nil, err
	}
	if question == nil {
		if !opts.Uploaded {
			discarded, err := s.DB.PhotoDiscarded(ctx, userID, file.hash)
			if err != nil {
				return nil, err
			}
			if discarded {
				return &OrphanResult{Status: "duplicate"}, nil
			}
		}
		if opts.LeaveOut {
			return &OrphanResult{Status: "left_out"}, nil
		}
		if question, err = s.createPhotoQuestion(ctx, userID, file, search, opts.Tracker); err != nil {
			return nil, err
		}
	} else if !opts.Uploaded {
		return &OrphanResult{Status: "duplicate"}, nil
	}
	return &OrphanResult{Status: "queued", QueueEntryID: question.ID, QueueType: question.QueueType}, nil
}

func (s *Service) createPhotoQuestion(ctx context.Context, userID string, file photoFile, search photoSearch, entry *database.ImportTracker) (*database.ImportQueueItem, error) {
	question := database.ImportQueueItem{
		UserID:           userID,
		QueueType:        search.questionType(),
		OriginalFilename: file.source.OriginalFilename,
		ContentType:      file.source.ContentType,
		Metadata:         map[string]any{},
	}
	search.describe(question.Metadata, file)
	stored, err := s.storeQuestionFiles(ctx, &question, file, nil)
	if err == nil {
		question.ID, err = s.DB.CreatePhotoQuestion(ctx, question, entry)
	}
	if err != nil {
		s.deleteQuestionFiles(ctx, userID, stored)
		return nil, err
	}
	return &question, nil
}

// refreshPhotoQuestion leaves at most one question about the photo, the oldest
// one, and makes sure that it has a file. It returns nil if none waits, also if
// the user has just discarded the last one. search replaces the suggestions; nil
// keeps them. entry, if not nil, waits for the question then.
func (s *Service) refreshPhotoQuestion(ctx context.Context, userID string, file photoFile, search *photoSearch, entry *database.ImportTracker) (*database.ImportQueueItem, error) {
	for {
		waiting, err := s.DB.WaitingPhotoQuestions(ctx, userID, file.size(), file.hash)
		if err != nil || len(waiting) == 0 {
			return nil, err
		}
		question, err := s.refreshOldestQuestion(ctx, file, waiting, search, entry)
		if !errors.Is(err, database.ErrPhotoImportQueueNotPending) {
			return question, err
		}
	}
}

func (s *Service) refreshOldestQuestion(ctx context.Context, file photoFile, waiting []database.ImportQueueItem, search *photoSearch, entry *database.ImportTracker) (*database.ImportQueueItem, error) {
	question := waiting[0]
	before := question.StoredFileIDs()
	surplus := make([]string, len(waiting)-1)
	for i, other := range waiting[1:] {
		surplus[i] = other.ID
	}
	question.Metadata = maps.Clone(question.Metadata)
	if search != nil {
		question.QueueType = search.questionType()
		search.describe(question.Metadata, file)
		question.Metadata["filename"] = question.OriginalFilename
	}
	stored, err := s.storeQuestionFiles(ctx, &question, file, questionFileIDs(waiting))
	var unused []string
	if err == nil {
		unused, err = s.DB.UpdatePhotoQuestion(ctx, question, surplus, entry)
	}
	if err != nil {
		s.deleteQuestionFiles(ctx, question.UserID, stored)
		return nil, err
	}
	unused = append(unused, before...)
	kept := question.StoredFileIDs()
	s.deleteQuestionFiles(ctx, question.UserID, slices.DeleteFunc(unused, func(id string) bool { return slices.Contains(kept, id) }))
	return &question, nil
}

// storeQuestionFiles stores the photo of a question and its thumbnail, as far as
// they are missing, and names them in the question. It returns the files it
// stored, also with an error.
func (s *Service) storeQuestionFiles(ctx context.Context, question *database.ImportQueueItem, file photoFile, replacedFileIDs []string) (stored []string, err error) {
	metadata := question.Metadata
	metadata["file_hash"] = file.hash
	question.FileSizeBytes = new(file.size())
	fileID, _ := metadata["file_store_id"].(string)
	state, err := s.checkStoredFile(ctx, question.UserID, fileID, file.size())
	if err != nil {
		return nil, err
	}
	if state != shadowfs.FileIntact {
		rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:             question.UserID,
			FileType:           "media",
			ContentType:        file.source.ContentType,
			FileName:           file.source.OriginalFilename,
			SizeBytes:          file.size(),
			FileHash:           file.hash,
			Tags:               map[string]string{"queue_type": question.QueueType},
			QuotaCreditFileIDs: replacedFileIDs,
		}, bytes.NewReader(file.data))
		if err != nil {
			return nil, fmt.Errorf("store photo of a question: %w", err)
		}
		stored = append(stored, rec.ID)
		metadata["file_store_id"], metadata["storage_backend"], metadata["storage_path"] = rec.ID, rec.StorageBackend, rec.StoragePath
		question.StorageBackend, question.StoragePath = &rec.StorageBackend, &rec.StoragePath
	}

	thumbID, _ := metadata["file_store_id_thumb"].(string)
	if state, err = s.checkStoredFile(ctx, question.UserID, thumbID, 0); err != nil || state == shadowfs.FileIntact {
		return stored, err
	}
	for _, key := range []string{"file_store_id_thumb", "storage_backend_thumb", "storage_path_thumb"} {
		delete(metadata, key)
	}
	// Best effort: without a thumbnail the question shows the photo itself.
	ct := file.source.ContentType
	thumb, err := renderPhoto(ctx, PhotoThumb, file.data, ct, fileExtFromContentType(ct, file.source.OriginalFilename), 0, nil)
	if ctx.Err() != nil {
		return stored, fmt.Errorf("prepare question about a photo: %w", ctx.Err())
	}
	if err != nil {
		slog.Warn("importer: thumbnail of queued photo failed", "reason", importdiag.LogReason(err))
	}
	if thumb == nil {
		return stored, nil
	}
	thumbHash := file.hash + "_thumb"
	rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:      question.UserID,
		FileType:    "thumb",
		ContentType: "image/jpeg",
		FileName:    thumbHash + ".jpg",
		SizeBytes:   int64(len(thumb)),
		FileHash:    thumbHash,
		Tags:        map[string]string{"queue_type": question.QueueType + "_thumb"},
		// Another queued photo can have the same thumbnail.
		DistinctUpload: true,
	}, bytes.NewReader(thumb))
	if err != nil {
		slog.Warn("importer: store thumbnail of queued photo failed", "reason", importdiag.LogReason(err))
		return stored, nil
	}
	metadata["file_store_id_thumb"], metadata["storage_backend_thumb"], metadata["storage_path_thumb"] = rec.ID, rec.StorageBackend, rec.StoragePath
	return append(stored, rec.ID), nil
}

// closePhotoQuestions closes the questions about a photo that is on the activity
// now. similar tells that it is not, because the user has a photo there that
// looks the same. If closing fails, the questions stay until the photo comes
// again or the user discards them.
func (s *Service) closePhotoQuestions(ctx context.Context, userID string, file photoFile, activityID string, similar bool) {
	var fileIDs []string
	if err := runQueuedPhotoCleanup(ctx, func(ctx context.Context) (err error) {
		fileIDs, err = s.DB.ClosePhotoQuestions(ctx, userID, file.size(), file.hash, activityID, similar)
		return err
	}); err != nil {
		slog.Warn("importer: close questions about a photo failed", "reason", importdiag.LogReason(err))
	}
	s.deleteQuestionFiles(ctx, userID, fileIDs)
}

// deleteQuestionFiles removes files no question names anymore. One that cannot
// be removed keeps taking up space, nothing else.
func (s *Service) deleteQuestionFiles(ctx context.Context, userID string, fileIDs []string) {
	if len(fileIDs) == 0 {
		return
	}
	if err := s.cleanupResolvedQueuedPhoto(ctx, userID, fileIDs...); err != nil {
		slog.Warn("importer: delete files of a question failed", "reason", importdiag.LogReason(err))
	}
}

func questionFileIDs(questions []database.ImportQueueItem) []string {
	var ids []string
	for _, question := range questions {
		ids = append(ids, question.StoredFileIDs()...)
	}
	return ids
}
