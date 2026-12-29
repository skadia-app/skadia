package gdprartifacts

import (
	"context"
	"errors"
	"os"

	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// AccountCleaner is deliberately separate from DeletePrefix. An omitted job
// ID must never widen routine maintenance to the entire account.
type AccountCleaner interface {
	DeleteAccount(ctx context.Context, kind, user string) error
}

// CleanupJob removes a finished job's objects even if an incomplete upload
// needs another attempt. The caller retains the reservation on either error.
func CleanupJob(ctx context.Context, store Store, prefix ArtifactPrefix, refs ...ObjectRef) error {
	return cleanupJob(ctx, store, prefix, false, refs)
}

// CleanupUpload runs while the import row is locked. If aborting fails, the
// transaction rolls back to uploading and must keep the staged parts intact.
func CleanupUpload(ctx context.Context, store Store, prefix ArtifactPrefix) error {
	return cleanupJob(ctx, store, prefix, true, nil)
}

// Validate a published export before retiring its metadata. A prefix in the
// current store cannot stand in for objects published into another store.
func cleanupJob(ctx context.Context, store Store, prefix ArtifactPrefix, uploading bool, refs []ObjectRef) error {
	if !storagecleanup.ValidID(prefix.UserID) || !storagecleanup.ValidID(prefix.JobID) {
		return storagecleanup.Failure("invalid transfer scope")
	}
	for _, ref := range refs {
		if ref.UserID != prefix.UserID || ref.JobID != prefix.JobID || ref.Kind != prefix.Kind || !matchesStore(ctx, store, ref) {
			return storagecleanup.Failure("transfer reference outside current store")
		}
	}
	var abortErr error
	if aborter, ok := store.(IncompleteMultipartAborter); ok {
		if err := aborter.AbortIncompleteUploads(ctx, prefix); err != nil {
			abortErr = storagecleanup.Failure(storagecleanup.Reason(err))
			if uploading {
				return abortErr
			}
		}
	}
	if err := store.DeletePrefix(ctx, prefix); err != nil {
		return errors.Join(abortErr, storagecleanup.Failure(storagecleanup.Reason(err)))
	}
	return abortErr
}

func matchesStore(ctx context.Context, store Store, ref ObjectRef) bool {
	switch s := store.(type) {
	case *LocalStore:
		_, err := s.resolveRef(ref)
		return err == nil || errors.Is(err, os.ErrNotExist)
	case *S3Store:
		_, _, err := s.validateRef(ref)
		return (ref.Backend == "" || ref.Backend == "s3") && err == nil
	default:
		stat, err := store.Stat(ctx, ref)
		return err == nil && (stat.State == ObjectPresent || stat.State == ObjectMissing)
	}
}
