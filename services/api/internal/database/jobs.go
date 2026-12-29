package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// BackgroundJob represents a running or completed background job.
type BackgroundJob struct {
	ID              string         `json:"id"`
	UserID          string         `json:"user_id"`
	JobType         string         `json:"job_type"`
	EntityID        *string        `json:"entity_id,omitempty"`
	EntityName      *string        `json:"entity_name,omitempty"`
	Status          string         `json:"status"`
	Phase           *string        `json:"phase,omitempty"` // "download" | "import" | "index" | "optimize" | "topology" | "enrichment" | "splitting"
	ProgressCurrent int64          `json:"progress_current"`
	ProgressTotal   int64          `json:"progress_total"`
	StartedAt       time.Time      `json:"started_at"`
	FinishedAt      *time.Time     `json:"finished_at,omitempty"`
	Error           *string        `json:"error,omitempty"`
	MessageCode     string         `json:"message_code,omitempty"`
	StatusCode      string         `json:"status_code,omitempty"`
	EntityKey       string         `json:"entity_key,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
	// TaskKey is set on rows written by the scheduler (runs of a task).
	TaskKey *string `json:"task_key,omitempty"`
	// Cancellable tells clients that the job honours a cancel request.
	Cancellable bool   `json:"cancellable"`
	Metadata    []byte `json:"-"`
	// RunParams are a lease job's run_params (nil for other jobs). Read
	// only by GetBackgroundJobByType; never serialised, because they can
	// hold long id lists.
	RunParams []byte `json:"-"`
}

type backgroundJobI18nMetadata struct {
	MessageCode string         `json:"message_code"`
	StatusCode  string         `json:"status_code"`
	EntityKey   string         `json:"entity_key"`
	Params      map[string]any `json:"params"`
}

func applyBackgroundJobI18nMetadata(job *BackgroundJob) {
	if job == nil || len(job.Metadata) == 0 {
		return
	}
	var meta backgroundJobI18nMetadata
	if err := json.Unmarshal(job.Metadata, &meta); err != nil {
		return
	}
	job.MessageCode = meta.MessageCode
	job.StatusCode = meta.StatusCode
	job.EntityKey = meta.EntityKey
	job.Params = meta.Params
}

// InsertBackgroundJob writes a new job row and returns the generated ID.
func (db *DB) InsertBackgroundJob(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (string, error) {
	id := uuid.New().String()
	return id, db.InsertBackgroundJobWithID(ctx, id, userID, jobType, entityID, entityName, total)
}

func (db *DB) InsertBackgroundJobTx(ctx context.Context, tx pgx.Tx, userID, jobType string, entityID, entityName *string, total int64) (string, error) {
	id := uuid.New().String()
	return id, db.insertBackgroundJobOn(ctx, tx, id, userID, jobType, entityID, entityName, total)
}

func (db *DB) InsertBackgroundJobWithID(ctx context.Context, id, userID, jobType string, entityID, entityName *string, total int64) error {
	return db.insertBackgroundJobOn(ctx, db.Pool, id, userID, jobType, entityID, entityName, total)
}

func (db *DB) insertBackgroundJobOn(ctx context.Context, q Querier, id, userID, jobType string, entityID, entityName *string, total int64) error {
	_, err := q.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, entity_id, entity_name, status, progress_total)
		VALUES ($1, $2, $3, $4, $5, 'running', $6)
	`, id, userID, jobType, entityID, entityName, total)
	return err
}

