package automation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

const ruleBatchSize = 200

// RuleApplication runs only after the caller has reserved JobID and
// committed the transaction containing it.
type RuleApplication struct {
	JobID, UserID string
	IDs           []string
	Rules         []model.AutomationRule
	Options       ApplyOptions
	Reconciler    *activitysync.Reconciler
}

func (job RuleApplication) Start(parent context.Context) {
	tasks.GoJobContext(parent, job.JobID, func(ctx context.Context) {
		job.finish(ctx, ctx, job.run(ctx))
	})
}

// Run executes a job already registered by the request handler.
func (job RuleApplication) Run(ctx context.Context) {
	control := dbaccount.System(ctx, dbaccount.Jobs)
	job.finish(ctx, control, job.runWithProgress(ctx, control))
}

func (job RuleApplication) finish(ctx, control context.Context, err error) {
	reason := tasks.LegacyJobErrorText(ctx, err)
	finish, cancel := context.WithTimeout(context.WithoutCancel(control), 5*time.Second)
	defer cancel()
	if err := job.Reconciler.DB.CompleteBackgroundJob(finish, job.JobID, reason != "", reason); err != nil {
		slog.Error("finish rule application", "job_id", job.JobID, "error", err)
	}
}

func (job RuleApplication) run(ctx context.Context) error {
	return job.runWithProgress(ctx, ctx)
}

func (job RuleApplication) runWithProgress(ctx, control context.Context) (result error) {
	db := job.Reconciler.DB
	stats := make(map[string]*ruleStats, len(job.Rules))
	eligible := make([]model.AutomationRule, 0, len(job.Rules))
	for _, rule := range job.Rules {
		if rule.UserID != job.UserID || !CanApplyManually(rule) {
			return database.ErrNotFound
		}
		// Decide skips unparseable historical rules. Filter them before the
		// batch reference lookup so they neither fail the job nor publish a
		// zero match count for a definition that could not be evaluated.
		if _, err := rules.ConditionReferences(rule); err != nil {
			if _, invalid := errors.AsType[*rules.ValidationError](err); invalid {
				continue
			}
			return err
		}
		eligible = append(eligible, rule)
		stats[rule.ID] = &ruleStats{}
	}
	job.Rules = eligible
	// A stopped job may have committed changes. Count those without publishing
	// partial match totals or removing unresolved warnings.
	defer func() {
		if result == nil && ctx.Err() == nil {
			return
		}
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, rule := range job.Rules {
			if s := stats[rule.ID]; s.applied > 0 {
				result = errors.Join(result, db.PublishRuleMetrics(finish, rule.ID, job.UserID, rule.Version, database.RuleMetrics{Applied: s.applied}))
			}
		}
	}()
	templateOptions, err := templatePreferences(ctx, db, job.UserID)
	if err != nil {
		return err
	}
	reads := collectRecordingReads(job.Rules)
	done := 0
	for ids := range slices.Chunk(job.IDs, ruleBatchSize) {
		if err := ctx.Err(); err != nil {
			return err
		}
		paused, err := rulesEnginePauseProbe(ctx, db)
		if err != nil {
			return err
		}
		if paused {
			return ErrRulesEnginePaused
		}
		inputs, err := db.GetActivitiesAsMapBatch(ctx, job.UserID, ids)
		if err != nil {
			return err
		}
		targets := make(map[string]error, len(job.Rules))
		for _, rule := range job.Rules {
			err := database.ValidateRuleTargets(ctx, db.Pool, job.UserID, rule)
			if err != nil && !errors.Is(err, database.ErrRuleReference) {
				return err
			}
			targets[rule.ID] = err
		}
		if err := reads.addTo(ctx, db.Pool, job.UserID, ids, inputs); err != nil {
			return err
		}
		ac := applyContext{
			templateOptions: templateOptions, trigger: string(Manual), totals: stats, targets: targets,
			overrideTagRemovals: job.Options.OverrideTagRemovals, overrideManual: job.Options.OverrideManualValues,
		}
		if len(job.Rules) > 1 {
			ac.lookup, err = loadStateLookup(ctx, db.Pool, job.UserID, true)
			if err != nil {
				return err
			}
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := job.apply(ctx, id, inputs[id], reads, ac); err != nil {
				slog.Warn("apply rules to activity", "activity_id", id, "error", err)
				if result == nil {
					result = fmt.Errorf("activity %s: %w", id, err)
				}
			}
			done++
			if done%50 == 0 || done == len(job.IDs) {
				if err := db.UpdateBackgroundJobProgress(control, job.JobID, int64(done)); err != nil {
					return err
				}
			}
		}
	}
	if result != nil {
		return result
	}
	for _, rule := range job.Rules {
		if err := ctx.Err(); err != nil {
			return err
		}
		s := stats[rule.ID]
		if err := s.publish(ctx, db, rule, job.UserID, true); err != nil {
			return err
		}
		s.applied = 0
	}
	return ctx.Err()
}

func (job RuleApplication) apply(ctx context.Context, id string, input map[string]any, reads recordingReads, ac applyContext) error {
	db := job.Reconciler.DB
	before, err := db.GetActivity(ctx, id)
	if err != nil {
		return err
	}
	if before == nil || before.UserID != job.UserID {
		return database.ErrNotFound
	}
	if staleRuleInput(before, input) {
		input, err = db.GetOwnedRuleInput(ctx, job.UserID, id)
		if err != nil {
			return err
		}
		if input == nil {
			return database.ErrNotFound
		}
		if err := reads.addTo(ctx, db.Pool, job.UserID, []string{id}, map[string]map[string]any{id: input}); err != nil {
			return err
		}
	}
	var changes database.RuleChanges
	ac.changes = &changes
	changed, applyErr := applyLoadedRules(ctx, db, id, job.UserID, job.Rules, input, ac)
	if !changed {
		return applyErr
	}
	// Earlier mutations survive a later failure or cancellation.
	reconcile, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	after, err := db.GetActivity(reconcile, id)
	if err != nil {
		return errors.Join(applyErr, err)
	}
	if after == nil || after.UserID != job.UserID {
		return errors.Join(applyErr, database.ErrNotFound)
	}
	_, err = job.Reconciler.ReconcileAfterChange(reconcile, before, after, activitysync.ReconcileOptions{RuleChanges: changes, SyncBestEfforts: true})
	return errors.Join(applyErr, err)
}

func staleRuleInput(a *model.Activity, m map[string]any) bool {
	updated, _ := m["updated_at"].(time.Time)
	tags, _ := m["tags"].([]string)
	value := func(s *string) any {
		if s == nil {
			return nil
		}
		return *s
	}
	return !updated.Equal(a.UpdatedAt) || m["sport_type"] != a.SportType || m["sub_type"] != value(a.SubType) ||
		m["gear_id"] != value(a.GearID) || m["title"] != value(a.Title) || m["description"] != value(a.Description) || !slices.Equal(tags, a.Tags) ||
		m["is_indoor"] != a.IsIndoor || m["is_virtual"] != a.IsVirtual || m["is_commute"] != a.IsCommute || m["is_electric"] != a.IsElectric ||
		m["hide_map"] != a.HideMap || m["visibility"] != a.Visibility || m["rule_pending_import"] != (a.ImportPendingHash != nil)
}
