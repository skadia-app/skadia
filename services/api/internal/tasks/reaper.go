package tasks

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

const reaperLockKey = "skadia.tasks.reaper"

// foreignServiceJobType is the job type the ML service writes into
// background_jobs from its own sessions. Its rows are the ML service's: it
// ends them in its periodic catch-up, the engine never does.
const foreignServiceJobType = "photo_clip_embed"

// unstampedWriterGoneSQL is true for a row (alias j) set running by an
// unstamped session whose writer can no longer be connected: the trigger
// recorded the writing session's login role and client address, the role is
// the reaper's login, and no
// unstamped client session of that role from that address is connected to
// this database. A process that does not stamp its rows (a server of an
// earlier version, a command-line run) and holds any connection keeps its
// rows; so does every process behind a shared address (Unix socket, NAT,
// connection pooler) while another unstamped session from there is
// connected. The worker pool's own sessions are stamped and do not count.
// The bound role asks the installer to check the same login and address.
func (e *Engine) unstampedWriterGoneSQL() string {
	if e.cfg.Accounts.Enabled() {
		return `j.worker_id IS NULL AND j.writer_role IS NOT NULL AND public.skadia_writer_gone(j.writer_role, j.writer_addr)`
	}
	return `
	j.worker_id IS NULL AND j.writer_role IS NOT NULL AND j.writer_role = session_user::text
	AND NOT EXISTS (
	    SELECT 1 FROM pg_stat_activity a
	     WHERE a.datname = current_database()
	       AND a.backend_type = 'client backend'
	       AND a.usename::text = j.writer_role
	       AND a.client_addr IS NOT DISTINCT FROM j.writer_addr
	       AND NOT starts_with(COALESCE(a.application_name, ''), @prefix))`
}

// reapDueSlack is added to the time until the next lease end, so that the
// pass sees the lease as ended on the database clock; reapMinWait keeps the
// loop from spinning on a lease that ends in an instant.
const (
	reapDueSlack = 500 * time.Millisecond
	reapMinWait  = time.Second
)

// reaperLoop runs a pass every Reaper interval, and earlier when the lease
// of another worker that owns running rows ends before that: after a crash
// and a quick restart, the dead worker's rows are reaped right when its
// lease (or TakeoverAfter for a takeover) ends, not up to one interval
// later. Which rows are reaped is decided by the pass alone. Until this
// worker's own heartbeat has settled (reapSettleLeft) passes are skipped;
// the loop then wakes when it has settled, neither earlier nor a whole
// interval later.
func (e *Engine) reaperLoop() {
	ctx := e.loopsCtx
	for {
		e.ReapOnce(ctx)
		wait := e.t.Reaper
		if d, ok := e.nextLeaseEnd(ctx); ok && d+reapDueSlack < wait {
			wait = max(d+reapDueSlack, reapMinWait)
		}
		if left := e.reapSettleLeft(); left > 0 {
			wait = max(left, reapMinWait)
		}
		if !sleepCtx(ctx, wait) {
			return
		}
	}
}

// reapSettleLeft returns how long the reaper still has to wait before it
// may judge other workers by their heartbeats; 0 when it may now. A worker
// is judged dead when its heartbeat is older than the lease, which after a
// database outage longer than the lease is true of every worker until it
// has heartbeated again. A pass therefore needs this worker's own heartbeat
// to be fresh, and ReapSettle to have passed since it (re)started, so that
// peers alive through the outage had their chance to heartbeat too.
// Without a fresh heartbeat it returns ReapSettle as the time to look again.
func (e *Engine) reapSettleLeft() time.Duration {
	since := e.hbSince.Load()
	if since == 0 || e.fenced.Load() || e.claimPaused() {
		return max(e.t.ReapSettle, reapMinWait)
	}
	return max(e.t.ReapSettle-e.now().Sub(time.Unix(0, since)), 0)
}

