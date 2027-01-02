package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// derivedRefreshJobType is distinct from the bulk recompute type so the per-user running-job
// index of one does not drop the other.
const derivedRefreshJobType = "activity_derived_refresh"

// A locked rule selects rule application. Otherwise only the requested
// derived values are refreshed for the verified activities.
type activityJob struct {
	ids     []string
	rule    *model.AutomationRule
	ruleRef string // Preserve the spelling from the confirmed argument.
	scope   map[string]bool
}

// scheduleActivityJob starts the work after the commit and returns the ID meant
// for its job.
func scheduleActivityJob(ctx context.Context, deps *WriteExecutionDeps, userID string, work activityJob) (string, error) {
	jobID := uuid.NewString()
	if rule := work.rule; rule != nil {
		if deps.ruleJob != nil {
			return "", errors.New("rule application already scheduled")
		}
		deps.ruleJob = &ruleReservation{id: jobID, ruleID: work.ruleRef, name: fmt.Sprintf("Apply rule '%s'", rule.Name), total: int64(len(work.ids))}
	} else {
		if running, err := database.HasRunningJobIn(ctx, deps.Tx, userID, derivedRefreshJobType); err != nil {
			return "", err
		} else if running {
			return "", errors.New("an activity refresh is already running; try again after it has finished")
		}
	}
	db, sync := deps.DB, deps.ActivitySync
	if err := appendAfterCommit(deps, func(jobCtx context.Context) {
		if work.rule != nil {
			if sync == nil {
				sync = &activitysync.Reconciler{DB: db}
			}
			job := automation.RuleApplication{JobID: jobID, UserID: userID, IDs: work.ids, Rules: []model.AutomationRule{*work.rule}, Reconciler: sync}
			job.Start(jobCtx)
			return
		}
		work.refreshDerivedActivities(jobCtx, db, jobID, userID)
	}); err != nil {
		return "", err
	}
	return jobID, nil
}

func (work activityJob) refreshDerivedActivities(jobCtx context.Context, db *database.DB, jobID, userID string) {
	ids, scope := work.ids, work.scope
	jobName := "Assistant activity recompute"
	hasJobRow := true
	if err := db.InsertBackgroundJobWithID(jobCtx, jobID, userID, derivedRefreshJobType, nil, &jobName, int64(len(ids))); err != nil {
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "23505" {
			// A concurrent refresh took the per-user slot after the pre-check. The refresh is
			// idempotent, so the work runs without a job row.
			slog.Info("agent activity refresh: concurrent refresh already running, running without job row", "job_id", jobID)
			hasJobRow = false
		} else {
			slog.Warn("agent activity recompute: insert job failed", "job_id", jobID, "error", err)
			return
		}
	}
	failed := false
	errText := ""
	recordFailure := func(err error) {
		if err != nil {
			failed = true
			if errText == "" {
				errText = publicerr.Text(err)
			}
		}
	}
	for i, activityID := range ids {
		if scope["lift_stats"] {
			recordFailure(db.RecomputeLiftStats(jobCtx, userID, activityID))
		}
		if scope["gear_usage"] {
			_, err := db.RefreshGearUsageForActivityMetricChange(jobCtx, activityID, userID)
			recordFailure(err)
		}
		if hasJobRow && (i%20 == 0 || i == len(ids)-1) {
			_ = db.UpdateBackgroundJobProgress(jobCtx, jobID, int64(i+1))
		}
	}
	if hasJobRow {
		_ = db.CompleteBackgroundJob(jobCtx, jobID, failed, errText)
	}
}

// One reservation belongs to one attempt. The caller supplies the account
// and transaction after the write has returned to account rights.
type ruleReservation struct {
	id, ruleID, name string
	total            int64
}

// ErrRuleApplyRunning reports that an earlier run of a rule has not ended yet.
var ErrRuleApplyRunning = errors.New("rule apply already running")

func (r *ruleReservation) reserve(ctx context.Context, db *database.DB, tx pgx.Tx, owner string) error {
	if r == nil {
		return nil
	}
	id, created, err := db.InsertRuleApplyJobGuardedTx(ctx, tx, r.id, owner, database.JobTypeApplyRule, &r.ruleID, &r.name, r.total)
	if err != nil {
		return err
	}
	if !created {
		return fmt.Errorf("%w: %s", ErrRuleApplyRunning, id)
	}
	if id != r.id {
		return errors.New("unexpected rule application identifier")
	}
	return nil
}
