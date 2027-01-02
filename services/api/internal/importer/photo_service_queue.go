package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
)

// ResolveQueuedPhoto assigns a queued photo to a specific activity.
// It reads the file from ShadowFS again, runs ProcessPhoto, marks the queue item as
// resolved, and cleans up the temporary files.
func (s *Service) ResolveQueuedPhoto(ctx context.Context, userID, queueEntryID, targetActivityID string) (*PhotoResult, error) {
	return s.ResolveQueuedPhotoWithOptions(ctx, userID, queueEntryID, targetActivityID, PhotoProcessOptions{})
}

func (s *Service) ResolveQueuedPhotoWithOptions(callerCtx context.Context, userID, queueEntryID, targetActivityID string, opts PhotoProcessOptions) (*PhotoResult, error) {
	file, err := s.readQueuedPhoto(callerCtx, userID, queueEntryID)
	if err != nil {
		return nil, err
	}

	// Use the same cross-process lock as direct imports, including exact
	// duplicates. The snapshot and compensation belong to this locked attempt.
	processingCtx, finish, err := startPhotoProcessing(callerCtx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return nil, err
	}
	defer finish()
	// The question may have been answered or got another file in the meantime.
	item, err := s.pendingQueuedPhoto(processingCtx, userID, queueEntryID)
	if err != nil {
		return nil, err
	}
	questionFiles := item.StoredFileIDs()
	opts.replacedFileIDs = questionFiles
	// A restored original stays even if the answer is undone.
	if existing, err := s.DB.GetActivityPhotoByHash(processingCtx, userID, file.hash); err != nil {
		return nil, fmt.Errorf("look up queued photo: %w", err)
	} else if existing != nil {
		if err := s.restorePhotoOriginal(processingCtx, userID, existing, file, questionFiles); err != nil {
			return nil, err
		}
	}
	tours, err := s.DB.PhotoToursOf(processingCtx, userID, []string{targetActivityID})
	if err != nil {
		return nil, err
	}
	if tour, ok := tours[targetActivityID]; ok {
		opts.tour = &tour
	}
	mutationSnapshot, err := s.snapshotQueuedPhotoMutationState(processingCtx, userID)
	if err != nil {
		return nil, err
	}
	var afterResolution []func()
	opts.pendingResolutionEffects = &afterResolution
	return processAndResolveQueuedPhoto(callerCtx, processingCtx,
		func(ctx context.Context) (*PhotoResult, error) {
			return s.processPhotoWithOptionsLocked(ctx, userID, targetActivityID, file, opts)
		},
		func(ctx context.Context, result *PhotoResult) error {
			// 4. Cleanup: mark resolved + delete temp files
			similar, answer := result.Status == "duplicate_phash", targetActivityID
			if !similar && result.ActivityID != "" {
				answer = result.ActivityID // The photo stays where it was before.
			}
			if resolveErr := s.DB.ResolvePendingPhotoImportQueueItem(ctx, queueEntryID, userID, answer, similar); resolveErr != nil {
				if cleanupErr := s.compensateFailedQueuedPhotoResolve(processingCtx, userID, result, mutationSnapshot); cleanupErr != nil {
					return fmt.Errorf("resolve import queue item: %w; cleanup assigned photo: %v", resolveErr, cleanupErr)
				}
				return fmt.Errorf("resolve import queue item: %w", resolveErr)
			}

			for _, effect := range afterResolution {
				effect()
			}
			if similar {
				s.closePhotoQuestions(processingCtx, userID, file, answer, true)
			}
			if cleanupErr := s.cleanupResolvedQueuedPhoto(processingCtx, userID, questionFiles...); cleanupErr != nil {
				// The assignment is committed. Preserve success rather than invite
				// another assignment, but make incomplete staging cleanup explicit.
				slog.Warn("importer: resolved photo staging cleanup incomplete", "queue_id", queueEntryID, "reason", importdiag.LogReason(cleanupErr))
			}
			return nil
		})
}