// InsertBackgroundJobGuarded inserts a new running job only if no job of the same
// type is already running FOR THE SAME USER. The guard is per-user (not global)
// since migration 000285 scoped idx_bg_jobs_one_running to (user_id, job_type)
// WHERE status='running' (updated in migration 000358_lift_review_state to
// exclude job_type = 'lift_recompute'). The ON CONFLICT predicate below must
// stay aligned with idx_bg_jobs_one_running in 000358_lift_review_state.up.sql;
// using DO NOTHING avoids PostgreSQL unique_violation log spam when callers
// poll while a job is already running.
// Returns ("", false, nil) when a job is already running for this user.
// Returns (jobID, true, nil) when the job was successfully inserted.
func (db *DB) InsertBackgroundJobGuarded(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (string, bool, error) {
	return insertBackgroundJobGuarded(ctx, db.Pool, userID, jobType, entityID, entityName, total)
}

func insertBackgroundJobGuarded(ctx context.Context, q Querier, userID, jobType string, entityID, entityName *string, total int64) (string, bool, error) {
	id := uuid.New().String()
	// Predicate matches idx_bg_jobs_one_running (migration 000358_lift_review_state.up.sql).
	tag, err := q.Exec(ctx, `
		INSERT INTO background_jobs (id, user_id, job_type, entity_id, entity_name, status, progress_total)
		VALUES ($1, $2, $3, $4, $5, 'running', $6)
		ON CONFLICT (user_id, job_type) WHERE status = 'running' AND job_type <> 'lift_recompute' DO NOTHING
	`, id, userID, jobType, entityID, entityName, total)
	if err != nil {
		// Fallback for unique indexes with a different predicate (e.g. lift_recompute).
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

// InsertCompressionJob serializes admission across administrators and API
// instances. Only the admission transaction needs the advisory lock. The
// running job remains the guard until the worker finishes.
func (db *DB) InsertCompressionJob(ctx context.Context, adminID string) (string, bool, error) {
	id := uuid.NewString()
	var created bool
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('skadia:compression_toggle',0))`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
   INSERT INTO background_jobs (id, user_id, job_type, status, progress_total)
   SELECT $1, $2, 'compression_toggle', 'running', 0
   WHERE NOT EXISTS (SELECT 1 FROM background_jobs WHERE job_type='compression_toggle' AND status='running')
   ON CONFLICT DO NOTHING`, id, adminID)
		created = tag.RowsAffected() == 1
		return err
	})
	if err != nil || !created {
		return "", false, err
	}
	return id, true, nil
}

// UpdateBackgroundJobPhase sets the current phase of a job.
func (db *DB) UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET phase = $1 WHERE id = $2`,
		phase, jobID,
	)
	return err
}

// StartBackgroundJobPhase sets the phase and starts its progress at 0 of total
// in one step, so a reader never sees the new phase with the old progress.
func (db *DB) StartBackgroundJobPhase(ctx context.Context, jobID, phase string, total int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET phase = $2, progress_current = 0, progress_total = $3 WHERE id = $1`,
		jobID, phase, total,
	)
	return err
}

// A recalc callback keeps the account lock on this connection. Switch
// only for the job write and restore the account before the next activity.
func (db *DB) execJobProgress(ctx context.Context, query string, args ...any) error {
	session := db.bestEffortExecutor(ctx)
	if session == db.Pool || !db.Accounts.Enabled() {
		_, err := session.Exec(ctx, query, args...)
		return err
	}
	return pgx.BeginFunc(ctx, session, func(tx pgx.Tx) error {
		return dbaccount.InSystem(ctx, tx, dbaccount.Jobs, func(control context.Context) error {
			_, err := tx.Exec(control, query, args...)
			return err
		})
	})
}

// UpdateBackgroundJobProgress updates the progress counter for a job.
func (db *DB) UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error {
	return db.execJobProgress(ctx,
		`UPDATE background_jobs SET progress_current = $1 WHERE id = $2`,
		current, jobID,
	)
}

// UpdateBackgroundJobTotal updates the progress_total for a running job.
func (db *DB) UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error {
	return db.execJobProgress(ctx,
		`UPDATE background_jobs SET progress_total = $1 WHERE id = $2`,
		total, jobID,
	)
}

func (db *DB) UpdateBackgroundJobMetadata(ctx context.Context, jobID string, metadata []byte) error {
	return db.execJobProgress(ctx,
		`UPDATE background_jobs SET metadata = $1, updated_at = NOW() WHERE id = $2`,
		metadata, jobID,
	)
}

