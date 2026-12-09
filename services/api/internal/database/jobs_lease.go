package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Lease jobs are background_jobs rows that any API process may run and
// resume. A lease job carries run_params (never NULL for a lease job), a
// cursor (cursor_activity_id, the last processed activity in id order) and
// a lease (locked_by, lease_until). A process claims a job whose lease is
// absent or expired, renews the lease with every step and loses the job
// when another process claims it after the lease expired. Lease jobs are
// exempt from the startup fail path and the resume age limit: a running
// lease job may belong to another live process.

// ErrLeaseLost: the job's lease belongs to another worker now, or the job
// is no longer running. The worker must stop without writing further.
var ErrLeaseLost = errors.New("background job lease lost")

// LeaseJob is a claimed lease job.
type LeaseJob struct {
	ID, UserID, JobType string
	// Cursor is the last processed activity id; "" before the first step.
	Cursor          string
	ProgressCurrent int64
	ProgressTotal   int64
	// Params are run_params as stored by InsertLeaseJob.
	Params []byte
	// Metadata is the job's metadata ({} when unset).
	Metadata  []byte
	StartedAt time.Time
	// LockedBy is the worker that holds the lease.
	LockedBy   string
	LeaseUntil time.Time
}

func leaseTTL(ttl time.Duration) string {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return fmt.Sprintf("%d milliseconds", ttl.Milliseconds())
}

// InsertLeaseJob inserts a running lease job without a lease; a worker
// claims it with ClaimLeaseJob. Like InsertBackgroundJobGuarded it
// returns ("", false, nil) when a job of the same type is already running
// for the user. params is stored as run_params ({} when empty).
func (db *DB) InsertLeaseJob(ctx context.Context, userID, jobType string, params []byte) (string, bool, error) {
	return db.InsertLeaseJobWithPhase(ctx, userID, jobType, "", params)
}

