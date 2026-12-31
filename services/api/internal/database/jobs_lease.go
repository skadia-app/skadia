package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// Lease jobs are background_jobs rows that any API process may run and
// resume. A lease job carries run_params (never NULL for a lease job), a
// cursor (cursor_activity_id, the last processed activity in id order) and
// a lease (locked_by, lease_until). A process claims a job whose lease is
// absent or expired, renews the lease with every step and loses the job
// when another process claims it after the lease expired. A running lease
// job may belong to another live process, so the scheduled-jobs engine
// leaves it alone: the stamp trigger keeps its worker_id NULL, and the
// reaper, takeover, self-fencing, shutdown marking, admin cancel, the resume
// age limit and the one-time cleanup in migration 000426 skip it.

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
	// Phase is the job's phase ("" when unset).
	Phase string
	// Claims counts the claims since the job last made progress or a worker
	// gave it back cleanly, this claim included (see Crashed).
	Claims int
	// Item is the item the previous worker was processing when it stopped
	// without giving the job back ("" when none).
	Item string
}

// LeaseJobMaxCrashes is the number of consecutive runs of a lease job that
// may end with their process (no progress, no clean give-back) before the
// next worker skips the item they were processing.
const LeaseJobMaxCrashes = 3

// Crashed reports whether the workers of the job died LeaseJobMaxCrashes
// times in a row without progress. The worker then skips Item (counting
// it as failed) or, when Item is empty, fails the job.
func (j *LeaseJob) Crashed() bool {
	return j.Claims > LeaseJobMaxCrashes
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
	return db.insertLeaseJob(ctx, userID, jobType, phase, params, false)
}

func (db *DB) insertLeaseJob(ctx context.Context, userID, jobType, phase string, params []byte, requireAccount bool) (string, bool, error) {
	if len(params) == 0 {
		params = []byte("{}")
	}
	id := uuid.New().String()
	// A sweep can race account removal. DeleteUserData takes FOR UPDATE
	// before deleting jobs. System jobs have no account to lock.
	guard := ""
	if requireAccount {
		guard = ` WHERE EXISTS (SELECT FROM users WHERE id=$2::text::uuid AND purge_started_at IS NULL FOR KEY SHARE)`
	}
	// Predicate matches idx_bg_jobs_one_running (migration 000358_lift_review_state.up.sql).
	tag, err := db.Pool.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, status, phase, run_params, updated_at)
		SELECT $1, $2, $3, 'running', NULLIF($5, ''), $4::jsonb, NOW()`+guard+`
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

// UserLeaseJobParams are the run_params of the lease jobs that work through
// everything pending for one user.
type UserLeaseJobParams struct {
	// UserID must equal the job's user.
	UserID string `json:"user_id"`
}

// insertUserLeaseJob starts a queued job with UserLeaseJobParams. It returns
// started=false when a job is running or the account is gone or being purged.
func (db *DB) insertUserLeaseJob(ctx context.Context, userID, jobType string) (string, bool, error) {
	params, err := json.Marshal(UserLeaseJobParams{UserID: userID})
	if err != nil {
		return "", false, err
	}
	id, started, err := db.insertLeaseJob(ctx, userID, jobType, "", params, true)
	if err != nil {
		return "", false, fmt.Errorf("insert %s job: %w", jobType, err)
	}
	return id, started, nil
}

// ClaimLeaseJob claims the running lease job of one of the given types that
// has waited longest (since its insert or since a worker last yielded it)
// whose lease is absent or expired, leases it to workerID for ttl and
// counts the claim. It returns (nil, nil) when there is none. A job whose
// lease is still valid is never returned, so two workers never hold the
// same job.
func (db *DB) ClaimLeaseJob(ctx context.Context, workerID string, types []string, ttl time.Duration) (*LeaseJob, error) {
	return db.claimLeaseJob(ctx, workerID, types, ttl, nil)
}

