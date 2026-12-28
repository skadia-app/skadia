package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

var errLoadQueue = errors.New("queue training load")

const JobTypeLoadRecompute = "recompute_all_tss"

// RequestLoadRecompute queues a fresh pass even if a worker has already
// claimed the job. A restore calls it once after loading the activities.
func (db *DB) RequestLoadRecompute(ctx context.Context, userID string) error {
	return db.withLoadChange(ctx, userID, func(pgx.Tx) (bool, error) { return true, nil })
}

// Only the first request sets the origin. A revision must not silence a
// manual run when an automatic request arrives during its calculation.
func (j *LeaseJob) AutomaticLoadRecompute() bool {
	job := BackgroundJob{Metadata: j.Metadata}
	applyBackgroundJobI18nMetadata(&job)
	return j.JobType == JobTypeLoadRecompute && job.Params["automatic"] == true
}

// Each request replaces the revision in the same row the worker must finish.
// Whichever statement locks the row first, a change after the claim either
// prevents completion or inserts a new job after completion.
func requestLoadRecomputeTx(ctx context.Context, tx pgx.Tx, userID string) error {
	tag, err := tx.Exec(ctx, `
        INSERT INTO background_jobs (id, user_id, job_type, status, run_params, metadata, updated_at)
        VALUES ($1, $2, $3, 'running', jsonb_build_object('user_id', $2::text, 'revision', $1::uuid),
                '{"params":{"automatic":true}}', now())
        ON CONFLICT (user_id, job_type) WHERE status = 'running' AND job_type <> 'lift_recompute'
        DO UPDATE SET run_params = EXCLUDED.run_params, updated_at = now(), lease_claims = 0
        WHERE background_jobs.run_params IS NOT NULL`, uuid.NewString(), userID, JobTypeLoadRecompute)
	if err != nil {
		return fmt.Errorf("%w: %w", errLoadQueue, err)
	}
	if tag.RowsAffected() == 0 {
		// A pre-upgrade worker cannot see revisions. Leave its job alone and
		// use the same durable fallback as a failed load calculation.
		err = queueAllDerivedRecomputeTx(ctx, tx, userID)
	}
	return err
}

// withLoadChange serializes profile and zone edits on the account row. The
// request commits with the change, so a failed insert cannot strand a new
// threshold without a job. The wake-up after commit only shortens the wait.
func (db *DB) withLoadChange(ctx context.Context, userID string, edit func(pgx.Tx) (bool, error)) error {
	changed := false
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT purge_started_at IS NULL FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID).Scan(&active); err != nil {
			return err
		}
		if !active {
			return errors.New("account removal in progress")
		}
		var err error
		changed, err = edit(tx)
		if err != nil || !changed {
			return err
		}
		return requestLoadRecomputeTx(ctx, tx, userID)
	})
	if err == nil && changed {
		db.wakeLeaseJobRunner(userID)
	}
	return err
}

func (db *DB) editProfile(ctx context.Context, userID string, edit func(pgx.Tx) (bool, error)) (*model.UserProfile, error) {
	var after *model.UserProfile
	err := db.withLoadChange(ctx, userID, func(tx pgx.Tx) (bool, error) {
		before, err := getUserProfile(ctx, tx, userID)
		if err != nil {
			return false, err
		}
		zonesChanged, err := edit(tx)
		if err != nil {
			return false, err
		}
		after, err = getUserProfile(ctx, tx, userID)
		if err != nil {
			return false, err
		}
		oldFTP, _ := before.ProfileFTP()
		newFTP, _ := after.ProfileFTP()
		return zonesChanged || before.EffectiveMaxHR() != after.EffectiveMaxHR() ||
			before.EffectiveRestingHR() != after.EffectiveRestingHR() ||
			oldFTP != newFTP || before.ThresholdHeartRate() != after.ThresholdHeartRate(), nil
	})
	if err != nil {
		return nil, err
	}
	return after, nil
}