// pendingQueuedPhoto returns a photo of the user that still waits for an answer.
func (s *Service) pendingQueuedPhoto(ctx context.Context, userID, queueEntryID string) (*database.ImportQueueItem, error) {
	item, err := s.DB.GetImportQueueItem(ctx, queueEntryID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, database.ErrPhotoImportQueueNotPending // A discarded question is deleted.
	}
	if err != nil {
		return nil, fmt.Errorf("get queue item: %w", err)
	}
	if !slices.Contains(database.PhotoQueueTypes, item.QueueType) {
		return nil, fmt.Errorf("queue item is not a photo (got %q)", item.QueueType)
	}
	if item.Status != "pending" {
		return nil, database.ErrPhotoImportQueueNotPending
	}
	return item, nil
}

// readQueuedPhoto reads a waiting photo and its file again. What was stored with
// the question only counts where the file says nothing: a time without an
// offset may have been read in another time zone then.
func (s *Service) readQueuedPhoto(ctx context.Context, userID, queueEntryID string) (photoFile, error) {
	item, err := s.pendingQueuedPhoto(ctx, userID, queueEntryID)
	if err != nil {
		return photoFile{}, err
	}
	fileID, _ := item.Metadata["file_store_id"].(string)
	if fileID == "" || s.ShadowFS == nil {
		return photoFile{}, fmt.Errorf("no storage backend configured")
	}
	data, err := s.readStoredPhoto(ctx, userID, fileID)
	if err != nil {
		// An answer that came first also removes the file.
		if _, pendingErr := s.pendingQueuedPhoto(ctx, userID, queueEntryID); errors.Is(pendingErr, database.ErrPhotoImportQueueNotPending) {
			return photoFile{}, pendingErr
		}
		return photoFile{}, err
	}
	source := photoMetadataFromQueueItem(item)
	if detected, _ := photofile.DetectMediaType(data, item.OriginalFilename); strings.HasPrefix(detected, "image/") || strings.HasPrefix(detected, "video/") {
		source.ContentType = detected
	}
	return readPhotoFile(data, source), nil
}

func (s *Service) readStoredPhoto(ctx context.Context, userID, fileID string) ([]byte, error) {
	rc, err := s.ShadowFS.Get(ctx, userID, fileID)
	if err != nil {
		return nil, fmt.Errorf("shadowfs get photo: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("shadowfs read photo: %w", err)
	}
	return data, nil
}

// The caller holds the photo mutation lock through processing and resolution.
func processAndResolveQueuedPhoto(callerCtx, processingCtx context.Context,
	process func(context.Context) (*PhotoResult, error),
	resolve func(context.Context, *PhotoResult) error,
) (*PhotoResult, error) {
	result, err := process(processingCtx)
	if err != nil {
		return nil, fmt.Errorf("process queued photo: %w", err)
	}
	if result.Status == "error" {
		return result, nil
	}
	// Successful processing may finish storage cleanup after its media timer
	// expires. Acknowledgement still follows the original caller lifetime.
	if err := resolve(callerCtx, result); err != nil {
		return nil, err
	}
	return result, nil
}

// photoQueueMetadata is what a question about a photo shows of it.
func photoQueueMetadata(file photoFile, takenAt *time.Time) map[string]any {
	out := map[string]any{
		"filename": file.source.OriginalFilename,
	}
	if takenAt != nil {
		out["taken_at"] = takenAt.UTC().Format(time.RFC3339Nano)
	}
	if lat, lng, locationSource := file.place(); lat != nil {
		out["lat"], out["lng"] = *lat, *lng
		if locationSource != "" {
			out["location_source"] = locationSource
		}
	}
	return out
}

func photoMetadataFromQueueItem(item *database.ImportQueueItem) PhotoMetadata {
	meta := PhotoMetadata{
		OriginalFilename: item.OriginalFilename,
		ContentType:      item.ContentType,
	}
	if takenRaw, ok := item.Metadata["taken_at"].(string); ok && takenRaw != "" {
		if takenAt, err := time.Parse(time.RFC3339Nano, takenRaw); err == nil {
			meta.TakenAt = &takenAt
		}
	}
	if lat, ok := queueFloat64(item.Metadata["lat"]); ok {
		meta.Lat = &lat
	}
	if lng, ok := queueFloat64(item.Metadata["lng"]); ok {
		meta.Lng = &lng
	}
	return meta
}

func queueFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}