// claimLeaseJob is ClaimLeaseJob limited to the jobs of userIDs when it is
// not nil. The limit exists for tests, which must not claim jobs of other
// users left in a shared database.
func (db *DB) claimLeaseJob(ctx context.Context, workerID string, types []string, ttl time.Duration, userIDs []string) (*LeaseJob, error) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	if workerID == "" {
		return nil, errors.New("claim lease job: empty worker id")
	}
	if len(types) == 0 {
		return nil, nil
	}
	var j LeaseJob
	var cursor *string
	// The predicate and order match background_jobs_lease_claim
	// (migration 000424_background_jobs_lease_claims.up.sql).
	err := db.Pool.QueryRow(ctx, `
		WITH picked AS (
			SELECT id
			FROM background_jobs
			WHERE status = 'running'
			  AND run_params IS NOT NULL
			  AND job_type = ANY($1::text[])
			  AND (lease_until IS NULL OR lease_until < NOW())
			  AND ($4::text[] IS NULL OR user_id::text = ANY($4::text[]))
			ORDER BY COALESCE(lease_queued_at, started_at), id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE background_jobs b
		SET locked_by = $2,
		    lease_until = NOW() + $3::interval,
		    lease_claims = b.lease_claims + 1,
		    updated_at = NOW()
		FROM picked
		WHERE b.id = picked.id
		RETURNING b.id::text, b.user_id, b.job_type, b.cursor_activity_id::text,
		          b.progress_current, b.progress_total, b.run_params,
		          COALESCE(b.metadata, '{}'::jsonb), b.started_at, b.locked_by, b.lease_until,
		          COALESCE(b.phase, ''), b.lease_claims, COALESCE(b.lease_item, '')
	`, types, workerID, leaseTTL(ttl), userIDs).Scan(
		&j.ID, &j.UserID, &j.JobType, &cursor,
		&j.ProgressCurrent, &j.ProgressTotal, &j.Params,
		&j.Metadata, &j.StartedAt, &j.LockedBy, &j.LeaseUntil,
		&j.Phase, &j.Claims, &j.Item)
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
// resets the consecutive transient-failure count (LeaseJobRetries). It
// clears the item in progress.
func (db *DB) AdvanceLeaseJobMetadata(ctx context.Context, jobID, workerID string, cursor string, progress int64, metadata []byte, ttl time.Duration) error {
	_, err := db.storeLease(ctx, jobID, workerID, LeaseState{Cursor: cursor, Progress: progress, Metadata: metadata}, false, "", ttl)
	return err
}

// LeaseState is the progress a worker stores in its job row.
type LeaseState struct {
	// Cursor is the last processed activity id ("" before the first).
	Cursor   string
	Progress int64
	// Metadata replaces the job's metadata (nil keeps it).
	Metadata []byte
}

// storeLease stores st in workerID's job, renews its lease for ttl, keeps
// the item in progress (keepItem) or replaces it with item ("" clears it),
// and returns whether the user asked to cancel the job. A moved cursor or progress resets the claim count
// (lease_claims), and every store resets the transient-failure count. It
// returns ErrLeaseLost when workerID no longer holds the job or the job is
// no longer running.
func (db *DB) storeLease(ctx context.Context, jobID, workerID string, st LeaseState, keepItem bool, item string, ttl time.Duration) (cancel bool, err error) {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	var meta *string
	if st.Metadata != nil {
		meta = new(string(st.Metadata))
	}
	err = db.Pool.QueryRow(ctx, `
		UPDATE background_jobs
		SET lease_claims = CASE
		        WHEN progress_current <> $4 OR cursor_activity_id IS DISTINCT FROM NULLIF($3, '')::uuid THEN 0
		        ELSE lease_claims END,
		    cursor_activity_id = NULLIF($3, '')::uuid,
		    progress_current = $4,
		    metadata = COALESCE($5::jsonb, metadata) - '`+leaseRetriesKey+`',
		    lease_item = CASE WHEN $7 THEN lease_item ELSE NULLIF($8, '') END,
		    lease_until = NOW() + $6::interval,
		    updated_at = NOW()
		WHERE id = $1
		  AND locked_by = $2
		  AND status = 'running'
		RETURNING COALESCE(run_params ? 'cancel_requested', false)
	`, jobID, workerID, st.Cursor, st.Progress, meta, leaseTTL(ttl), keepItem, item).Scan(&cancel)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrLeaseLost
	}
	if err != nil {
		return false, fmt.Errorf("advance lease job: %w", err)
	}
	return cancel, nil
}

