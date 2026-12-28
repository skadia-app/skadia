package gdprartifacts

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/storagecleanup"
)

// AccountCleaner is deliberately separate from DeletePrefix. An omitted job
// ID must never widen routine maintenance to the entire account.
type AccountCleaner interface {
	DeleteAccount(ctx context.Context, kind, user string) error
}

// ErrPreviousStore means the job must keep its references and reservation
// until an operator restores the original storage configuration.
const ErrPreviousStore = storagecleanup.Failure("transfer belongs to another storage location")

// CleanupJob removes a finished job's objects even if an incomplete upload
// needs another attempt. The caller retains the reservation on either error.
func CleanupJob(ctx context.Context, store Store, prefix ArtifactPrefix, refs ...ObjectRef) error {
	return cleanupJob(ctx, store, prefix, false, refs)
}

// CleanupUpload runs while the import row is locked. If aborting fails, the
// transaction rolls back to uploading and must keep the staged parts intact.
func CleanupUpload(ctx context.Context, store Store, prefix ArtifactPrefix, refs ...ObjectRef) error {
	return cleanupJob(ctx, store, prefix, true, refs)
}

// CheckJobStore validates the scope and recorded locations before writing
// another part or removing the job's objects.
func CheckJobStore(ctx context.Context, store Store, prefix ArtifactPrefix, refs []ObjectRef) error {
	if !storagecleanup.ValidID(prefix.UserID) || !storagecleanup.ValidID(prefix.JobID) {
		return storagecleanup.Failure("invalid transfer scope")
	}
	for _, ref := range refs {
		if ref.UserID != prefix.UserID || ref.JobID != prefix.JobID || ref.Kind != prefix.Kind || validateObjectRef(ref) != nil {
			return storagecleanup.Failure("invalid transfer reference")
		}
		if err := checkStore(ctx, store, ref); err != nil {
			return err
		}
	}
	return nil
}

func cleanupJob(ctx context.Context, store Store, prefix ArtifactPrefix, uploading bool, refs []ObjectRef) error {
	if err := CheckJobStore(ctx, store, prefix, refs); err != nil {
		return err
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

func checkStore(ctx context.Context, store Store, ref ObjectRef) error {
	if ref.Backend == "s3" {
		tail, err := objectKey("", ref.UserID, ref.JobID, ref.Role, ref.Name)
		if err != nil || (ref.Key != tail && !strings.HasSuffix(ref.Key, "/"+tail)) {
			return storagecleanup.Failure("invalid transfer object key")
		}
	}
	switch s := store.(type) {
	case *LocalStore:
		if ref.Backend != "local" {
			return ErrPreviousStore
		}
		_, err := s.resolveRef(ref)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return storagecleanup.Failure("cannot validate local transfer reference")
		}
	case *S3Store:
		if _, _, err := s.validateRef(ref); ref.Backend != "s3" || err != nil {
			return ErrPreviousStore
		}
	default:
		stat, err := store.Stat(ctx, ref)
		if err != nil || (stat.State != ObjectPresent && stat.State != ObjectMissing) {
			return storagecleanup.Failure("cannot validate transfer reference")
		}
	}
	return nil
}