// InsertLeaseJobWithPhase is InsertLeaseJob that stores phase ("" = none)
// in the same INSERT, so the job never shows without it.
func (db *DB) InsertLeaseJobWithPhase(ctx context.Context, userID, jobType, phase string, params []byte) (string, bool, error) {
	if len(params) == 0 {
		params = []byte("{}")
	}
	id := uuid.New().String()
	// Predicate matches idx_bg_jobs_one_running (migration 000358_lift_review_state.up.sql).
	tag, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, phase, run_params, updated_at)
		VALUES ($1, $2, $3, 'running', NULLIF($5, ''), $4::jsonb, NOW())
		ON CONFLICT (user_id, job_type) WHERE status = 'running' AND job_type <> 'lift_recompute' DO NOTHING
	`, id, userID, jobType, string(params), phase)
	if err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
			return "", false, nil
		}
		return "", false, err
	}
	if tag.RowsAffected() == 0 {
		return "", false, nil
	}
	return id, true, nil
}

// ClaimLeaseJob claims the oldest running lease job of one of the given
// types whose lease is absent or expired, and leases it to workerID for
// ttl. It returns (nil, nil) when there is none. A job whose lease is
// still valid is never returned, so two workers never hold the same job.
func (db *DB) ClaimLeaseJob(ctx context.Context, workerID string, types []string, ttl time.Duration) (*LeaseJob, error) {
	return db.claimLeaseJob(ctx, workerID, types, ttl, "")
}

// claimLeaseJob is ClaimLeaseJob limited to the jobs of userID when it is
// not empty. The limit exists for tests, which must not claim jobs of other
// users left in a shared database.
func (db *DB) claimLeaseJob(ctx context.Context, workerID string, types []string, ttl time.Duration, userID string) (*LeaseJob, error) {
	if workerID == "" {
		return nil, errors.New("claim lease job: empty worker id")
	}
	if len(types) == 0 {
		return nil, nil
	}
	var j LeaseJob
	var cursor *string
	err := db.Pool.QueryRow(ctx, `
		WITH picked AS (
			SELECT id
			FROM background_jobs
			WHERE status = 'running'
			  AND run_params IS NOT NULL
			  AND job_type = ANY($1::text[])
			  AND (lease_until IS NULL OR lease_until < NOW())
			  AND ($4::text IS NULL OR user_id::text = $4::text)
			ORDER BY started_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE background_jobs b
		SET locked_by = $2,
		    lease_until = NOW() + $3::interval,
		    updated_at = NOW()
		FROM picked
		WHERE b.id = picked.id
		RETURNING b.id::text, b.user_id, b.job_type, b.cursor_activity_id::text,
		          b.progress_current, b.progress_total, b.run_params,
		          COALESCE(b.metadata, '{}'::jsonb), b.started_at, b.locked_by, b.lease_until
	`, types, workerID, leaseTTL(ttl), nullString(userID)).Scan(
		&j.ID, &j.UserID, &j.JobType, &cursor,
		&j.ProgressCurrent, &j.ProgressTotal, &j.Params,
		&j.Metadata, &j.StartedAt, &j.LockedBy, &j.LeaseUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim lease job: %w", err)
	}
	j.Cursor = strOrEmpty(cursor)
	return &j, nil
}

// AdvanceLeaseJob stores the cursor and progress of workerID's job and
// renews its lease for ttl. It returns ErrLeaseLost when workerID no
// longer holds the job.
func (db *DB) AdvanceLeaseJob(ctx context.Context, jobID, workerID string, cursor string, progress int64, ttl time.Duration) error {
	return db.AdvanceLeaseJobMetadata(ctx, jobID, workerID, cursor, progress, nil, ttl)
}

// AdvanceLeaseJobMetadata is AdvanceLeaseJob that also replaces the job's
// metadata in the same statement (nil keeps it), so counters and cursor
// stay consistent across a takeover. A successful advance is progress: it
// resets the consecutive transient-failure count (LeaseJobRetries).
func (db *DB) AdvanceLeaseJobMetadata(ctx context.Context, jobID, workerID string, cursor string, progress int64, metadata []byte, ttl time.Duration) error {
	var meta *string
	if metadata != nil {
		meta = new(string(metadata))
	}
	tag, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET cursor_activity_id = NULLIF($3, '')::uuid,
		    progress_current = $4,
		    metadata = COALESCE($5::jsonb, metadata) - '`+leaseRetriesKey+`',
		    lease_until = NOW() + $6::interval,
		    updated_at = NOW()
		WHERE id = $1
		  AND locked_by = $2
		  AND status = 'running'
	`, jobID, workerID, cursor, progress, meta, leaseTTL(ttl))
	if err != nil {
		return fmt.Errorf("advance lease job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// SetLeaseJobTotal stores progress_total of workerID's job; ErrLeaseLost
// when workerID no longer holds it.
func (db *DB) SetLeaseJobTotal(ctx context.Context, jobID, workerID string, total int64) error {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs SET progress_total = $3, updated_at = NOW()
		WHERE id = $1 AND locked_by = $2 AND status = 'running'
	`, jobID, workerID, total)
	if err != nil {
		return fmt.Errorf("set lease job total: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// ReleaseLeaseJob gives up workerID's lease without finishing the job (for
// a graceful shutdown), so another process can claim it at once.
func (db *DB) ReleaseLeaseJob(ctx context.Context, jobID, workerID string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs SET locked_by = NULL, lease_until = NULL, updated_at = NOW()
		WHERE id = $1 AND locked_by = $2 AND status = 'running'
	`, jobID, workerID)
	if err != nil {
		return fmt.Errorf("release lease job: %w", err)
	}
	return nil
}

// leaseRetriesKey is the metadata key holding the number of consecutive
// transient failures of a lease job since its last advance.
const leaseRetriesKey = "lease_retries"

// LeaseJobRetries returns the consecutive transient-failure count stored in
// a lease job's metadata (0 when none).
func LeaseJobRetries(metadata []byte) int {
	if len(metadata) == 0 {
		return 0
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &m); err != nil {
		return 0
	}
	var n int
	if raw, ok := m[leaseRetriesKey]; ok {
		_ = json.Unmarshal(raw, &n)
	}
	return n
}

// RetryLeaseJobLater gives up workerID's lease after a transient failure
// without finishing the job: the cursor, progress and metadata stay as
// last advanced, the failure count becomes retries, and nobody can claim
// the job before backoff has passed (the expiry of the released lease is
// the not-before time). It returns ErrLeaseLost when workerID no longer
// holds the job.
func (db *DB) RetryLeaseJobLater(ctx context.Context, jobID, workerID string, retries int, backoff time.Duration) error {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET locked_by = NULL,
		    lease_until = NOW() + $4::interval,
		    metadata = jsonb_set(COALESCE(metadata, '{}'::jsonb), '{`+leaseRetriesKey+`}', to_jsonb($3::int)),
		    updated_at = NOW()
		WHERE id = $1 AND locked_by = $2 AND status = 'running'
	`, jobID, workerID, retries, leaseTTL(backoff))
	if err != nil {
		return fmt.Errorf("retry lease job later: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// IsTransientDBError reports whether err is a database failure that may
// pass on its own: a connection or network failure, a timeout or query
// cancellation on the server side, a serialization failure or deadlock,
// insufficient resources, or a server shutting down. Errors in the data or
// the statement (and every other SQLSTATE class) are not transient.
func IsTransientDBError(err error) bool {
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		switch pgErr.Code[:2] {
		case "08", // connection exception
			"40", // transaction rollback: serialization failure, deadlock
			"53", // insufficient resources
			"57", // operator intervention: query canceled (statement timeout), admin shutdown
			"58": // system error
			return true
		}
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var connErr *pgconn.ConnectError
	return errors.As(err, &connErr)
}

// LeaseJobCompletion describes how a lease job ends.
type LeaseJobCompletion struct {
	Failed bool
	// Cancelled ends the job as cancelled on the user's request (it wins
	// over Failed): error 'cancelled' unless Error is set, and no
	// notification, since the user asked for it.
	Cancelled bool
	Error     string
	// Metadata replaces the job's metadata when not nil.
	Metadata []byte
	Notify   CompleteJobOptions
}

// CompleteLeaseJob finishes workerID's job as completed, failed or
// cancelled and clears the lease. It returns ErrLeaseLost when workerID no
// longer holds the job. The in-app completion notification follows
// c.Notify; a cancelled job sends none.
func (db *DB) CompleteLeaseJob(ctx context.Context, jobID, workerID string, c LeaseJobCompletion) error {
	status := "completed"
	switch {
	case c.Cancelled:
		status = "cancelled"
		if c.Error == "" {
			c.Error = "cancelled"
		}
	case c.Failed:
		status = "failed"
	}
	var meta *string
	if c.Metadata != nil {
		meta = new(string(c.Metadata))
	}
	var userID, jobType string
	var entityName *string
	err := db.Pool.QueryRow(ctx, `
		UPDATE background_jobs
		SET status = $3,
		    finished_at = NOW(),
		    error = NULLIF($4, ''),
		    metadata = COALESCE($5::jsonb, metadata),
		    lease_until = NULL,
		    updated_at = NOW()
		WHERE id = $1
		  AND locked_by = $2
		  AND status = 'running'
		RETURNING user_id, job_type, entity_name
	`, jobID, workerID, status, c.Error, meta).Scan(&userID, &jobType, &entityName)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	}
	if err != nil {
		return fmt.Errorf("complete lease job: %w", err)
	}
	if c.Cancelled || (!c.Failed && c.Notify.SuppressSuccessNotification) || (c.Failed && c.Notify.SuppressFailureNotification) {
		return nil
	}
	db.notifyJobCompletion(ctx, userID, jobType, entityName, c.Failed)
	return nil
}

// Transient failures of a lease job loop (listing, counting, storing
// progress) release the lease for a backoff instead of failing the job;
// after leaseJobMaxRetries consecutive ones the job fails.
const leaseJobMaxRetries = 5

// leaseJobBackoff is the wait before the n-th retry (n >= 1):
// 1, 2, 4, 8, 16 minutes.
func leaseJobBackoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	return time.Minute << min(n-1, 4)
}

// LeaseJobLoopError maps an error of a lease job loop: a lost lease and an
// ended ctx are returned as they are. A transient database error
// (IsTransientDBError) releases the lease with the stored cursor intact
// and a backoff before the next claim, until the retry budget is spent
// (*retries counts the consecutive transient failures); then, and for any
// other error, the job fails with notify as its notification options. It
// returns nil once the job is released or failed.
func (db *DB) LeaseJobLoopError(ctx context.Context, job *LeaseJob, workerID string, retries *int, err error, notify CompleteJobOptions) error {
	if errors.Is(err, ErrLeaseLost) {
		return ErrLeaseLost
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	bg := context.WithoutCancel(ctx)
	msg := err.Error()
	if IsTransientDBError(err) {
		n := *retries + 1
		if n <= leaseJobMaxRetries {
			backoff := leaseJobBackoff(n)
			slog.Warn("lease job: transient failure, retrying later",
				"job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "attempt", n, "backoff", backoff, "error", err)
			if rerr := db.RetryLeaseJobLater(bg, job.ID, workerID, n, backoff); rerr != nil {
				return rerr
			}
			*retries = n
			return nil
		}
		msg = fmt.Sprintf("giving up after %d transient failures: %v", leaseJobMaxRetries, err)
	}
	slog.Error("lease job failed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "error", msg)
	if cerr := db.CompleteLeaseJob(bg, job.ID, workerID, LeaseJobCompletion{Failed: true, Error: msg, Notify: notify}); cerr != nil {
		return cerr
	}
	return nil
}

// ClaimUserLeaseJob is ClaimLeaseJob limited to the jobs of one user (a
// targeted run of that user's job; tests use it so they never claim jobs
// of other users in a shared database).
func (db *DB) ClaimUserLeaseJob(ctx context.Context, workerID, userID string, types []string, ttl time.Duration) (*LeaseJob, error) {
	if userID == "" {
		return nil, errors.New("claim user lease job: empty user id")
	}
	return db.claimLeaseJob(ctx, workerID, types, ttl, userID)
}

// Answers of RequestLeaseJobCancel.
const (
	// LeaseJobCancelled: the job had no live lease and is cancelled.
	LeaseJobCancelled = "cancelled"
	// LeaseJobCancelling: a worker holds the job; it ends the job as
	// cancelled before its next step.
	LeaseJobCancelling = "cancelling"
)

// leaseJobIdle is true for a running lease job no worker holds right now:
// never claimed, released (also for a retry backoff) or with an expired
// lease.
const leaseJobIdle = `(locked_by IS NULL OR lease_until IS NULL OR lease_until < NOW())`

// RequestLeaseJobCancel asks to cancel userID's running lease job jobID of
// jobType in one statement. A job no worker holds (leaseJobIdle) is
// cancelled at once (status and error 'cancelled', lease cleared) and the
// answer is LeaseJobCancelled. A job a worker holds gets
// run_params.cancel_requested and the answer is LeaseJobCancelling: the
// worker sees the request before its next step and ends the job itself
// with its final counts (run_params, unlike metadata, is not replaced
// while the job runs). The answer is "" when the user has no running job
// of that type and id; the caller tells "not found" from "not running"
// with a plain read.
func (db *DB) RequestLeaseJobCancel(ctx context.Context, userID, jobType, jobID string) (string, error) {
	if _, err := uuid.Parse(jobID); err != nil {
		return "", nil
	}
	if _, err := uuid.Parse(userID); err != nil {
		return "", nil
	}
	var status string
	err := db.Pool.QueryRow(ctx, `
		UPDATE background_jobs
		SET status      = CASE WHEN `+leaseJobIdle+` THEN 'cancelled' ELSE status END,
		    error       = CASE WHEN `+leaseJobIdle+` THEN 'cancelled' ELSE error END,
		    finished_at = CASE WHEN `+leaseJobIdle+` THEN NOW() ELSE finished_at END,
		    run_params  = CASE WHEN `+leaseJobIdle+` THEN run_params
		                       ELSE COALESCE(run_params, '{}'::jsonb) || '{"cancel_requested": true}'::jsonb END,
		    locked_by   = CASE WHEN `+leaseJobIdle+` THEN NULL ELSE locked_by END,
		    lease_until = CASE WHEN `+leaseJobIdle+` THEN NULL ELSE lease_until END,
		    updated_at  = NOW()
		WHERE id = $1::uuid
		  AND user_id = $2
		  AND job_type = $3
		  AND status = 'running'
		  AND run_params IS NOT NULL
		RETURNING status
	`, jobID, userID, jobType).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("request lease job cancel: %w", err)
	}
	if status == "cancelled" {
		return LeaseJobCancelled, nil
	}
	return LeaseJobCancelling, nil
}

// leaseJobCancelRequested reads workerID's job once (by primary key) before
// a step: ErrLeaseLost when the job is no longer running or another worker
// holds it, else whether the user asked to cancel it.
func (db *DB) leaseJobCancelRequested(ctx context.Context, jobID, workerID string) (bool, error) {
	var status string
	var lockedBy *string
	var cancel bool
	err := db.Pool.QueryRow(ctx, `
		SELECT status, locked_by, COALESCE(run_params ? 'cancel_requested', false)
		FROM background_jobs WHERE id = $1`, jobID).Scan(&status, &lockedBy, &cancel)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLeaseLost
	}
	if err != nil {
		return false, fmt.Errorf("read lease job: %w", err)
	}
	if status != "running" || lockedBy == nil || *lockedBy != workerID {
		return false, ErrLeaseLost
	}
	return cancel, nil
}
