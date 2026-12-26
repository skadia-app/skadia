package geodata

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// decisionCodes are the last_error codes that wait for an admin action
// instead of an automatic retry; NeedsDecision and the run's queries read
// them from here.
var decisionCodes = []string{CodeSourceTooOld, CodeDiskLow, CodeInterrupted, CodeTimeout, CodeCategoriesUnknown,
	CodeSourcesInvalid, CodeSourceGone}

// Eligible reports whether the area is applied by a run at now: work is
// pending and an admin asked for it (one attempt, whatever happened before)
// or it is neither waiting for its next attempt nor for a decision.
func Eligible(a Area, now time.Time) bool {
	if !a.Pending() {
		return false
	}
	if a.ManualRequestedAt != nil {
		return true
	}
	if a.NextAttemptAt != nil && a.NextAttemptAt.After(now) {
		return false
	}
	return a.LastError == nil || !NeedsDecision(a.LastError.Code)
}

// removing reports whether the area waits for a removal.
func (a Area) removing() bool { return a.HasOp(OpDelete) || a.HasOp(OpRemoveOSM) }

// orderAreas sorts areas in the order a run applies them: removals first
// (space is freed before it is needed), then areas an admin asked for in
// the order of the requests, then the others by id.
func orderAreas(as []Area) {
	rank := func(a Area) int {
		switch {
		case a.removing():
			return 0
		case a.ManualRequestedAt != nil:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(as, func(x, y Area) int {
		if c := cmp.Compare(rank(x), rank(y)); c != 0 {
			return c
		}
		if rank(x) == 1 {
			if c := x.ManualRequestedAt.Compare(*y.ManualRequestedAt); c != 0 {
				return c
			}
		}
		return cmp.Compare(x.ID, y.ID)
	})
}

func reconcileNow(ctx context.Context, q Querier) (time.Time, error) {
	var now time.Time
	err := q.QueryRow(ctx, `SELECT now()`).Scan(&now)
	return now, err
}

// ReleaseStaleAreas handles areas whose working_job_id names a job that is
// no longer running. A job that ended as an orderly shutdown only loses the
// mark, and so does an area that waited for the grid pass (workingWaiting):
// no step of it was running. Any other area was left interrupted: such an
// area is not applied automatically again until an admin acts on it. The
// manual marker of an interrupted area is cleared when it predates the job
// (that job's attempt used it), so the area cannot run into the same end
// again by itself.
func ReleaseStaleAreas(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		WITH stale AS (
			SELECT a.id, a.working_step, `+lostImportWorker+` AS lost_worker,
			       a.last_run_stats #>> '{osm_read,job_id}' = a.working_job_id::text
			         AND a.last_run_stats #>> '{osm_read,reading_memory}' = 'true' AS reading_memory,
			       j.error IS NOT DISTINCT FROM 'shutdown' OR a.working_step IS NOT DISTINCT FROM $2 AS released,
			       j.started_at
			  FROM geo_areas a
			  LEFT JOIN background_jobs j ON j.id = a.working_job_id
			 WHERE a.working_job_id IS NOT NULL
			   AND j.status IS DISTINCT FROM 'running'
			   FOR UPDATE OF a
		)
		UPDATE geo_areas a
		   SET last_run_stats = CASE
		                WHEN s.reading_memory AND s.lost_worker AND s.working_step = $3
		                    THEN jsonb_set(a.last_run_stats, '{osm_read,interrupted}', 'true') #- '{osm_read,reading_memory}'
		                WHEN s.reading_memory THEN a.last_run_stats #- '{osm_read,reading_memory}'
		                ELSE a.last_run_stats END,
		       last_error = CASE WHEN s.released THEN a.last_error
		                         ELSE jsonb_strip_nulls(jsonb_build_object('code', $1::text, 'step', s.working_step, 'at', now())) END,
		       next_attempt_at = CASE WHEN s.released THEN a.next_attempt_at ELSE NULL END,
		       manual_requested_at = CASE WHEN NOT s.released AND (s.started_at IS NULL OR a.manual_requested_at <= s.started_at)
		                                  THEN NULL ELSE a.manual_requested_at END,
		       manual_ignore_disk = CASE WHEN NOT s.released AND (s.started_at IS NULL OR a.manual_requested_at <= s.started_at)
		                                 THEN false ELSE a.manual_ignore_disk END,
		       working_job_id = NULL, working_step = NULL, updated_at = now()
		  FROM stale s
		 WHERE a.id = s.id`, CodeInterrupted, workingWaiting, string(StepOSMImport))
	if err != nil {
		return 0, fmt.Errorf("release stale areas: %w", err)
	}
	return tag.RowsAffected(), nil
}

// MarkPendingManual is the run-now hook of geodata.reconcile: it sets the
// manual marker on every area that has work pending, is not blocked by a
// code that needs a decision, is not being applied and has no marker yet,
// so that "run now" applies all waiting areas, also outside the maintenance
// window. An existing marker and its disk override are kept; the hook never
// sets the override.
func MarkPendingManual(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE geo_areas a
		   SET manual_requested_at = now(), updated_at = now()
		 WHERE a.manual_requested_at IS NULL
		   AND (a.desired_rev > a.applied_rev OR a.refresh_requested_at IS NOT NULL)
		   AND COALESCE(a.last_error->>'code', '') <> ALL($1::text[])
		   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.id = a.working_job_id AND j.status = 'running')`,
		decisionCodes)
	if err != nil {
		return 0, fmt.Errorf("mark pending areas: %w", err)
	}
	return tag.RowsAffected(), nil
}

// AreaVolumes returns the volumes the features of all existing areas write
// to (the VolumesFn of geodata.reconcile).
func AreaVolumes(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT f FROM geo_areas, unnest(features) AS f`)
	if err != nil {
		return nil, fmt.Errorf("area volumes: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("area volumes: %w", err)
	}
	var fs []Feature
	for _, k := range keys {
		if f := Feature(k); f.Valid() {
			fs = append(fs, f)
		}
	}
	return VolumesFor(fs), nil
}