// UpdateRunningBackgroundJobMetadata updates metadata only while the job is
// still in 'running' state. Returns (false, nil) if the job was already
// transitioned to 'failed' or 'completed' (e.g. by a peer restart).
func (db *DB) UpdateRunningBackgroundJobMetadata(ctx context.Context, jobID string, metadata []byte) (bool, error) {
	tag, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = $1, updated_at = NOW() WHERE id = $2 AND status = 'running'`,
		metadata, jobID,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ErrBackgroundJobNotTransitioned is returned when a required background_jobs
// state transition affected zero rows (for example, the job does not exist,
// does not match the expected owner/type, or already reached a terminal state).
var ErrBackgroundJobNotTransitioned = errors.New("background job not transitioned")

// CompleteJobOptions controls notification emission when completing a background job.
type CompleteJobOptions struct {
	SuppressSuccessNotification bool
	SuppressFailureNotification bool
}

// CompleteBackgroundJob sets status to 'completed' or 'failed' and records finished_at.
// It only transitions jobs still in 'running' or 'pending' state so a concurrent
// cancellation cannot be overwritten back to 'completed' and duplicate completion
// notifications are not emitted. It also creates a best-effort notification.
func (db *DB) CompleteBackgroundJob(ctx context.Context, jobID string, failed bool, errorText string) error {
	return db.CompleteBackgroundJobWithOptions(ctx, jobID, failed, errorText, CompleteJobOptions{})
}

// ClaimOwnedBackgroundJobForRun atomically claims a queued background job
// owned by userID of jobType for execution by transitioning it to 'running'
// and updating started_at and updated_at. It returns (true, nil) when this
// caller acquired the claim, or (false, nil) when no matching queued job
// exists (for example, it is already running, terminal, owned by another user,
// or a scheduler task).
func (db *DB) ClaimOwnedBackgroundJobForRun(
	ctx context.Context,
	jobID, userID, jobType string,
) (bool, error) {
	tag, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = 'running',
		     started_at = NOW(),
		     updated_at = NOW()
		 WHERE id = $1::uuid
		   AND user_id = $2
		   AND job_type = $3
		   AND status = 'queued'
		   AND task_key IS NULL`,
		jobID, userID, jobType,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// CompleteOwnedBackgroundJobWithMetadata atomically persists metadata and
// transitions a running or pending job owned by userID of jobType to
// 'completed' or 'failed', setting finished_at and updated_at.
//
// Unlike CompleteBackgroundJob, it returns ErrBackgroundJobNotTransitioned when
// zero rows were updated so callers publishing external artifacts can abort and
// clean up instead of leaving an artifact attached to a nonterminal or foreign
// job. On transition it emits the same best-effort completion notification as
// CompleteBackgroundJobWithOptions.
func (db *DB) CompleteOwnedBackgroundJobWithMetadata(
	ctx context.Context,
	jobID, userID, jobType string,
	failed bool,
	errorText string,
	metadata []byte,
	opts CompleteJobOptions,
) error {
	errorText = publicerr.Text(errors.New(errorText))
	status := "completed"
	if failed {
		status = "failed"
	}
	if len(metadata) == 0 {
		metadata = []byte("{}")
	}
	var entityName *string
	err := db.Pool.QueryRow(ctx,
		`UPDATE background_jobs
		 SET status = $4,
		     error = NULLIF($5, ''),
		     metadata = $6::jsonb,
		     finished_at = NOW(),
		     updated_at = NOW()
		 WHERE id = $1::uuid
		   AND user_id = $2
		   AND job_type = $3
		   AND status IN ('running', 'pending')
		   AND task_key IS NULL
		 RETURNING entity_name`,
		jobID, userID, jobType, status, errorText, string(metadata),
	).Scan(&entityName)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: job %s (%s)", ErrBackgroundJobNotTransitioned, jobID, jobType)
	}
	if err != nil {
		return err
	}
	if (!failed && opts.SuppressSuccessNotification) || (failed && opts.SuppressFailureNotification) {
		return nil
	}
	if failed && jobStopNotNotified(errorText) {
		return nil
	}
	if userID == SystemJobUserID {
		if failed {
			if err := NotifyAdminsOfSystemJobFailure(ctx, db.Pool, jobType, entityName, errorText); err != nil {
				slog.Warn("notify admins of system job failure", "job_id", jobID, "job_type", jobType, "error", err)
			}
		}
		return nil
	}
	db.notifyJobCompletion(ctx, userID, jobType, entityName, failed)
	return nil
}

