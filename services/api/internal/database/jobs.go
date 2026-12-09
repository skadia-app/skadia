package database

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	Metadata        []byte         `json:"-"`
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
	id := uuid.New().String()
	// Predicate matches idx_bg_jobs_one_running (migration 000358_lift_review_state.up.sql).
	tag, err := db.Pool.Exec(ctx, `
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

// UpdateBackgroundJobPhase sets the current phase of a job.
func (db *DB) UpdateBackgroundJobPhase(ctx context.Context, jobID, phase string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET phase = $1 WHERE id = $2`,
		phase, jobID,
	)
	return err
}

// UpdateBackgroundJobProgress updates the progress counter for a job.
func (db *DB) UpdateBackgroundJobProgress(ctx context.Context, jobID string, current int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET progress_current = $1 WHERE id = $2`,
		current, jobID,
	)
	return err
}

// UpdateBackgroundJobTotal updates the progress_total for a running job.
func (db *DB) UpdateBackgroundJobTotal(ctx context.Context, jobID string, total int64) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET progress_total = $1 WHERE id = $2`,
		total, jobID,
	)
	return err
}

func (db *DB) UpdateBackgroundJobMetadata(ctx context.Context, jobID string, metadata []byte) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET metadata = $1, updated_at = NOW() WHERE id = $2`,
		metadata, jobID,
	)
	return err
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
func (db *DB) CompleteBackgroundJobWithOptions(ctx context.Context, jobID string, failed bool, errorText string, opts CompleteJobOptions) error {
	status := "completed"
	if failed {
		status = "failed"
	}
	tag, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs
		 SET status = $1, finished_at = NOW(), error = NULLIF($3, '')
		 WHERE id = $2 AND status IN ('running', 'pending')`,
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

	// Create completion notification
	var userID, jobType string
	var entityName *string
	if err := db.Pool.QueryRow(ctx,
		`SELECT user_id, job_type, entity_name FROM background_jobs WHERE id = $1`, jobID,
	).Scan(&userID, &jobType, &entityName); err != nil {
		return nil // Job completion itself succeeded, notification is best-effort
	}
	db.notifyJobCompletion(ctx, userID, jobType, entityName, failed)
	return nil
}