// nextLeaseEnd returns the time until the next point at which the reaper
// may act on rows of another worker: the end of the lease of a worker that
// owns running rows, or the end of TakeoverAfter of a worker past its lease
// that owns running legacy rows (resumable ones wait for it). ok is false
// when no such point lies ahead.
func (e *Engine) nextLeaseEnd(ctx context.Context) (time.Duration, bool) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	var secs *float64
	err := e.pool.QueryRow(sctx, `
		SELECT EXTRACT(EPOCH FROM min(d.due) - now())::float8 FROM (
		    SELECT w.heartbeat_at + make_interval(secs => $2) AS due
		      FROM task_workers w
		     WHERE w.worker_id <> $1
		       AND w.heartbeat_at > now() - make_interval(secs => $2)
		       AND (EXISTS (SELECT 1 FROM background_jobs j WHERE j.worker_id = w.worker_id AND j.status = 'running')
		            OR EXISTS (SELECT 1 FROM garmin_import_jobs j WHERE j.worker_id = w.worker_id AND j.status = 'running')
		            OR EXISTS (SELECT 1 FROM strava_import_jobs j WHERE j.worker_id = w.worker_id AND j.status = 'running'))
		    UNION ALL
		    SELECT w.heartbeat_at + make_interval(secs => $3)
		      FROM task_workers w
		     WHERE w.worker_id <> $1
		       AND w.heartbeat_at <= now() - make_interval(secs => $2)
		       AND w.heartbeat_at > now() - make_interval(secs => $3)
		       AND EXISTS (SELECT 1 FROM background_jobs j
		                    WHERE j.worker_id = w.worker_id AND j.status = 'running' AND j.task_key IS NULL)
		) d`, e.cfg.WorkerID, e.leaseSeconds(), e.t.TakeoverAfter.Seconds()).Scan(&secs)
	if err != nil {
		if ctx.Err() == nil {
			slog.Debug("tasks: reaper: next lease end unknown", "error", err)
		}
		return 0, false
	}
	if secs == nil || *secs < 0 {
		return 0, false
	}
	return time.Duration(*secs * float64(time.Second)), true
}

// orphanRow is a running background_jobs row of a worker that is not alive.
type orphanRow struct {
	id           string
	userID       string
	jobType      string
	taskKey      *string
	shutdownMark bool
	startedAt    time.Time
	metadata     []byte
	worker       string
	noWorkerRow  bool
	deadLong     bool
	// cancelReq marks a row an admin asked to cancel: it is ended as
	// cancelled, never taken over or resumed.
	cancelReq bool
	// updatedAt is the row's updated_at as listed: a takeover applies only
	// to the row version it judged.
	updatedAt *time.Time
}