// GetBackgroundJobByType loads a single background job by ID, scoped to
// (userID, jobType), including its run_params. Returns (nil, nil) when no
// matching job exists.
func (db *DB) GetBackgroundJobByType(ctx context.Context, userID, jobType, jobID string) (*BackgroundJob, error) {
	var j BackgroundJob
	err := db.Pool.QueryRow(ctx, `
		SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
		       progress_current, progress_total, started_at, finished_at, error,
		       COALESCE(metadata, '{}'::jsonb), run_params
		FROM background_jobs
		WHERE id = $1 AND user_id = $2 AND job_type = $3
	`, jobID, userID, jobType).Scan(
		&j.ID, &j.UserID, &j.JobType, &j.EntityID, &j.EntityName,
		&j.Status, &j.Phase, &j.ProgressCurrent, &j.ProgressTotal,
		&j.StartedAt, &j.FinishedAt, &j.Error, &j.Metadata, &j.RunParams,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	applyBackgroundJobI18nMetadata(&j)
	return &j, nil
}

// GetLatestBackgroundJobByType returns the most recently started background job
// for (userID, jobType), or (nil, nil) when none exists.
func (db *DB) GetLatestBackgroundJobByType(ctx context.Context, userID, jobType string) (*BackgroundJob, error) {
	var j BackgroundJob
	err := db.Pool.QueryRow(ctx, `
		SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
		       progress_current, progress_total, started_at, finished_at, error,
		       COALESCE(metadata, '{}'::jsonb)
		FROM background_jobs
		WHERE user_id = $1 AND job_type = $2
		ORDER BY started_at DESC, id DESC
		LIMIT 1
	`, userID, jobType).Scan(
		&j.ID, &j.UserID, &j.JobType, &j.EntityID, &j.EntityName,
		&j.Status, &j.Phase, &j.ProgressCurrent, &j.ProgressTotal,
		&j.StartedAt, &j.FinishedAt, &j.Error, &j.Metadata,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	applyBackgroundJobI18nMetadata(&j)
	return &j, nil
}

// GetRunningBackgroundJobID returns the ID of the currently running job for
// (userID, jobType), or ("", nil) when no job is running.
func (db *DB) GetRunningBackgroundJobID(ctx context.Context, userID, jobType string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx, `
		SELECT id
		FROM background_jobs
		WHERE user_id = $1 AND job_type = $2 AND status = 'running'
		ORDER BY started_at DESC
		LIMIT 1
	`, userID, jobType).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// CompleteBackgroundJobWithOptions transitions a running or pending job to
// 'completed' or 'failed' and optionally emits a completion/failure notification.
// Runs of the scheduler (task_key set) are left alone: only the scheduler
// ends them, together with their schedule.
func (db *DB) CompleteBackgroundJobWithOptions(ctx context.Context, jobID string, failed bool, errorText string, opts CompleteJobOptions) error {
	errorText = publicerr.Text(errors.New(errorText))
	status := "completed"
	if failed {
		status = "failed"
	}
	tag, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = $1, finished_at = NOW(), error = NULLIF($3, '')
		 WHERE id = $2 AND status IN ('running', 'pending') AND task_key IS NULL`,
		status, jobID, errorText,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if (!failed && opts.SuppressSuccessNotification) || (failed && opts.SuppressFailureNotification) {
		return nil
	}
	// A job an admin cancelled or an orderly shutdown stopped did not fail
	// on its own: nobody is notified.
	if failed && jobStopNotNotified(errorText) {
		return nil
	}

	// Create completion notification
	var userID, jobType string
	var entityName *string
	if err := db.Pool.QueryRow(ctx,
		`SELECT user_id, job_type, entity_name FROM background_jobs WHERE id = $1`, jobID,
	).Scan(&userID, &jobType, &entityName); err != nil {
		return nil // Job completion itself succeeded, notification is best-effort
	}

	// System jobs belong to no user: failures go to the admins, successes
	// notify nobody.
	if userID == SystemJobUserID {
		if failed {
			if err := NotifyAdminsOfSystemJobFailure(ctx, db.Pool, jobType, entityName, errorText); err != nil {
				slog.Warn("notify admins of system job failure", "job_id", jobID, "job_type", jobType, "error", err)
			}
		}
		return nil
	}

	db.notifyJobCompletion(ctx, userID, jobType, entityName, failed)
	return nil
}

// notifyJobCompletion stores the best-effort in-app notification for a
// finished job. System jobs belong to no user: their successes notify
// nobody (a failure needs its error text and is handled by the caller).
func (db *DB) notifyJobCompletion(ctx context.Context, userID, jobType string, entityName *string, failed bool) {
	if userID == SystemJobUserID {
		return
	}
	// Best-effort: a failed insert does not fail the job.
	_ = NotifyJobOwner(ctx, db.Pool, userID, jobType, entityName, failed)
}

// NotifyJobOwner inserts the completion notification (job / job_error) for the
// user who owns a finished job. q may be a transaction, so a caller can
// notify inside its completion transaction.
func NotifyJobOwner(ctx context.Context, q Querier, userID, jobType string, entityName *string, failed bool) error {
	title := jobCompletionTitle(jobType, entityName, failed)
	payload, err := jobCompletionNotificationData(jobType, entityName, failed)
	if err != nil {
		return fmt.Errorf("marshal notification data: %w", err)
	}
	category := "job"
	if failed {
		category = "job_error"
	}
	if _, err := q.Exec(ctx,
		"INSERT INTO notifications (user_id, category, title, body, data) VALUES ($1, $2, $3, '', $4)",
		userID, category, title, payload,
	); err != nil {
		return fmt.Errorf("insert job notification: %w", err)
	}
	return nil
}

// jobCompletionTitle returns the legacy stored title for clients that do not
// render structured notification data. Job-specific labels are resolved from
// the job_type carried in jobCompletionNotificationData.
func jobCompletionTitle(_ string, entityName *string, failed bool) string {
	label := "Hintergrundjob"
	if entityName != nil && *entityName != "" {
		label += " - " + *entityName
	}
	if failed {
		return label + " fehlgeschlagen"
	}
	return label + " abgeschlossen"
}

// jobStopNotNotified reports whether a job's error text names a stop that
// notifies nobody: an admin's cancellation or an orderly shutdown.
func jobStopNotNotified(errText string) bool {
	return errText == "cancelled" || errText == "shutdown"
}

func jobCompletionNotificationData(jobType string, entityName *string, failed bool) ([]byte, error) {
	return completionNotificationData(jobType, entityName, failed, false)
}

// completionNotificationData builds the notification data. system marks the
// failure notification of an installation job sent to admins
// (params.system), so its deduplication does not match the admin's own
// jobs of the same type.
func completionNotificationData(jobType string, entityName *string, failed, system bool) ([]byte, error) {
	key := "notifications.jobs.completed"
	if failed {
		key = "notifications.jobs.failed"
	}
	params := map[string]any{"jobType": jobType}
	if system {
		params["system"] = true
	}
	if entityName != nil && *entityName != "" {
		params["entityName"] = *entityName
	}
	return json.Marshal(map[string]any{
		"key":    key,
		"params": params,
	})
}

// SystemJobFailureNotifyWindow is the period within which an admin gets at
// most one failure notification per system job type.
const SystemJobFailureNotifyWindow = 24 * time.Hour

// NotifyAdminsOfSystemJobFailure creates one job_error notification per
// active admin (users.is_admin AND deleted_at IS NULL) for a failed system
// job, skipping admins who already got one for the same job type within
// SystemJobFailureNotifyWindow. Nothing is sent for a job that was cancelled
// or stopped by an orderly shutdown (errMsg "cancelled" or "shutdown").
// q may be a transaction, so the scheduler can notify inside its completion
// transaction.
func NotifyAdminsOfSystemJobFailure(ctx context.Context, q Querier, jobType string, entityName *string, errMsg string) error {
	if jobStopNotNotified(errMsg) {
		return nil
	}
	rows, err := q.Query(ctx, `SELECT id::text FROM users WHERE is_admin AND deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return fmt.Errorf("list admins: %w", err)
	}
	adminIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list admins: %w", err)
	}
	if len(adminIDs) == 0 {
		return nil
	}
	title := jobCompletionTitle(jobType, entityName, true)
	payload, err := completionNotificationData(jobType, entityName, true, true)
	if err != nil {
		return fmt.Errorf("marshal notification data: %w", err)
	}
	// One transaction-scoped lock per job type serializes concurrent
	// notifications of the same type, so two failing jobs cannot both pass
	// the deduplication check.
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('skadia.notify.system_failure.' || $1))`, jobType); err != nil {
		return fmt.Errorf("lock notification dedup: %w", err)
	}
	for _, adminID := range adminIDs {
		recent, err := hasRecentSystemFailureNotification(ctx, q, adminID, jobType, SystemJobFailureNotifyWindow)
		if err != nil {
			return err
		}
		if recent {
			continue
		}
		if _, err := q.Exec(ctx,
			"INSERT INTO notifications (user_id, category, title, body, data) VALUES ($1, 'job_error', $2, '', $3)",
			adminID, title, payload,
		); err != nil {
			return fmt.Errorf("insert admin notification: %w", err)
		}
	}
	return nil
}

// hasRecentSystemFailureNotification reports whether the admin got a system
// failure notification for jobType within window; notifications about the
// admin's own jobs of that type do not count.
func hasRecentSystemFailureNotification(ctx context.Context, q Querier, adminID, jobType string, window time.Duration) (bool, error) {
	var exists bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM notifications
			WHERE user_id = $1
			  AND category = 'job_error'
			  AND data->'params'->>'jobType' = $2
			  AND (data->'params'->'system') = 'true'::jsonb
			  AND created_at > NOW() - ($3::double precision * INTERVAL '1 second')
		)`,
		adminID, jobType, window.Seconds(),
	).Scan(&exists)
	return exists, err
}