// notifyJobCompletion stores the best-effort in-app notification for a
// finished job.
func (db *DB) notifyJobCompletion(ctx context.Context, userID, jobType string, entityName *string, failed bool) {
	title := jobCompletionTitle(jobType, entityName, failed)
	payload, err := jobCompletionNotificationData(jobType, entityName, failed)
	if err != nil {
		return
	}
	category := "job"
	if failed {
		category = "job_error"
	}
	// Best-effort: a failed insert does not fail the job.
	_, _ = db.Pool.Exec(ctx,
		"INSERT INTO notifications (user_id, category, title, body, data) VALUES ($1, $2, $3, '', $4)",
		userID, category, title, payload,
	)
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

func jobCompletionNotificationData(jobType string, entityName *string, failed bool) ([]byte, error) {
	key := "notifications.jobs.completed"
	if failed {
		key = "notifications.jobs.failed"
	}
	params := map[string]any{"jobType": jobType}
	if entityName != nil && *entityName != "" {
		params["entityName"] = *entityName
	}
	return json.Marshal(map[string]any{
		"key":    key,
		"params": params,
	})
}

// HasRecentJobFailureNotification reports whether a job_error notification for
// the given user and jobType was already created within window.
func (db *DB) HasRecentJobFailureNotification(ctx context.Context, userID, jobType string, window time.Duration) (bool, error) {
	if window <= 0 {
		return false, nil
	}
	var exists bool
	err := db.Pool.QueryRow(ctx, `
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

// collapsedCompletionJobTypes are internal job types that complete often
// in the background: ListActiveBackgroundJobs lists only the most recent
// completion of each, within 30 seconds. A stream_recompute job completes
// whenever the user's derived recompute queue runs empty and the next
// changed activity starts a new one, so a value re-check over many
// activities completes one per few activities; value_transition likewise
// for bulk value changes.
var collapsedCompletionJobTypes = []string{"fusion_queue_compute", JobTypeStreamRecompute, JobTypeValueTransition}

// ListActiveBackgroundJobs returns running jobs first, followed by recently
// completed, failed or cancelled jobs for one user (a cancelled job stays
// listed like a completed one, so clients watching the list see it end).
// Completions of the internal job types in collapsedCompletionJobTypes
// (fusion queue cache refreshes, derived recomputes, value transitions)
// are capped to the single most recent completion per type within 30s so
// SSE clients still observe completion for query invalidation without
// flooding the Jobs popover; shutdown-cancelled and restart-interrupted
// fusion_queue_compute rows are omitted from the 5-minute failure display.
func (db *DB) ListActiveBackgroundJobs(ctx context.Context, userID string) ([]BackgroundJob, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH ranked AS (
			SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
			       progress_current, progress_total, started_at, finished_at, error,
			       COALESCE(metadata, '{}'::jsonb) AS metadata,
			       ROW_NUMBER() OVER (
			           PARTITION BY job_type, status
			           ORDER BY finished_at DESC NULLS LAST, started_at DESC, id DESC
			       ) AS status_rank
			FROM background_jobs
			WHERE user_id = $1
			  AND (
			        status = 'running'
			        OR (status = 'failed'
			            AND finished_at > NOW() - INTERVAL '5 minutes'
			            AND NOT (job_type = 'fusion_queue_compute' AND COALESCE(error, '') IN ('cancelled', 'interrupted')))
			        OR (status = 'completed'
			            AND NOT (job_type = ANY($2::text[]))
			            AND finished_at > NOW() - INTERVAL '5 minutes')
			        OR (status = 'cancelled'
			            AND finished_at > NOW() - INTERVAL '5 minutes')
			        OR (status = 'completed'
			            AND job_type = ANY($2::text[])
			            AND finished_at > NOW() - INTERVAL '30 seconds')
			      )
		)
		SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
		       progress_current, progress_total, started_at, finished_at, error, metadata
		FROM ranked
		WHERE status != 'completed'
		   OR NOT (job_type = ANY($2::text[]))
		   OR status_rank = 1
		ORDER BY
			CASE WHEN status = 'running' THEN 0 ELSE 1 END,
			CASE WHEN status = 'running' THEN started_at ELSE COALESCE(finished_at, started_at) END DESC,
			started_at DESC,
			id ASC
	`, userID, collapsedCompletionJobTypes)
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
			&j.Metadata,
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

// ListStaleRunningJobs returns all jobs with status='running' — these are leftovers
// from a previous server process and need to be either resumed or cancelled.
// Lease jobs (run_params set) are excluded: their lease, not a restart,
// decides whether they are abandoned (see jobs_lease.go).
func (db *DB) ListStaleRunningJobs(ctx context.Context) ([]BackgroundJob, error) {
	rows, err := db.Pool.Query(ctx, `
			SELECT id, user_id, job_type, entity_id, entity_name, status, phase,
			       progress_current, progress_total, started_at, finished_at, COALESCE(metadata, '{}'::jsonb)
		FROM background_jobs
		WHERE status = 'running'
		  AND run_params IS NULL
		ORDER BY started_at ASC
	`)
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
			&j.ProgressCurrent, &j.ProgressTotal, &j.StartedAt, &j.FinishedAt, &j.Metadata,
		); err != nil {
			return nil, err
		}
		applyBackgroundJobI18nMetadata(&j)
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// FailBackgroundJob marks a single job as failed.
func (db *DB) FailBackgroundJob(ctx context.Context, jobID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', finished_at = NOW() WHERE id = $1`,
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

// CancelRunningJobsForEntity setzt alle laufenden Jobs für eine entity auf 'failed'.
// Wird aufgerufen bevor ein neuer Job für dieselbe Entity gestartet wird.
func (db *DB) CancelRunningJobsForEntity(ctx context.Context, userID, entityID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'failed', finished_at = NOW()
		 WHERE user_id = $1 AND entity_id = $2 AND status = 'running'`,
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

// CountPendingEnrichments zählt Aktivitäten mit enrichment_status='pending' für einen User.
func (db *DB) CountPendingEnrichments(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM activities WHERE user_id = $1 AND enrichment_status = 'pending'`,
		userID,
	).Scan(&count)
	return count, err
}
