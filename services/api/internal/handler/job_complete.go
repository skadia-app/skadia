package handler

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// completeJobAttempts, completeJobTimeout and completeJobPause bound
// retryJobEnd to ten seconds, well below the time an orderly shutdown waits
// for running jobs: the clean-up a run does before it ends its job counts
// against that time as well.
const (
	completeJobAttempts = 3
	completeJobTimeout  = 3 * time.Second
	completeJobPause    = 500 * time.Millisecond
)

// jobCompleter is the part of the database completeJob needs.
type jobCompleter interface {
	CompleteBackgroundJobWithOptions(ctx context.Context, jobID string, failed bool, errorText string, opts database.CompleteJobOptions) error
}

// completeJob ends the row of a job from the run that owns it, see
// retryJobEnd. A row that is not ended goes wrong either way: for a job the
// task engine tracks, the heartbeat ends it as interrupted or runs it again;
// any other row stays on 'running' while this process lives and blocks the
// next job of its type.
//
// An attempt that fails after its update was committed is followed by one
// that finds the row ended and sends no notification; a caller that relies
// on the notification has to take that into account.
func completeJob(db jobCompleter, pause time.Duration, jobID string, failed bool, errText string, opts database.CompleteJobOptions) error {
	return retryJobEnd(pause, func(ctx context.Context) error {
		return db.CompleteBackgroundJobWithOptions(ctx, jobID, failed, errText, opts)
	})
}

// retryJobEnd runs write, which ends the row of a job. The write does not
// depend on the context of the run, which may have ended, and is tried again
// after pause when it fails.
func retryJobEnd(pause time.Duration, write func(context.Context) error) error {
	var err error
	for attempt := 1; attempt <= completeJobAttempts; attempt++ {
		if attempt > 1 {
			time.Sleep(pause)
		}
		ctx, cancel := context.WithTimeout(dbaccount.System(context.Background(), dbaccount.Jobs), completeJobTimeout)
		err = write(ctx)
		cancel()
		if err == nil || dbaccount.Refused(err) {
			return err
		}
	}
	return err
}

// endJob ends the row of a job of this handler from its run, see completeJob.
func (h *Handler) endJob(jobID string, failed bool, errText string, opts database.CompleteJobOptions) error {
	return completeJob(h.DB, completeJobPause, jobID, failed, errText, opts)
}
