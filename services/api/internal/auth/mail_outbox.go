package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
)

type EmailJob struct {
	ID          string
	UserID      string
	TemplateKey EmailTemplateKey
	// Locale is the language the job is rendered in. Empty resolves to
	// DefaultEmailLocale on enqueue.
	Locale    EmailLocale
	Recipient string
	Payload   map[string]string
	ExpiresAt time.Time
	Attempts  int
	// Unreadable is why a claimed job cannot be sent.
	Unreadable error
}

type EmailOutboxStore struct {
	db      *database.DB
	secrets *secretstore.Ring
}

func NewEmailOutboxStore(db *database.DB, secrets *secretstore.Ring) *EmailOutboxStore {
	return &EmailOutboxStore{db: db, secrets: secrets}
}

func (s *EmailOutboxStore) Enqueue(ctx context.Context, job EmailJob) (string, error) {
	if s == nil || s.db == nil {
		return "", fmt.Errorf("email outbox has no db")
	}
	if _, ok := emailTemplateRegistry[job.TemplateKey]; !ok {
		return "", fmt.Errorf("%w: %s", ErrEmailTemplateUnknown, job.TemplateKey)
	}
	payload, err := json.Marshal(job.Payload)
	if err != nil {
		return "", fmt.Errorf("marshal email payload: %w", err)
	}
	// The encrypted values are bound to the row, so its ID is needed first.
	id := uuid.NewString()
	recipientCiphertext, err := s.secrets.Seal(secretstore.MailRecipient(id), job.Recipient)
	if err != nil {
		return "", fmt.Errorf("encrypt email recipient: %w", err)
	}
	payloadCiphertext, err := s.secrets.Seal(secretstore.MailPayload(id), string(payload))
	if err != nil {
		return "", fmt.Errorf("encrypt email payload: %w", err)
	}

	var userID any
	if job.UserID != "" {
		userID = job.UserID
	}
	var expiresAt any
	if !job.ExpiresAt.IsZero() {
		expiresAt = job.ExpiresAt
	}
	if _, err := s.db.Pool.Exec(ctx,
		`INSERT INTO email_outbox (id, user_id, template_key, locale, recipient, payload, recipient_ciphertext, payload_ciphertext, expires_at)
		 VALUES ($7, $1, $2, $6, '', '{}'::jsonb, $3, $4, COALESCE($5, now() + interval '24 hours'))`,
		userID, string(job.TemplateKey), recipientCiphertext, payloadCiphertext, expiresAt, string(ResolveEmailLocale(string(job.Locale))), id,
	); err != nil {
		return "", fmt.Errorf("enqueue email: %w", err)
	}
	return id, nil
}

// Claim takes jobs that are due and returns them in the order in which they
// became due. One that cannot be read is among them with the reason in
// Unreadable, so that it does not hold up the others.
func (s *EmailOutboxStore) Claim(ctx context.Context, workerID string, limit int, now time.Time) ([]EmailJob, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := s.db.Pool.Query(ctx,
		`WITH picked AS (
			SELECT id
			  FROM email_outbox
			 WHERE status = 'pending'
			   AND next_attempt_at <= $3
			   AND expires_at > $3
			 ORDER BY next_attempt_at, created_at, id
			 LIMIT $2
			 FOR UPDATE SKIP LOCKED
		 ), claimed AS (
			UPDATE email_outbox o
			   SET status = 'running',
			       claimed_by = $1,
			       claimed_at = now(),
			       attempt_count = attempt_count + 1,
			       updated_at = now()
			  FROM picked
			 WHERE o.id = picked.id
			RETURNING o.id, o.user_id, o.template_key, o.locale, o.recipient_ciphertext, o.payload_ciphertext, o.attempt_count,
			          o.next_attempt_at, o.created_at
		 )
		 SELECT id, COALESCE(user_id::text, ''), template_key, locale, recipient_ciphertext, payload_ciphertext, attempt_count
		   FROM claimed
		  ORDER BY next_attempt_at, created_at, id`,
		workerID, limit, now,
	)
	if err != nil {
		return nil, fmt.Errorf("claim email jobs: %w", err)
	}
	defer rows.Close()

	var jobs []EmailJob
	for rows.Next() {
		var job EmailJob
		var recipientCiphertext string
		var payloadCiphertext string
		if err := rows.Scan(&job.ID, &job.UserID, &job.TemplateKey, &job.Locale, &recipientCiphertext, &payloadCiphertext, &job.Attempts); err != nil {
			return nil, fmt.Errorf("scan claimed email job: %w", err)
		}
		job.Recipient, job.Payload, job.Unreadable = s.open(job.ID, recipientCiphertext, payloadCiphertext)
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claimed email jobs: %w", err)
	}
	return jobs, nil
}

