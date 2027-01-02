package geodata

import (
	"context"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// ImportContentVersion tracks what users get from a fresh import. Raise
// it only for added or corrected map content, never for technical changes.
// Update the geodata.hints.olderContent example in every locale with it.
const ImportContentVersion = 2

// ImportState lives beside the step timings in last_run_stats. Older
// workers replace attempt on every checkpoint, but merge only completed
// steps into last_run_stats. Generation invalidates a read if an older
// worker imported new data without recording a path.
type ImportState struct {
	ContentVersion int             `json:"content_version,omitempty"`
	Generation     int64           `json:"generation"`
	JobID          string          `json:"job_id,omitempty"`
	Latest         *osm.ImportRead `json:"latest,omitempty"`
	Previous       *osm.ImportRead `json:"previous,omitempty"`
	ReadingMemory  bool            `json:"reading_memory,omitempty"`
	Interrupted    bool            `json:"interrupted,omitempty"`
}

// Only a reaped job (or a job already purged from history) counts.
// A live worker can report an interruption when its heartbeat fails.
const lostImportWorker = `(j.id IS NULL OR (j.status = 'failed' AND j.error IS NOT DISTINCT FROM 'interrupted'
    AND NOT COALESCE(j.metadata ? 'ownership_lost', false)))`

// The job that started a read is independent of working_job_id, which an
// older worker can release. Only an unclosed memory read needs a job lookup.
// If its job has already expired, the unclosed read is the remaining trace.
func (s *ImportState) resolve(generation int64, lostRead bool) {
	if s.Generation != generation {
		*s = ImportState{}
	} else if lostRead {
		s.Interrupted = true
	}
}

// ImportReads reports the current and most recent import. A retry in the
// same run replaces its path, rather than becoming a second import.
func (a Area) ImportReads(working bool) (current, last *osm.ImportRead, interrupted bool) {
	s := a.Import
	if working && a.WorkingJobID != nil && *a.WorkingJobID == s.JobID && a.WorkingStep != nil && *a.WorkingStep == string(StepOSMImport) {
		return s.Latest, s.Previous, s.Interrupted
	}
	return nil, s.Latest, s.Interrupted
}

func (r *Reconciler) readRecorder(ctx context.Context, run *areaRun) func(osm.ImportRead, bool) error {
	return func(read osm.ImportRead, readingMemory bool) error {
		s := run.area.Import
		if s.JobID != run.jobID {
			s.Previous = s.Latest
		}
		s.Generation, s.JobID = run.area.OSMGeneration, run.jobID
		s.Latest, s.ReadingMemory = &read, readingMemory
		// Close the window even on cancellation. A worker that lost the
		// lease leaves all further writes to the next owner.
		writeCtx := ctx
		if !readingMemory && read.Reason == osm.ReadMemory && !errors.Is(context.Cause(ctx), tasks.ErrCauseOwnershipLost) {
			var cancel context.CancelFunc
			writeCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
			defer cancel()
		}
		if err := saveImportState(writeCtx, r.cfg.DB, run, s); err != nil {
			return err
		}
		run.area.Import = s
		return nil
	}
}

func saveImportState(ctx context.Context, q Querier, run *areaRun, state ImportState) error {
	raw, err := marshalJSON(state, "{}")
	if err != nil {
		return err
	}
	tag, err := q.Exec(ctx, `
        UPDATE geo_areas SET last_run_stats = jsonb_set(last_run_stats, '{osm_read}', $3::jsonb), updated_at = now()
         WHERE id = $1 AND working_job_id = $2::uuid`, run.area.ID, run.jobID, raw)
	if err != nil {
		return fmt.Errorf("record import path of area %s: %w", run.area.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return errAreaLost
	}
	return nil
}
