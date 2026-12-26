package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const JobTypePrivacyTracks = "privacy_tracks"

// Every reader, including the sweep and the check at job completion, must
// leave an exhausted request alone until the next change of active shapes.
const privacyTrackMaxAttempts = "3"
const privacyTrackPending = "attempts < " + privacyTrackMaxAttempts

func enqueuePrivacyTrackRefreshTx(ctx context.Context, tx pgx.Tx, userID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO privacy_track_refreshes AS q (user_id) VALUES ($1)
		ON CONFLICT (user_id) DO UPDATE SET
			requested_at = GREATEST(EXCLUDED.requested_at, q.requested_at + interval '1 microsecond'),
			attempts = 0, last_error = NULL`, userID)
	if err != nil {
		return fmt.Errorf("queue track refresh: %w", err)
	}
	return nil
}

// PrivacyTrackRequest distinguishes an exhausted request from a successful
// one if a worker died before it could close the job.
func (db *DB) PrivacyTrackRequest(ctx context.Context, userID string) (at time.Time, exhausted bool, err error) {
	err = db.Pool.QueryRow(ctx, `SELECT requested_at, NOT (`+privacyTrackPending+`)
		FROM privacy_track_refreshes WHERE user_id = $1`, userID).Scan(&at, &exhausted)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return at, exhausted, err
}

// FinishPrivacyTrackRefresh only accounts for the version this worker ran.
// Lock the job for the statement so a takeover cannot race the outcome.
func (db *DB) FinishPrivacyTrackRefresh(ctx context.Context, job *LeaseJob, workerID string, at time.Time, reason string) error {
	const match = ` WHERE user_id = $1 AND requested_at = $2 AND EXISTS (
		SELECT FROM background_jobs
		WHERE id = $3 AND locked_by = $4 AND status = 'running'
		FOR UPDATE
	)`
	var err error
	if reason == "" {
		_, err = db.Pool.Exec(ctx, `DELETE FROM privacy_track_refreshes`+match, job.UserID, at, job.ID, workerID)
	} else {
		_, err = db.Pool.Exec(ctx, `UPDATE privacy_track_refreshes
			SET attempts = CASE WHEN $5 THEN `+privacyTrackMaxAttempts+` ELSE attempts + 1 END, last_error = $6`+match,
			job.UserID, at, job.ID, workerID, job.Crashed(), reason)
	}
	if err != nil {
		return fmt.Errorf("store track refresh outcome: %w", err)
	}
	return nil
}

func (db *DB) CountPrivacyTrackRefreshes(ctx context.Context, userID string) (int64, error) {
	var n int64
	err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM privacy_track_refreshes WHERE user_id = $1 AND `+privacyTrackPending, userID).Scan(&n)
	return n, err
}

func (db *DB) InsertPrivacyTrackJob(ctx context.Context, userID string) (bool, error) {
	_, started, err := db.insertUserLeaseJob(ctx, userID, JobTypePrivacyTracks)
	return started, err
}

func (db *DB) EnsurePrivacyTrackJobs(ctx context.Context) (int, error) {
	users, err := db.usersWithoutRunningJob(ctx, "privacy_track_refreshes", privacyTrackPending, JobTypePrivacyTracks)
	if err != nil {
		return 0, err
	}
	return startUserJobs(users, func(id string) (bool, error) { return db.InsertPrivacyTrackJob(ctx, id) })
}