// ReapOnce runs one reaper pass (§4.7) if this instance's heartbeat has
// settled (reapSettleLeft) and it gets the reaper lock.
func (e *Engine) ReapOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	if left := e.reapSettleLeft(); left > 0 {
		slog.Debug("tasks: reaper waits for the own heartbeat to settle", "left", left)
		return
	}
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	lctx, cancel := e.stmtCtx(ctx)
	var got bool
	err := e.withHB(lctx, func(conn *pgx.Conn) error {
		return conn.QueryRow(lctx, `SELECT pg_try_advisory_lock(hashtext($1))`, reaperLockKey).Scan(&got)
	})
	cancel()
	if err != nil {
		slog.Debug("tasks: reaper lock unavailable", "error", err)
		return
	}
	if !got {
		return
	}
	defer func() {
		uctx, ucancel := e.stmtCtx(context.WithoutCancel(ctx))
		defer ucancel()
		_ = e.withHB(uctx, func(conn *pgx.Conn) error {
			_, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtext($1))`, reaperLockKey)
			return err
		})
	}()

	e.reapJobs(ctx)
	e.reapUnstampedJobs(ctx)
	e.reapImportJobs(ctx)
	e.repairSchedules(ctx)
	e.reapWorkerRows(ctx)
}

// reapJobs ends or takes over the running background_jobs rows of workers
// that are not alive. Rows without a worker are left to reapUnstampedJobs;
// lease jobs (run_params set), which the stamp trigger leaves unstamped
// because their lease decides which process runs them and any process
// claims one whose lease is absent or expired, are never touched.
func (e *Engine) reapJobs(ctx context.Context) {
	orphans, err := e.listOrphans(ctx)
	if err != nil {
		slog.Warn("tasks: reaper: listing orphans failed", "error", err)
		return
	}
	for _, o := range orphans {
		if ctx.Err() != nil {
			return
		}
		e.endOrphan(ctx, o, true)
	}
}

// listOrphans lists the running background_jobs rows of other workers that
// are not alive.
func (e *Engine) listOrphans(ctx context.Context) ([]orphanRow, error) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	rows, err := e.pool.Query(sctx, `
		SELECT j.id::text, j.user_id, j.job_type, j.task_key, COALESCE(j.metadata ? 'shutdown_at', false),
		       j.started_at, j.metadata, j.worker_id, w.worker_id IS NULL,
		       COALESCE(w.heartbeat_at <= now() - make_interval(secs => $3), true),
		       j.cancel_requested_at IS NOT NULL, j.updated_at
		  FROM background_jobs j
		  LEFT JOIN task_workers w ON w.worker_id = j.worker_id
		 WHERE j.status = 'running' AND j.worker_id IS NOT NULL AND j.worker_id <> $1
		   AND (w.worker_id IS NULL OR w.heartbeat_at <= now() - make_interval(secs => $2))
		 ORDER BY j.started_at`,
		e.cfg.WorkerID, e.leaseSeconds(), e.t.TakeoverAfter.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (orphanRow, error) {
		var o orphanRow
		err := r.Scan(&o.id, &o.userID, &o.jobType, &o.taskKey, &o.shutdownMark, &o.startedAt, &o.metadata,
			&o.worker, &o.noWorkerRow, &o.deadLong, &o.cancelReq, &o.updatedAt)
		return o, err
	})
}

// endOrphan ends a running row whose code is gone: an engine run through
// §4.9 (shutdown branch when it carries the shutdown mark, else interrupted
// with RetryInterrupted), a resumable legacy job by takeover (reaper only),
// anything else as interrupted. A row an admin asked to cancel ends as
// cancelled, like a cancel its owner carried out: an engine run is not
// retried and notifies nobody, and no job is taken over or resumed.
func (e *Engine) endOrphan(ctx context.Context, o orphanRow, fromReaper bool) {
	if o.taskKey != nil {
		out := outcome{kind: outcomeFailed, code: CodeInterrupted}
		switch {
		case o.cancelReq:
			out = outcome{kind: outcomeFailed, code: CodeCancelled}
		case o.shutdownMark:
			out = outcome{kind: outcomeShutdown}
		}
		cctx, cancel := e.stmtCtx(ctx)
		ok, err := e.completeRun(cctx, completion{jobID: o.id, expectedWorker: o.worker, out: out})
		cancel()
		if err != nil {
			slog.Warn("tasks: ending orphaned run failed", "job_id", o.id, "error", err)
			return
		}
		if ok {
			e.metrics.ReapedOrphans.WithLabelValues("background_jobs").Inc()
			slog.Info("tasks: orphaned run ended", "job_id", o.id, "task", *o.taskKey,
				"shutdown", o.shutdownMark, "cancelled", o.cancelReq)
		}
		return
	}
	legacy := LegacyJob{ID: o.id, UserID: o.userID, JobType: o.jobType, StartedAt: o.startedAt, Metadata: o.metadata}
	if fromReaper && !o.cancelReq && e.hooks.Resumable != nil && e.hooks.Resumable(legacy) {
		if e.closing.Load() || (!o.noWorkerRow && !o.deadLong) {
			return // the owner may still be fencing itself; wait until TakeoverAfter
		}
		if e.cfg.RunsTasks {
			if e.canResume(ctx, legacy) == nil {
				e.takeOver(ctx, o, legacy)
			}
			return
		}
		// Non-workers leave resumable jobs to a task worker. Without any
		// alive task worker the row would block its user's jobs until it is
		// too old to resume, so it is failed as interrupted below.
		if alive, err := e.taskWorkerAlive(ctx); err != nil || alive {
			return
		}
	}
	code := CodeInterrupted
	if o.cancelReq {
		code = CodeCancelled
	}
	cctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	tag, err := e.pool.Exec(cctx, `
		UPDATE background_jobs SET status = 'failed', finished_at = now(), error = $3, updated_at = now()
		 WHERE id = $1::uuid AND status = 'running' AND worker_id = $2`, o.id, o.worker, code)
	if err != nil {
		slog.Warn("tasks: failing interrupted job failed", "job_id", o.id, "error", err)
		return
	}
	if tag.RowsAffected() > 0 {
		e.metrics.ReapedOrphans.WithLabelValues("background_jobs").Inc()
		slog.Info("tasks: orphaned job ended", "job_id", o.id, "job_type", o.jobType, "error", code)
	}
}

// canResume asks the CanResume hook.
func (e *Engine) canResume(ctx context.Context, job LegacyJob) error {
	if e.hooks.CanResume == nil {
		return nil
	}
	cctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	err := e.hooks.CanResume(cctx, job)
	if err != nil && !errors.Is(err, ErrNotThisWorker) {
		slog.Warn("tasks: checking a job before its takeover failed", "job_id", job.ID, "job_type", job.JobType, "error", err)
	}
	return err
}

// taskWorkerAlive reports whether any alive worker claims tasks.
func (e *Engine) taskWorkerAlive(ctx context.Context) (bool, error) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	var alive bool
	err := e.pool.QueryRow(sctx, `
		SELECT EXISTS (SELECT 1 FROM task_workers
		                WHERE runs_tasks AND heartbeat_at > now() - make_interval(secs => $1))`,
		e.leaseSeconds()).Scan(&alive)
	return alive, err
}

// takeOver moves a resumable orphan to this worker and starts its resume
// function after the commit. A cancel request that arrived after the
// orphan was listed leaves the row to the next pass, which ends it.
//
// The update applies only to the row version the reaper listed
// (updated_at): the owner, whose heartbeat may recover at the same
// moment, claims the row in resumeOwn by bumping updated_at first. Under
// READ COMMITTED an update that waited for the other one's row lock
// re-checks its conditions on the new row version, so whichever commits
// first wins and the other matches no row.
//
// The row is marked cancellable, as GoJob would mark it: when the resume
// function cannot start (Resume failed to load the job), the heartbeat's
// own-orphan path, which acts on cancellable rows only, resumes it again
// or ends it.
func (e *Engine) takeOver(ctx context.Context, o orphanRow, job LegacyJob) {
	cctx, cancel := e.stmtCtx(ctx)
	var id string
	err := e.pool.QueryRow(cctx, `
		UPDATE background_jobs SET worker_id = $3, cancellable = true, updated_at = now()
		 WHERE id = $1::uuid AND worker_id = $2 AND status = 'running' AND cancel_requested_at IS NULL
		   AND updated_at IS NOT DISTINCT FROM $4
		RETURNING id::text`, o.id, o.worker, e.cfg.WorkerID, o.updatedAt).Scan(&id)
	cancel()
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		slog.Warn("tasks: taking over resumable job failed", "job_id", o.id, "error", err)
		return
	}
	e.metrics.ReapedOrphans.WithLabelValues("background_jobs").Inc()
	slog.Info("tasks: resumable job taken over", "job_id", o.id, "job_type", o.jobType, "from_worker", o.worker)
	if e.hooks.Resume != nil {
		e.hooks.Resume(job)
	}
}

// reapUnstampedJobs fails, as interrupted, the running background_jobs rows
// set running by an unstamped session whose writer is gone
// (unstampedWriterGoneSQL). No worker owns such a row, so none would ever end
// it, and it would block its user's job type (idx_bg_jobs_one_running).
// Lease jobs belong to their lease and the ML service's rows to that
// service; both are left alone.
func (e *Engine) reapUnstampedJobs(ctx context.Context) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	tag, err := e.pool.Exec(sctx, `
		UPDATE background_jobs j
		   SET status = 'failed', finished_at = now(), error = @code, updated_at = now()
		 WHERE j.status = 'running' AND j.run_params IS NULL AND j.job_type <> @foreign
		   AND `+e.unstampedWriterGoneSQL(),
		pgx.NamedArgs{"prefix": database.WorkerApplicationName(""), "code": CodeInterrupted, "foreign": foreignServiceJobType})
	if err != nil {
		slog.Warn("tasks: reaper: unstamped jobs failed", "error", err)
		return
	}
	if n := tag.RowsAffected(); n > 0 {
		e.metrics.ReapedOrphans.WithLabelValues("background_jobs").Add(float64(n))
		slog.Info("tasks: interrupted jobs of a gone unstamped process failed", "count", n)
	}
}

// reapImportJobs fails the running import rows of workers that are not
// alive, and those of gone unstamped writers (unstampedWriterGoneSQL).
func (e *Engine) reapImportJobs(ctx context.Context) {
	for _, table := range []string{"garmin_import_jobs", "strava_import_jobs"} {
		sctx, cancel := e.stmtCtx(ctx)
		tag, err := e.pool.Exec(sctx, `
			UPDATE `+table+` j
			   SET status = 'failed', completed_at = now(), current_module=NULL, errors = jsonb_build_array(@code::text)
			 WHERE j.status = 'running'
			   AND ((j.worker_id IS NOT NULL AND j.worker_id <> @worker
			         AND NOT EXISTS (SELECT 1 FROM task_workers w
			                          WHERE w.worker_id = j.worker_id
			                            AND w.heartbeat_at > now() - make_interval(secs => @lease)))
			        OR (`+e.unstampedWriterGoneSQL()+`))`,
			pgx.NamedArgs{"prefix": database.WorkerApplicationName(""), "worker": e.cfg.WorkerID, "lease": e.leaseSeconds(), "code": importdiag.JobError("interrupted")})
		cancel()
		if err != nil {
			slog.Warn("tasks: reaper: import jobs failed", "table", table, "reason", importdiag.LogReason(err))
			continue
		}
		if n := tag.RowsAffected(); n > 0 {
			e.metrics.ReapedOrphans.WithLabelValues(table).Add(float64(n))
			slog.Info("tasks: interrupted imports failed", "table", table, "count", n)
		}
	}
}

// repairSchedules gives enabled schedules without a due time and without a
// running job their next time again (crash between completion and update).
// Manual schedules are due only when requested and are not read at all, so
// that the scan neither grows with them nor locks them.
func (e *Engine) repairSchedules(ctx context.Context) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	tx, err := e.pool.Begin(sctx)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(sctx)) }()
	var now time.Time
	rows, err := tx.Query(sctx, `
		SELECT `+scheduleCols+`, now()
		  FROM task_schedules s
		 WHERE s.enabled AND NOT s.retired AND s.next_run_at IS NULL AND s.kind <> 'manual'
		   AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.schedule_id = s.id AND j.status = 'running')
		 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		slog.Warn("tasks: schedule repair query failed", "error", err)
		return
	}
	var list []scheduleRow
	for rows.Next() {
		s, err := scanSchedule(rows, &now)
		if err != nil {
			rows.Close()
			return
		}
		list = append(list, s)
	}
	rows.Close()
	if rows.Err() != nil {
		return
	}
	repaired := 0
	for _, s := range list {
		var next *time.Time
		switch s.Timing.Kind {
		case KindInterval, KindCalendar:
			n, err := NextRun(s.Timing, now)
			if err != nil || n.IsZero() {
				continue
			}
			next = &n
		case KindOnce:
			if s.LastRunAt == nil && s.Timing.RunAt != nil {
				next = s.Timing.RunAt
			}
		case KindEvent:
			if s.PendingEvent != nil {
				next = &now
			}
		}
		if next == nil {
			continue
		}
		if _, err := tx.Exec(sctx, `UPDATE task_schedules SET next_run_at = $2, updated_at = now() WHERE id = $1::uuid`, s.ID, *next); err != nil {
			return
		}
		repaired++
	}
	if err := tx.Commit(sctx); err == nil && repaired > 0 {
		slog.Info("tasks: schedules repaired", "count", repaired)
	}
}