// HasRecentJobFailureNotification reports whether a job_error notification for
// the given user and jobType was already created within window.
func (db *DB) HasRecentJobFailureNotification(ctx context.Context, userID, jobType string, window time.Duration) (bool, error) {
	return hasRecentJobFailureNotification(ctx, db.Pool, userID, jobType, window)
}

func hasRecentJobFailureNotification(ctx context.Context, q Querier, userID, jobType string, window time.Duration) (bool, error) {
	if window <= 0 {
		return false, nil
	}
	var exists bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM notifications
			WHERE user_id = $1
			  AND category = 'job_error'
			  AND data->'params'->>'jobType' = $2
			  AND created_at > NOW() - ($3::double precision * INTERVAL '1 second')
		)`,
		userID, jobType, window.Seconds(),
	).Scan(&exists)
	return exists, err
}

// SystemJobUserID is the user_id of jobs that belong to the installation
// rather than to a user (scheduled system runs, OSM updates, cluster-wide
// recomputes). It is not a users.id.
const SystemJobUserID = "system"

// collapsedCompletionJobTypes are internal job types that complete often
// in the background: ListActiveBackgroundJobs lists only the most recent
// completion of each, within 30 seconds. A stream_recompute job completes
// whenever the user's derived recompute queue runs empty and the next
// changed activity starts a new one, so a value re-check over many
// activities completes one per few activities; value_transition likewise
// for bulk value changes, and counting_refresh for every change of what
// counts. workshop_takeover runs once per account and
// changed revision without the user asking for it. segment_effort_zones follows
// changed zones and GPS points.
var collapsedCompletionJobTypes = []string{"fusion_queue_compute", JobTypeStreamRecompute, JobTypeCountingRefresh, JobTypeValueTransition, JobTypeWorkshopTakeover, JobTypeSegmentEffortZones, JobTypePrivacyTracks, JobTypeSportChanges, JobTypeRecordingGroupSports}

// listedBackgroundJobsSQL selects the background jobs of the @owners that a
// job list may show: running ones and those that ended within their display
// window.
const listedBackgroundJobsSQL = `
	SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
	       progress_current, progress_total, started_at, finished_at, error,
	       COALESCE(metadata, '{}'::jsonb) AS metadata,
	       task_key, cancellable
	FROM background_jobs
	WHERE user_id = ANY(@owners::text[])
	  AND (task_key IS NULL
	       OR status = 'failed'
	       OR NOT (task_key = ANY(COALESCE(@hidden_tasks::text[], '{}'::text[]))))
	  AND (
	        status = 'running'
	        OR (status = 'failed'
	            AND finished_at > NOW() - INTERVAL '5 minutes'
	            AND NOT (job_type = 'fusion_queue_compute' AND COALESCE(error, '') IN ('cancelled', 'interrupted')))
	        OR (status = 'completed'
	            AND NOT (job_type = ANY(@collapsed_types::text[]))
	            AND finished_at > NOW() - INTERVAL '5 minutes')
	        OR (status = 'cancelled'
	            AND finished_at > NOW() - INTERVAL '5 minutes')
	        OR (status = 'completed'
	            AND job_type = ANY(@collapsed_types::text[])
	            AND finished_at > NOW() - INTERVAL '30 seconds')
	      )`

// backgroundJobOwners returns the owners of the background jobs these users
// see.
func backgroundJobOwners(userIDs []string, includeSystem bool) []string {
	if includeSystem {
		return append(slices.Clone(userIDs), SystemJobUserID)
	}
	return userIDs
}

// ListActiveBackgroundJobs returns running jobs first, followed by recently
// completed, failed or cancelled jobs for one user (a cancelled job stays
// listed like a completed one, so clients watching the list see it end).
// With includeSystem (admins) the installation's system jobs
// (user_id = 'system') are included. hiddenTaskKeys names the tasks whose
// runs stay out of the list unless they failed; the scheduler's catalogue
// owns that list. Completions of the internal job types in
// collapsedCompletionJobTypes (fusion queue cache refreshes, derived
// recomputes, value transitions) are capped to the single most recent
// completion per type within 30s so SSE clients still observe completion
// for query invalidation without flooding the Jobs popover;
// shutdown-cancelled and restart-interrupted
// fusion_queue_compute rows are omitted from the 5-minute failure display.
func (db *DB) ListActiveBackgroundJobs(ctx context.Context, userID string, includeSystem bool, hiddenTaskKeys []string) ([]BackgroundJob, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH ranked AS (
			SELECT listed.*,
			       ROW_NUMBER() OVER (
			           PARTITION BY job_type, status
			           ORDER BY finished_at DESC NULLS LAST, started_at DESC, id DESC
			       ) AS status_rank
			FROM (`+listedBackgroundJobsSQL+`) listed
		)
		SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
		       progress_current, progress_total, started_at, finished_at, error, metadata,
		       task_key, cancellable
		FROM ranked
		WHERE status != 'completed'
		   OR NOT (job_type = ANY(@collapsed_types::text[]))
		   OR status_rank = 1
		ORDER BY
			CASE WHEN status = 'running' THEN 0 ELSE 1 END,
			CASE WHEN status = 'running' THEN started_at ELSE COALESCE(finished_at, started_at) END DESC,
			started_at DESC,
			id ASC
	`, pgx.StrictNamedArgs{
		"owners":          backgroundJobOwners([]string{userID}, includeSystem),
		"hidden_tasks":    hiddenTaskKeys,
		"collapsed_types": collapsedCompletionJobTypes,
	})
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []BackgroundJob
	for rows.Next() {
		var j BackgroundJob
		if err := rows.Scan(
			&j.ID, &j.UserID, &j.JobType, &j.EntityID, &j.EntityName,
			&j.Status, &j.Phase,
			&j.ProgressCurrent, &j.ProgressTotal, &j.StartedAt, &j.FinishedAt, &j.Error,
			&j.Metadata, &j.TaskKey, &j.Cancellable,
		); err != nil {
			return nil, err
		}
		applyBackgroundJobI18nMetadata(&j)
		jobs = append(jobs, j)
	}
	if jobs == nil {
		jobs = []BackgroundJob{}
	}
	return jobs, rows.Err()
}

