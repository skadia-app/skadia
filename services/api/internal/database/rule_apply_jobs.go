package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Job types that apply automation rules to recorded activities. An account
// runs one of them at a time.
const (
	JobTypeApplyRules = "apply_rules" // all rules
	JobTypeApplyRule  = "rule_apply"  // a single rule

	ruleApplyJobSQL = `job_type IN ('` + JobTypeApplyRules + `','` + JobTypeApplyRule + `')`
)

// InsertRuleApplyJobGuarded reserves one rule application for the user across
// both single-rule and all-rule runs. On conflict it returns the active job
// ID with created=false. Only the caller that created a job may start it.
func (db *DB) InsertRuleApplyJobGuarded(ctx context.Context, userID, jobType string, entityID, entityName *string, total int64) (id string, created bool, err error) {
	return insertRuleApplyJobGuarded(ctx, db.Pool, nil, userID, jobType, entityID, entityName, total)
}

// InsertRuleApplyJobGuardedTx reserves the job in the caller's transaction.
// Start a newly created job only after the transaction commits.
func (db *DB) InsertRuleApplyJobGuardedTx(ctx context.Context, tx pgx.Tx, jobID, userID, jobType string, entityID, entityName *string, total int64) (id string, created bool, err error) {
	return insertRuleApplyJobGuarded(ctx, tx, &jobID, userID, jobType, entityID, entityName, total)
}

func insertRuleApplyJobGuarded(ctx context.Context, q Querier, jobID *string, userID, jobType string, entityID, entityName *string, total int64) (string, bool, error) {
	if jobType != JobTypeApplyRules && jobType != JobTypeApplyRule {
		return "", false, fmt.Errorf("invalid rule application job type %q", jobType)
	}
	for range 2 {
		// Either the per-type or the cross-type index can reject this
		// insert. Handle both without aborting the caller's transaction.
		var id string
		err := q.QueryRow(ctx, `
			INSERT INTO background_jobs (user_id, job_type, entity_id, entity_name, status, progress_total, id)
			VALUES ($1, $2, $3, $4, 'running', $5, COALESCE($6::uuid, gen_random_uuid()))
			ON CONFLICT DO NOTHING
			RETURNING id`, userID, jobType, entityID, entityName, total, jobID).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", false, err
		}
		// A separate statement can see the concurrent winner after it
		// commits. If it already finished, retry the reservation once.
		id, err = GetRunningRuleApplyJobID(ctx, q, userID)
		if err != nil || id != "" {
			return id, false, err
		}
	}
	return "", false, errors.New("rule application conflict disappeared twice during reservation")
}

// GetRunningRuleApplyJobID returns the current job ID or an empty string
// when neither kind of rule application is running for this user.
func GetRunningRuleApplyJobID(ctx context.Context, q Querier, userID string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `
		SELECT id FROM background_jobs
		WHERE user_id = $1 AND status = 'running' AND `+ruleApplyJobSQL+`
		ORDER BY started_at DESC LIMIT 1`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}
