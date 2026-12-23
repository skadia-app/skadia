package importer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

// ResolveQueuedPhoto assigns a queued photo to a specific activity.
// It loads the file from ShadowFS, runs ProcessPhoto, marks the queue item as
// resolved, and cleans up the temporary files.
func (s *Service) ResolveQueuedPhoto(ctx context.Context, userID, queueEntryID, targetActivityID string) (*PhotoResult, error) {
	return s.ResolveQueuedPhotoWithOptions(ctx, userID, queueEntryID, targetActivityID, PhotoProcessOptions{})
}

func (s *Service) ResolveQueuedPhotoWithOptions(callerCtx context.Context, userID, queueEntryID, targetActivityID string, opts PhotoProcessOptions) (*PhotoResult, error) {
	// Use the same cross-process lock as direct imports, including exact
	// duplicates. The snapshot and compensation belong to this locked attempt.
	processingCtx, finish, err := startPhotoProcessing(callerCtx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return nil, err
	}
	defer finish()

	// 1. Load and validate queue item
	item, err := s.DB.GetImportQueueItem(processingCtx, queueEntryID, userID)
	if err != nil || item == nil {
		return nil, fmt.Errorf("queue item not found: %w", err)
	}
	if !slices.Contains(database.PhotoQueueTypes, item.QueueType) {
		return nil, fmt.Errorf("queue item is not a photo (got %q)", item.QueueType)
	}
	if item.Status != "pending" {
		return nil, database.ErrPhotoImportQueueNotPending
	}
	// Ownership already enforced by GetImportQueueItem (WHERE user_id = $2)

	// 2. Load photo bytes from ShadowFS.
	var photoBytes []byte
	ct := item.ContentType

	shadowFSID, hasShadowFSID := item.Metadata["file_store_id"].(string)
	if hasShadowFSID && shadowFSID != "" && s.ShadowFS != nil {
		rc, getErr := s.ShadowFS.Get(processingCtx, userID, shadowFSID)
		if getErr != nil {
			return nil, fmt.Errorf("shadowfs get queued photo: %w", getErr)
		}
		photoBytes, err = io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("shadowfs read queued photo: %w", err)
		}
	} else {
		return nil, fmt.Errorf("no storage backend configured")
	}

	// 3. Process as a normal activity photo
	meta := photoMetadataFromQueueItem(item)
	if meta.OriginalFilename == "" {
		meta.OriginalFilename = item.OriginalFilename
	}
	if meta.ContentType == "" {
		meta.ContentType = ct
	}
	if opts.NetStorageFileID == "" {
		opts.NetStorageFileID = shadowFSID
	}
	mutationSnapshot, err := s.snapshotQueuedPhotoMutationState(processingCtx, userID)
	if err != nil {
		return nil, err
	}
	var afterResolution []func()
	opts.pendingResolutionEffects = &afterResolution
	return processAndResolveQueuedPhoto(callerCtx, processingCtx,
		func(ctx context.Context) (*PhotoResult, error) {
			return s.processPhotoWithOptionsLocked(ctx, userID, targetActivityID, photoBytes, meta, opts)
		},
		func(ctx context.Context, result *PhotoResult) error {
			// 4. Cleanup: mark resolved + delete temp files
			if resolveErr := s.DB.ResolvePendingPhotoImportQueueItem(ctx, queueEntryID, userID, targetActivityID, result.Status == "duplicate_phash"); resolveErr != nil {
				if cleanupErr := s.compensateFailedQueuedPhotoResolve(processingCtx, userID, result, mutationSnapshot); cleanupErr != nil {
					return fmt.Errorf("resolve import queue item: %w; cleanup assigned photo: %v", resolveErr, cleanupErr)
				}
				return fmt.Errorf("resolve import queue item: %w", resolveErr)
			}

			for _, effect := range afterResolution {
				effect()
			}
			if hasShadowFSID && shadowFSID != "" && s.ShadowFS != nil {
				thumbFileID, _ := item.Metadata["file_store_id_thumb"].(string)
				if cleanupErr := s.cleanupResolvedQueuedPhoto(processingCtx, userID, shadowFSID, thumbFileID); cleanupErr != nil {
					// The assignment is committed. Preserve success rather than invite
					// another assignment, but make incomplete staging cleanup explicit.
					slog.Warn("importer: resolved photo staging cleanup incomplete", "queue_id", queueEntryID, "reason", importdiag.LogReason(cleanupErr))
				}
			}
			return nil
		})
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

func photoMetadataQueueMap(meta PhotoMetadata) map[string]any {
	out := map[string]any{
		"filename": meta.OriginalFilename,
	}
	if meta.TakenAt != nil {
		out["taken_at"] = meta.TakenAt.UTC().Format(time.RFC3339Nano)
	}
	if meta.Lat != nil {
		out["lat"] = *meta.Lat
	}
	if meta.Lng != nil {
		out["lng"] = *meta.Lng
	}
	if meta.LocationSource != "" {
		out["location_source"] = meta.LocationSource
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
	if src, ok := item.Metadata["location_source"].(string); ok {
		meta.LocationSource = src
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
