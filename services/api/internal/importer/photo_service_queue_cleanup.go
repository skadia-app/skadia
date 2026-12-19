package importer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Match the one-minute budget for detached multi-file activity cleanup.
// Photo cleanup spans DB and storage calls while holding a mutation slot.
// Nested cleanup shares the same deadline rather than renewing the budget.
const queuedPhotoCleanupTimeout = time.Minute

type photoCleanupContextKey struct{}

func runQueuedPhotoCleanup(ctx context.Context, cleanup func(context.Context) error) error {
	// Stay synchronous: the caller retains its mutation lock until this returns.
	cleanupCtx := ctx
	if ctx.Value(photoCleanupContextKey{}) != true {
		var cancel context.CancelFunc
		cleanupCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), queuedPhotoCleanupTimeout)
		defer cancel()
		cleanupCtx = context.WithValue(cleanupCtx, photoCleanupContextKey{}, true)
	}
	if err := cleanup(cleanupCtx); err != nil {
		return err
	}
	// Some storage operations report success once their DB change commits,
	// even when physical cleanup timed out. Do not lose that incomplete work.
	return cleanupCtx.Err()
}

func (s *Service) cleanupResolvedQueuedPhoto(ctx context.Context, userID, originalID, thumbID string) error {
	return runQueuedPhotoCleanup(ctx, func(cleanupCtx context.Context) error {
		var cleanupErr error
		for _, fileID := range []string{originalID, thumbID} {
			if fileID == "" {
				continue
			}
			if err := s.ShadowFS.Delete(cleanupCtx, userID, fileID); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("delete queued photo file %s: %w", fileID, err))
			}
		}
		return cleanupErr
	})
}