// reapWorkerRows deletes long-dead worker rows, terminates sessions of dead
// registered workers and resets regions stuck in importing.
func (e *Engine) reapWorkerRows(ctx context.Context) {
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	// Sessions of registered, dead workers only (never unstamped sessions,
	// never other applications). The function takes this worker from the
	// session, where the pool of the server names it.
	_, err := e.pool.Exec(sctx, "SELECT public.skadia_reap_worker_sessions($1)", e.leaseSeconds())
	if err != nil {
		slog.Warn("tasks: terminating sessions of dead workers failed", "error", err)
	}
	if tag, err := e.pool.Exec(sctx, `
		DELETE FROM task_workers WHERE worker_id <> $1 AND heartbeat_at < now() - make_interval(secs => $2)`,
		e.cfg.WorkerID, e.t.WorkerRetention.Seconds()); err != nil {
		slog.Warn("tasks: deleting dead worker rows failed", "error", err)
	} else if tag.RowsAffected() > 0 {
		slog.Info("tasks: dead worker rows deleted", "count", tag.RowsAffected())
	}
	if e.skipRegionReset {
		return
	}
	// Regions stay 'importing' only while some geodata job runs: on an alive
	// worker, or unstamped (another process of the installation).
	if tag, err := e.pool.Exec(sctx, `
		UPDATE osm_import_regions SET status = 'failed'
		 WHERE status = 'importing'
		   AND NOT EXISTS (
		       SELECT 1 FROM background_jobs j
		         LEFT JOIN task_workers w ON w.worker_id = j.worker_id
		        WHERE j.status = 'running'
		          AND (j.resource_class = 'geodata' OR j.job_type = ANY($1::text[]))
		          AND (j.worker_id IS NULL OR w.heartbeat_at > now() - make_interval(secs => $2)))`,
		e.legacyGeodataTypes(), e.leaseSeconds()); err != nil {
		slog.Warn("tasks: resetting importing regions failed", "error", err)
	} else if tag.RowsAffected() > 0 {
		slog.Info("tasks: importing regions without a running import set to failed", "count", tag.RowsAffected())
	}
}