// FailBackgroundJob marks a single running job as failed. A job that already
// reached a terminal state, and a run of the scheduler, are left unchanged.
func (db *DB) FailBackgroundJob(ctx context.Context, jobID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', finished_at = NOW() WHERE id = $1 AND status = 'running' AND task_key IS NULL`,
		jobID,
	)
	return err
}

// ResetBackgroundJobProgress resets progress_current to 0 for a job being resumed.
func (db *DB) ResetBackgroundJobProgress(ctx context.Context, jobID string, newTotal int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET progress_current = 0, progress_total = $2 WHERE id = $1`,
		jobID, newTotal,
	)
	return err
}

// CancelRunningJobsForEntity marks every running job of an entity as failed
// before a new job for the same entity starts. Runs of the scheduler are
// left to the scheduler.
func (db *DB) CancelRunningJobsForEntity(ctx context.Context, userID, entityID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', finished_at = NOW()
		 WHERE user_id = $1 AND entity_id = $2 AND status = 'running' AND task_key IS NULL`,
		userID, entityID,
	)
	return err
}

// HasRunningJob checks whether a job of the given type is currently running for the user.
func (db *DB) HasRunningJob(ctx context.Context, userID, jobType string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		"SELECT EXISTS(SELECT 1 FROM background_jobs WHERE user_id = $1 AND job_type = $2 AND status = 'running')",
		userID, jobType).Scan(&exists)
	return exists, err
}