// YieldLeaseJob stores st in workerID's job and gives the job back without
// finishing it: the lease is cleared and the job joins the end of the claim
// order (lease_queued_at), so jobs that waited longer are claimed first.
// A short job that ends a bounded run with work left yields. It returns
// ErrLeaseLost when workerID no longer holds the job.
func (db *DB) YieldLeaseJob(ctx context.Context, jobID, workerID string, st LeaseState) error {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	var meta *string
	if st.Metadata != nil {
		meta = new(string(st.Metadata))
	}
	tag, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET cursor_activity_id = NULLIF($3, '')::uuid,
		    progress_current = $4,
		    metadata = COALESCE($5::jsonb, metadata) - '`+leaseRetriesKey+`',
		    locked_by = NULL,
		    lease_until = NULL,
		    lease_claims = 0,
		    lease_item = NULL,
		    lease_queued_at = NOW(),
		    updated_at = NOW()
		WHERE id = $1
		  AND locked_by = $2
		  AND status = 'running'
	`, jobID, workerID, st.Cursor, st.Progress, meta)
	if err != nil {
		return fmt.Errorf("yield lease job: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrLeaseLost
	}
	return nil
}

// SetLeaseJobTotal stores progress_total of workerID's job; ErrLeaseLost
// when workerID no longer holds it.
func (db *DB) SetLeaseJobTotal(ctx context.Context, jobID, workerID string, total int64) error {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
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
// a graceful shutdown), so another process can claim it at once. A clean
// give-back: the claim count and the item in progress are reset.
func (db *DB) ReleaseLeaseJob(ctx context.Context, jobID, workerID string) error {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	_, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET locked_by = NULL, lease_until = NULL, lease_claims = 0, lease_item = NULL, updated_at = NOW()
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
// the not-before time). It is a clean give-back: the claim count and the
// item in progress are reset. It returns ErrLeaseLost when workerID no
// longer holds the job.
func (db *DB) RetryLeaseJobLater(ctx context.Context, jobID, workerID string, retries int, backoff time.Duration) error {
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
	tag, err := db.Pool.Exec(ctx, `
		UPDATE background_jobs
		SET locked_by = NULL,
		    lease_until = NOW() + $4::interval,
		    lease_claims = 0,
		    lease_item = NULL,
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

// IsDeadlock reports whether the database ended a transaction because it and
// another one waited for each other. Repeating it helps.
func IsDeadlock(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "40P01"
}

// IsTransientDBError reports whether err is a database failure that may
// pass on its own: a connection or network failure, a timeout or query
// cancellation on the server side, a lock not granted in time, a
// serialization failure or deadlock, insufficient resources, or a server
// shutting down. Errors in the data or
// the statement (and every other SQLSTATE class) are not transient.
func IsTransientDBError(err error) bool {
	if err == nil || dbaccount.Refused(err) || errors.Is(err, pgx.ErrNoRows) {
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
		return pgErr.Code == "55P03" // lock_not_available
	}
	if errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err) || pgconn.SafeToRetry(err) {
		return true
	}
	// The driver reports a connection cut off within a message this way.
	if _, ok := errors.AsType[net.Error](err); ok || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var connErr *pgconn.ConnectError
	return errors.As(err, &connErr)
}

// LeaseJobCompletion describes how a lease job ends.
type LeaseJobCompletion struct {
	// IfParams makes a whole-account job yield for another pass if an
	// edit replaced its parameters since the claim. Nil finishes unconditionally.
	IfParams []byte
	Failed   bool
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
	ctx = dbaccount.System(ctx, dbaccount.Jobs)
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
		    metadata = COALESCE($5::jsonb, metadata) - '`+leaseRetriesKey+`',
		    lease_until = NULL,
		    updated_at = NOW()
		WHERE id = $1
		  AND locked_by = $2
		  AND status = 'running'
		  AND ($6::jsonb IS NULL OR run_params = $6)
		RETURNING user_id, job_type, entity_name
	`, jobID, workerID, status, publicerr.Text(errors.New(c.Error)), meta, c.IfParams).Scan(&userID, &jobType, &entityName)
	if errors.Is(err, pgx.ErrNoRows) && c.IfParams != nil {
		// Yield also checks ownership, so an actual lease loss stays visible.
		return db.YieldLeaseJob(ctx, jobID, workerID, LeaseState{})
	}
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
	logger := slog.Default()
	var prefix string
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
		logger = logger.With("gave_up_after_retries", leaseJobMaxRetries)
		prefix = fmt.Sprintf("giving up after %d transient failures: ", leaseJobMaxRetries)
	}
	msg := prefix + publicerr.Text(err)
	logger.Error("lease job failed", "job_id", job.ID, "job_type", job.JobType, "user_id", job.UserID, "error", err)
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
	return db.claimLeaseJob(ctx, workerID, types, ttl, []string{userID})
}

// ClaimUsersLeaseJob is ClaimLeaseJob limited to the jobs of the given
// users, in the same fair order (tests use it to schedule several users'
// jobs without claiming jobs of other users in a shared database).
func (db *DB) ClaimUsersLeaseJob(ctx context.Context, workerID string, userIDs []string, types []string, ttl time.Duration) (*LeaseJob, error) {
	if len(userIDs) == 0 {
		return nil, errors.New("claim users lease job: no user ids")
	}
	return db.claimLeaseJob(ctx, workerID, types, ttl, userIDs)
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