// open decrypts the recipient and the content of a job.
func (s *EmailOutboxStore) open(id, recipientCiphertext, payloadCiphertext string) (string, map[string]string, error) {
	recipient, err := s.secrets.Open(secretstore.MailRecipient(id), recipientCiphertext)
	if err != nil {
		return "", nil, fmt.Errorf("decrypt email recipient: %w", err)
	}
	raw, err := s.secrets.Open(secretstore.MailPayload(id), payloadCiphertext)
	if err != nil {
		return "", nil, fmt.Errorf("decrypt email payload: %w", err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return "", nil, fmt.Errorf("decode email payload: %w", err)
	}
	return recipient, payload, nil
}

func (s *EmailOutboxStore) ExpirePending(ctx context.Context, now time.Time) error {
	_, err := s.db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET status = 'failed',
		        recipient = '',
		        payload = '{}'::jsonb,
		        recipient_ciphertext = '',
		        payload_ciphertext = '',
		        last_error = 'email job expired before delivery',
		        updated_at = now()
		  WHERE status IN ('pending', 'running')
		    AND expires_at <= $1`,
		now,
	)
	if err != nil {
		return fmt.Errorf("expire pending email jobs: %w", err)
	}
	return nil
}

func (s *EmailOutboxStore) RequeueStaleRunning(ctx context.Context, staleBefore time.Time, nextAttemptAt time.Time) error {
	_, err := s.db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET status = 'pending',
		        claimed_by = NULL,
		        claimed_at = NULL,
		        next_attempt_at = $2,
		        last_error = COALESCE(last_error, 'requeued stale running email job'),
		        updated_at = now()
		  WHERE status = 'running'
		    AND claimed_at < $1
		    AND expires_at > $2`,
		staleBefore, nextAttemptAt,
	)
	if err != nil {
		return fmt.Errorf("requeue stale email jobs: %w", err)
	}
	return nil
}

// errEmailJobNotClaimed says that the job is no longer with the worker: its claim
// was too old and another process took it, or it expired.
var errEmailJobNotClaimed = errors.New("email job is no longer claimed by this worker")

func (s *EmailOutboxStore) MarkSent(ctx context.Context, id, workerID string) error {
	tag, err := s.db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET status = 'sent',
		        recipient = '',
		        payload = '{}'::jsonb,
		        recipient_ciphertext = '',
		        payload_ciphertext = '',
		        sent_at = now(),
		        updated_at = now(),
		        last_error = NULL
		  WHERE id = $1 AND status = 'running' AND claimed_by = $2`,
		id, workerID,
	)
	if err != nil {
		return fmt.Errorf("mark email sent: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errEmailJobNotClaimed
	}
	return nil
}

func (s *EmailOutboxStore) MarkFailed(ctx context.Context, id, workerID string, sendErr error, retryAt time.Time) error {
	tag, err := s.db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET status = CASE WHEN expires_at <= now() THEN 'failed' ELSE 'pending' END,
		        recipient = '',
		        payload = '{}'::jsonb,
		        recipient_ciphertext = CASE WHEN expires_at <= now() THEN '' ELSE recipient_ciphertext END,
		        payload_ciphertext = CASE WHEN expires_at <= now() THEN '' ELSE payload_ciphertext END,
		        claimed_by = CASE WHEN expires_at <= now() THEN claimed_by ELSE NULL END,
		        claimed_at = CASE WHEN expires_at <= now() THEN claimed_at ELSE NULL END,
		        next_attempt_at = CASE WHEN expires_at <= now() THEN next_attempt_at ELSE $2 END,
		        last_error = $3,
		        updated_at = now()
		  WHERE id = $1 AND status = 'running' AND claimed_by = $4`,
		id, retryAt, sendErr.Error(), workerID,
	)
	if err != nil {
		return fmt.Errorf("mark email failed: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errEmailJobNotClaimed
	}
	return nil
}

// Release gives jobs back that the worker claimed and did not send. They are due
// at once, and the attempt does not count.
func (s *EmailOutboxStore) Release(ctx context.Context, workerID string, jobs []EmailJob) error {
	if len(jobs) == 0 {
		return nil
	}
	ids := make([]string, len(jobs))
	for i, job := range jobs {
		ids[i] = job.ID
	}
	if _, err := s.db.Pool.Exec(ctx,
		`UPDATE email_outbox
		    SET status = 'pending',
		        claimed_by = NULL,
		        claimed_at = NULL,
		        attempt_count = GREATEST(attempt_count - 1, 0),
		        updated_at = now()
		  WHERE id = ANY($1::uuid[]) AND status = 'running' AND claimed_by = $2`,
		ids, workerID,
	); err != nil {
		return fmt.Errorf("release email jobs: %w", err)
	}
	return nil
}
