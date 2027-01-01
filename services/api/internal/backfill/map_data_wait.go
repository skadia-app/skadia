package backfill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// Variables for tests.
var (
	// mapDataPoll is how often a waiting backfill looks whether the map data
	// is free again.
	mapDataPoll = 30 * time.Second
	// mapDataRetry is the pause after a failed look.
	mapDataRetry = 10 * time.Second
)

// mapDataTries is how many looks in a row may fail before the run ends:
// enough for a short outage of the database, and for this process to read
// routing tiles that were just built.
const mapDataTries = 12

// PhaseWaitingForMapData is the phase of a job while it waits.
const PhaseWaitingForMapData = "waiting_for_map_data"

// ReadyFunc says why this process cannot compute right results at the moment,
// nil when it can. A backfill asks it whenever no job writes map data.
type ReadyFunc func(context.Context) error

// JobState is what the metadata of a running backfill row says about its
// run, so that another process can take the run over.
type JobState struct {
	// Force is the option the run was started with; nil on a row whose
	// options were never stored.
	Force *bool `json:"force,omitempty"`
	// WaitingForMapData is set while the run does nothing but wait.
	WaitingForMapData bool `json:"waiting_for_map_data,omitempty"`
	// WorkStartedAt is when the latest wait ended; nil without one.
	WorkStartedAt *time.Time `json:"work_started_at,omitempty"`
}

// ReadJobState reads the state from the metadata of a job row.
func ReadJobState(metadata []byte) (JobState, error) {
	var s JobState
	if len(metadata) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(metadata, &s); err != nil {
		return JobState{}, fmt.Errorf("backfill job metadata: %w", err)
	}
	return s, nil
}

// waitForMapData returns once no job writes map data (GeodataSlotBusy) and
// ready, if given, has no objection. The backfills call it before every
// activity: one computed from half-loaded map data would keep the wrong
// result. The answer is a hint, not a lock: a map data job may start while an
// activity is computed.
//
// The state lives in background_jobs, so the wait holds across processes;
// the row of the waiting job (jobID, "" without one) says that it waits
// (JobState), and a process that takes the row over waits on.
func waitForMapData(ctx context.Context, db *database.DB, jobID string, ready ReadyFunc) error {
	jobs := dbaccount.System(ctx, dbaccount.Jobs)
	waiting, failed := false, 0
	for {
		busy, err := database.GeodataSlotBusy(jobs, db.Pool)
		if err == nil && !busy && ready != nil {
			err = ready(ctx)
		}
		pause := mapDataPoll
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			failed++
			if failed == mapDataTries {
				return fmt.Errorf("check the map data: %w", err)
			}
			pause = mapDataRetry
			slog.Warn("backfill: checking the map data failed, trying again", "job_id", jobID, "error", err)
		case !busy:
			if waiting {
				slog.Info("backfill: map data is free, going on", "job_id", jobID)
				recordWaitEnd(jobs, db, jobID)
			}
			return nil
		default:
			failed = 0
			if !waiting {
				waiting = true
				slog.Info("backfill: waiting for a map data job", "job_id", jobID)
				recordWait(jobs, db, jobID)
			}
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// recordWait marks the row of a job that begins to wait.
func recordWait(ctx context.Context, db *database.DB, jobID string) {
	recordJobState(ctx, db, jobID, `
		UPDATE background_jobs
		   SET metadata = COALESCE(metadata, '{}'::jsonb) || '{"waiting_for_map_data": true}'::jsonb,
		       phase = $2, updated_at = now()
		 WHERE id = $1::uuid AND status = 'running'`, PhaseWaitingForMapData)
}

// recordWaitEnd takes the mark off a row that has one. It leaves a row
// without a mark alone, so that a run taken over again and again keeps the
// age of its work.
func recordWaitEnd(ctx context.Context, db *database.DB, jobID string) {
	recordJobState(ctx, db, jobID, `
		UPDATE background_jobs
		   SET metadata = metadata - 'waiting_for_map_data' || jsonb_build_object('work_started_at', now()),
		       phase = NULL, updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND metadata ? 'waiting_for_map_data'`)
}

// recordJobState runs one of the updates above. A failure is only logged:
// the row is display, and the mark only decides whether it may still be taken
// over.
func recordJobState(ctx context.Context, db *database.DB, jobID, sql string, args ...any) {
	if jobID == "" {
		return
	}
	if _, err := db.Pool.Exec(ctx, sql, append([]any{jobID}, args...)...); err != nil {
		slog.Warn("backfill: recording the state of the job failed", "job_id", jobID, "error", err)
	}
}

// startAfterMapData is the first wait of a run. It also ends the wait of the
// process this run was taken over from.
func startAfterMapData(ctx context.Context, db *database.DB, jobID string, ready ReadyFunc) error {
	if err := waitForMapData(ctx, db, jobID, ready); err != nil {
		return err
	}
	recordWaitEnd(dbaccount.System(ctx, dbaccount.Jobs), db, jobID)
	return nil
}

// startProgress shows the job at 0 of total. The number counted at the start
// is out of date after a wait or a takeover.
func startProgress(ctx context.Context, db *database.DB, jobID string, total int) {
	recordJobState(dbaccount.System(ctx, dbaccount.Jobs), db, jobID, `
		UPDATE background_jobs SET progress_current = 0, progress_total = $2
		 WHERE id = $1::uuid AND status = 'running'`, int64(total))
}
