package handler

import (
	"context"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// completeJobAttempts, completeJobTimeout and completeJobPause bound
// completeJob to ten seconds, well below the time an orderly shutdown waits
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

// completeJob ends the row of a job from the run that owns it. The update
// does not depend on the context of the run, which may have ended, and is
// tried again after pause when it fails: the reaper only ends the rows of
// workers that are gone, so while this process lives nothing else ends the
// row, and a row left on 'running' blocks the next job of its type.
//
// An attempt that fails after its update was committed is followed by one
// that finds the row ended and sends no notification; a caller that relies
// on the notification has to take that into account.
func completeJob(db jobCompleter, pause time.Duration, jobID string, failed bool, errText string, opts database.CompleteJobOptions) error {
	var err error
	for attempt := 1; attempt <= completeJobAttempts; attempt++ {
		if attempt > 1 {
			time.Sleep(pause)
		}
		ctx, cancel := context.WithTimeout(context.Background(), completeJobTimeout)
		err = db.CompleteBackgroundJobWithOptions(ctx, jobID, failed, errText, opts)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}