// HasRunningJobGlobal checks if any job of the given type is running (not user-scoped).
func (db *DB) HasRunningJobGlobal(ctx context.Context, jobType string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		"SELECT EXISTS(SELECT 1 FROM background_jobs WHERE job_type = $1 AND status = 'running')",
		jobType).Scan(&exists)
	return exists, err
}

// CountPendingEnrichments counts the user's activities that still wait for
// their enrichment.
func (db *DB) CountPendingEnrichments(ctx context.Context, userID string) (int, error) {
	counts, err := db.PendingEnrichmentCounts(ctx, []string{userID})
	return counts[userID], err
}

// PendingEnrichmentCounts returns CountPendingEnrichments of several users.
// Users without such activities are missing from the result.
func (db *DB) PendingEnrichmentCounts(ctx context.Context, userIDs []string) (map[string]int, error) {
	return db.countByUser(ctx,
		`SELECT user_id::text, COUNT(*) FROM activities
		 WHERE user_id = ANY($1::uuid[]) AND enrichment_status = 'pending' GROUP BY user_id`, userIDs)
}

// countByUser runs a query that returns user IDs with a count each.
func (db *DB) countByUser(ctx context.Context, query string, userIDs []string) (map[string]int, error) {
	rows, err := db.Pool.Query(ctx, query, userIDs)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	var userID string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&userID, &count}, func() error {
		counts[userID] = count
		return nil
	}); err != nil {
		return nil, err
	}
	return counts, nil
}
