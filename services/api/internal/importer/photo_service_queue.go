package importer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// ResolveQueuedPhoto assigns a queued image_no_match item to a specific activity.
// It loads the file from ShadowFS, runs ProcessPhoto, marks the queue item as
// resolved, and cleans up the temporary files.
func (s *Service) ResolveQueuedPhoto(ctx context.Context, userID, queueEntryID, targetActivityID string) (*PhotoResult, error) {
	return s.ResolveQueuedPhotoWithOptions(ctx, userID, queueEntryID, targetActivityID, PhotoProcessOptions{})
}

func (s *Service) ResolveQueuedPhotoWithOptions(ctx context.Context, userID, queueEntryID, targetActivityID string, opts PhotoProcessOptions) (*PhotoResult, error) {
	// Use the same cross-process lock as direct imports, including exact
	// duplicates. The snapshot and compensation belong to this locked attempt.
	unlockDedup, err := s.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer unlockDedup()

	// 1. Load and validate queue item
	item, err := s.DB.GetImportQueueItem(ctx, queueEntryID, userID)
	if err != nil || item == nil {
		return nil, fmt.Errorf("queue item not found: %w", err)
	}
	if item.QueueType != "image_no_match" {
		return nil, fmt.Errorf("queue item is not an image_no_match entry (got %q)", item.QueueType)
	}
	// Ownership already enforced by GetImportQueueItem (WHERE user_id = $2)

	// 2. Load photo bytes from ShadowFS.
	var photoBytes []byte
	ct := item.ContentType

	shadowFSID, hasShadowFSID := item.Metadata["file_store_id"].(string)
	if hasShadowFSID && shadowFSID != "" && s.ShadowFS != nil {
		rc, getErr := s.ShadowFS.Get(ctx, userID, shadowFSID)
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
	mutationSnapshot, err := s.snapshotQueuedPhotoMutationState(ctx, userID)
	if err != nil {
		return nil, err
	}
	var afterResolution []func()
	opts.pendingResolutionEffects = &afterResolution
	result, err := s.processPhotoWithOptionsLocked(ctx, userID, targetActivityID, photoBytes, meta, opts)
	if err != nil {
		return nil, fmt.Errorf("process queued photo: %w", err)
	}

	if result.Status == "error" {
		return result, nil
	}

	// 4. Cleanup: mark resolved + delete temp files
	if resolveErr := s.DB.ResolveImportQueueItem(ctx, queueEntryID, userID, targetActivityID); resolveErr != nil {
		if cleanupErr := s.compensateFailedQueuedPhotoResolve(ctx, userID, result, mutationSnapshot); cleanupErr != nil {
			return nil, fmt.Errorf("resolve import queue item: %w; cleanup assigned photo: %v", resolveErr, cleanupErr)
		}
		return nil, fmt.Errorf("resolve import queue item: %w", resolveErr)
	}

	for _, effect := range afterResolution {
		effect()
	}

	if hasShadowFSID && shadowFSID != "" && s.ShadowFS != nil {
		cleanupCtx := context.WithoutCancel(ctx)
		if delErr := s.ShadowFS.Delete(cleanupCtx, userID, shadowFSID); delErr != nil {
			slog.Warn("importer: ShadowFS.Delete orphan photo failed", "id", shadowFSID, "err", delErr)
		}
		if thumbFileID, ok := item.Metadata["file_store_id_thumb"].(string); ok && thumbFileID != "" {
			if delErr := s.ShadowFS.Delete(cleanupCtx, userID, thumbFileID); delErr != nil {
				slog.Warn("importer: ShadowFS.Delete orphan thumb failed", "id", thumbFileID, "err", delErr)
			}
		}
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
