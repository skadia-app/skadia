package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

var errHeartbeatFault = errors.New("tasks: heartbeat connection fault injected")

// hbConnect opens the dedicated heartbeat connection, stamped like the
// worker pool (application_name and skadia.worker_id).
func (e *Engine) hbConnect(ctx context.Context) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(e.cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = map[string]string{}
	}
	cfg.RuntimeParams["application_name"] = e.ApplicationName()
	if e.cfg.Accounts.Enabled() {
		cfg.RuntimeParams["skadia.worker_id"] = e.cfg.WorkerID
		return e.cfg.Accounts.Connect(ctx, cfg)
	}
	conn, err := e.cfg.Accounts.Connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SELECT set_config('skadia.worker_id', $1, false)`, e.cfg.WorkerID); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

// withHB runs fn on the heartbeat connection, (re)connecting as needed. Any
// error drops the connection so the next call reconnects.
func (e *Engine) withHB(ctx context.Context, fn func(conn *pgx.Conn) error) error {
	e.hbMu.Lock()
	defer e.hbMu.Unlock()
	if e.hbFault.Load() {
		e.dropHBLocked()
		return errHeartbeatFault
	}
	if e.hbConn == nil || e.hbConn.IsClosed() {
		conn, err := e.hbConnect(ctx)
		if err != nil {
			return err
		}
		e.hbConn = conn
	}
	if err := fn(e.hbConn); err != nil {
		e.dropHBLocked()
		return err
	}
	return nil
}

// hbDo runs a heartbeat statement on the heartbeat connection and, when
// that fails (the connection broke or cannot be opened again, for example
// because max_connections is exhausted), once more on a connection of the
// worker pool. A worker whose pool still works must not look dead: peers
// would end its jobs, and fencing stops only the jobs in its local set.
// The statements are idempotent, so running one twice is harmless. The
// reaper lock is a session lock and stays on the heartbeat connection.
func (e *Engine) hbDo(ctx context.Context, fn func(conn *pgx.Conn) error) error {
	err := e.withHB(ctx, fn)
	if err == nil || ctx.Err() != nil || dbaccount.Refused(err) || errors.Is(err, errHeartbeatFault) {
		return err
	}
	pc, aerr := e.pool.Acquire(ctx)
	if aerr != nil {
		return errors.Join(err, aerr)
	}
	defer pc.Release()
	if perr := fn(pc.Conn()); perr != nil {
		return errors.Join(err, perr)
	}
	slog.Debug("tasks: heartbeat statement ran on a pool connection", "worker_id", e.cfg.WorkerID, "error", err)
	return nil
}

func (e *Engine) dropHBLocked() {
	if e.hbConn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = e.hbConn.Close(ctx)
		cancel()
		e.hbConn = nil
	}
}

func (e *Engine) heartbeatLoop() {
	ctx := e.hbCtx
	for {
		e.heartbeatOnce(ctx)
		if !sleepCtx(ctx, e.t.Heartbeat) {
			return
		}
	}
}

// ownRow is a running job row owned by this worker.
type ownRow struct {
	id           string
	table        string
	cancellable  bool
	cancelReq    bool
	taskKey      *string
	shutdownMark bool
	userID       string
	jobType      string
	startedAt    time.Time
	metadata     []byte
}

// fenceLoop checks self-fencing on its own clock, so a heartbeat statement
// that hangs until its timeout cannot delay the fencing past the lease.
func (e *Engine) fenceLoop() {
	ctx := e.hbCtx
	every := max(e.t.FenceAfter/10, 10*time.Millisecond)
	for sleepCtx(ctx, every) {
		e.checkFencing()
	}
}

// heartbeatOnce performs one heartbeat (§4.4) and the self-fencing check.
func (e *Engine) heartbeatOnce(ctx context.Context) {
	sent := e.now()
	dbNow, err := e.heartbeat(ctx)
	if err == nil {
		e.noteHeartbeat(sent, e.now(), dbNow)
		e.hbSince.CompareAndSwap(0, sent.UnixNano())
		if e.fenced.CompareAndSwap(true, false) {
			slog.Info("tasks: heartbeat recovered, claiming resumes", "worker_id", e.cfg.WorkerID)
		}
		return
	}
	// Peers may have missed their heartbeats for the same reason: the
	// reaper waits until this worker's heartbeat has settled again.
	e.hbSince.Store(0)
	if ctx.Err() != nil {
		return
	}
	slog.Warn("tasks: heartbeat failed", "worker_id", e.cfg.WorkerID, "error", err)
	e.checkFencing()
}

// checkFencing cancels the local job set when no heartbeat succeeded for
// FenceAfter and peers were known at the last successful one.
func (e *Engine) checkFencing() {
	last := time.Unix(0, e.lastHB.Load())
	if e.now().Sub(last) <= e.t.FenceAfter {
		return
	}
	if !e.peersKnown.Load() {
		return // a single instance has nobody to collide with; claiming pauses only
	}
	if e.fenced.CompareAndSwap(false, true) {
		n := e.cancelAllLocal(ErrCauseOwnershipLost)
		slog.Error("tasks: no heartbeat, fencing this instance: local jobs cancelled", "worker_id", e.cfg.WorkerID, "jobs", n)
	} else {
		// Jobs started while fenced (GoJob) are cancelled as well.
		e.cancelAllLocal(ErrCauseOwnershipLost)
	}
}

func (e *Engine) heartbeat(ctx context.Context) (time.Time, error) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	sctx, cancel := e.stmtCtx(ctx)
	defer cancel()
	me := e.cfg.WorkerID
	vols := e.currentVolumes()
	if vols == nil {
		vols = []string{}
	}
	var peers bool
	var alive int
	var dbNow time.Time
	err := e.hbDo(sctx, func(conn *pgx.Conn) error {
		err := conn.QueryRow(sctx, `UPDATE task_workers SET heartbeat_at = now() WHERE worker_id = $1 RETURNING now()`, me).Scan(&dbNow)
		if errors.Is(err, pgx.ErrNoRows) {
			// Our row is gone (deleted as long dead): register again.
			err = conn.QueryRow(sctx, `
				INSERT INTO task_workers (worker_id, hostname, runs_tasks, volumes) VALUES ($1, $2, $3, $4)
				ON CONFLICT (worker_id) DO UPDATE SET heartbeat_at = now()
				RETURNING now()`,
				me, e.cfg.Hostname, e.cfg.RunsTasks, vols).Scan(&dbNow)
		}
		if err != nil {
			return err
		}
		return conn.QueryRow(sctx, `
			SELECT EXISTS (SELECT 1 FROM task_workers
			                WHERE worker_id <> $1 AND heartbeat_at > now() - make_interval(secs => $2)),
			       (SELECT count(*) FROM task_workers WHERE heartbeat_at > now() - make_interval(secs => $3))`,
			me, e.t.PeerWindow.Seconds(), e.leaseSeconds()).Scan(&peers, &alive)
	})
	if err != nil {
		return time.Time{}, err
	}
	e.peersKnown.Store(peers)
	e.metrics.AliveWorkers.Set(float64(alive))

	// First copy the local ids, then load the own running rows: a run
	// claimed and registered while the query runs is not in the copy and
	// cannot be judged by a result that might miss its row.
	local := e.localIDs()
	var rows []ownRow
	err = e.hbDo(sctx, func(conn *pgx.Conn) error {
		r, err := conn.Query(sctx, `
			SELECT id::text, 'background_jobs', cancellable, cancel_requested_at IS NOT NULL, task_key,
			       COALESCE(metadata ? 'shutdown_at', false), user_id, job_type, started_at, metadata
			  FROM background_jobs WHERE worker_id = $1 AND status = 'running'
			UNION ALL
			SELECT id::text, 'garmin_import_jobs', false, false, NULL, false, user_id::text, 'garmin_import',
			       COALESCE(started_at, created_at), NULL
			  FROM garmin_import_jobs WHERE worker_id = $1 AND status = 'running'
			UNION ALL
			SELECT id::text, 'strava_import_jobs', false, false, NULL, false, user_id::text, 'strava_import',
			       COALESCE(started_at, created_at), NULL
			  FROM strava_import_jobs WHERE worker_id = $1 AND status = 'running'`, me)
		if err != nil {
			return err
		}
		rows, err = pgx.CollectRows(r, func(row pgx.CollectableRow) (ownRow, error) {
			var o ownRow
			err := row.Scan(&o.id, &o.table, &o.cancellable, &o.cancelReq, &o.taskKey, &o.shutdownMark,
				&o.userID, &o.jobType, &o.startedAt, &o.metadata)
			return o, err
		})
		return err
	})
	if err != nil {
		return time.Time{}, err
	}
	e.applyOwnership(ctx, local, rows)
	return dbNow, nil
}

// applyOwnership acts on the heartbeat's view of the own rows.
func (e *Engine) applyOwnership(ctx context.Context, local map[string]bool, rows []ownRow) {
	running := make(map[string]ownRow, len(rows))
	for _, r := range rows {
		running[r.id] = r
	}
	for id := range local {
		if _, ok := running[id]; !ok {
			if e.cancelLocal(id, ErrCauseOwnershipLost) {
				slog.Warn("tasks: job row no longer owned by this worker, cancelling", "job_id", id)
			}
		}
	}
	missing := map[string]bool{}
	for _, r := range rows {
		if r.table != "background_jobs" {
			continue
		}
		if r.cancelReq && local[r.id] {
			e.cancelLocal(r.id, ErrCauseCancelled)
		}
		// While closing, resumable jobs stopped by the shutdown leave their
		// row running on purpose, for a peer or the next start to take over.
		if r.cancellable && !local[r.id] && !e.closing.Load() {
			if e.prevMissingHas(r.id) {
				if e.resumeOwn(ctx, r) {
					continue
				}
				slog.Warn("tasks: own running job has no code behind it, ending it", "job_id", r.id, "job_type", r.jobType)
				e.endOrphan(ctx, orphanRow{
					id: r.id, userID: r.userID, jobType: r.jobType, taskKey: r.taskKey,
					shutdownMark: r.shutdownMark, startedAt: r.startedAt, metadata: r.metadata,
					worker: e.cfg.WorkerID, cancelReq: r.cancelReq,
				}, false)
			} else {
				missing[r.id] = true
			}
		}
	}
	e.mu.Lock()
	e.prevMissing = missing
	e.mu.Unlock()

	now := e.now()
	for _, j := range e.localJobs() {
		if j.overLimit(now) {
			slog.Warn("tasks: unit of work exceeded its time limit, cancelling", "job_id", j.id, "unit", j.unitLabel)
			j.cancel(ErrCauseTimeout)
		}
	}
}

// resumeOwn resumes an own resumable legacy job that lost its code, as the
// reaper resumes one taken over from a dead worker: self-fencing stops such
// a job with ownership_lost and leaves its row running for a takeover, but
// when the heartbeat recovers before the lease ends no peer takes it over.
// The row is already this worker's, so it is resumed here. A job an admin
// asked to cancel is not resumed.
//
// It reports whether the row needs nothing more from the caller. Before
// resuming, the row is claimed with a conditional update that bumps
// updated_at: a peer's reaper that listed the row as an orphan at the same
// time then no longer matches it in takeOver, and when the peer committed
// first, this claim matches no row and nothing is resumed here (the row is
// the peer's now, or ended, or has a cancel request the next heartbeat
// acts on).
func (e *Engine) resumeOwn(ctx context.Context, r ownRow) bool {
	if r.taskKey != nil || r.cancelReq || e.hooks.Resumable == nil || e.hooks.Resume == nil {
		return false
	}
	job := LegacyJob{ID: r.id, UserID: r.userID, JobType: r.jobType, StartedAt: r.startedAt, Metadata: r.metadata}
	if !e.hooks.Resumable(job) {
		return false
	}
	if err := e.canResume(ctx, job); err != nil {
		// No peer takes a row from an alive worker, so a job this worker may
		// not run ends; a failed check is made again.
		return !errors.Is(err, ErrNotThisWorker)
	}
	cctx, cancel := e.stmtCtx(ctx)
	tag, err := e.pool.Exec(cctx, `
		UPDATE background_jobs SET updated_at = GREATEST(now(), updated_at + interval '1 microsecond')
		 WHERE id = $1::uuid AND worker_id = $2 AND status = 'running' AND cancel_requested_at IS NULL`,
		r.id, e.cfg.WorkerID)
	cancel()
	if err != nil {
		slog.Warn("tasks: claiming own job for resume failed", "job_id", r.id, "error", err)
		return true // the next heartbeats try again
	}
	if tag.RowsAffected() == 0 {
		return true
	}
	slog.Info("tasks: resuming own job that lost its code", "job_id", r.id, "job_type", r.jobType)
	e.metrics.ReapedOrphans.WithLabelValues("background_jobs").Inc()
	e.hooks.Resume(job)
	return true
}

func (e *Engine) prevMissingHas(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.prevMissing[id]
}
