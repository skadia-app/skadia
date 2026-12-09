package automation

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Rule warning codes of the run_task action (rule card, by code).
const (
	ruleWarningTaskNotFound     = database.RuleWarningTaskNotFound
	ruleWarningTaskDisabled     = database.RuleWarningTaskDisabled
	ruleWarningTaskNotStartable = database.RuleWarningTaskNotStartable
)

// ruleScheduleStarter requests a run of a user schedule for a rule of its
// owner (tasks.Engine.RuleRunNow).
type ruleScheduleStarter interface {
	RuleRunNow(ctx context.Context, userID, scheduleID string) (tasks.RequestResult, error)
}

// scheduleStarter returns the process-wide engine; nil before it is set up.
// Tests replace it.
var scheduleStarter = func() ruleScheduleStarter {
	if e := tasks.Default(); e != nil {
		return e
	}
	return nil
}

// runTaskFires reports whether the run_task action fires for triggerEvent:
// only for new imports and completed enrichment, never for apply rules,
// manual-apply rules or the re-apply of a bulk recompute (trigger ""), so
// that a rule cannot start the recompute from inside its own run and old
// activities never start jobs.
func runTaskFires(triggerEvent string) bool {
	return triggerEvent == "on_import" || triggerEvent == "on_enrichment_complete"
}

// runTaskChange performs a run_task change (Value is the schedule id): it
// requests a run of the rule owner's schedule through the engine. It does
// nothing for a trigger runTaskFires refuses and for a re-evaluation of an
// existing activity (ac.reapply). A request skipped by the hourly marker or
// refused by the run gap or a pending request is normal operation and
// changes nothing; any other refusal sets a rule warning with its code; a
// request that went through clears the run_task warnings, never a warning of
// another action.
func runTaskChange(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule, change rules.ActivityChange, ac applyContext) {
	if ac.reapply || !runTaskFires(ac.trigger) {
		slog.Debug("run_task skipped for this trigger", "rule_id", rule.ID, "trigger_event", ac.trigger, "reapply", ac.reapply)
		return
	}
	scheduleID, _ := change.Value.(string)
	if scheduleID == "" {
		return
	}
	starter := scheduleStarter()
	if starter == nil {
		slog.Warn("run_task skipped: background job engine not running", "rule_id", rule.ID, "schedule_id", scheduleID)
		return
	}
	_, err := starter.RuleRunNow(ctx, userID, scheduleID)
	if err == nil {
		if err := db.ClearRuleWarningCode(ctx, rule.ID, userID, database.RunTaskRuleWarnings...); err != nil {
			slog.Warn("clear rule warning", "rule_id", rule.ID, "error", err)
		}
		return
	}
	te, ok := tasks.AsError(err)
	if !ok {
		slog.Warn("run_task request failed", "activity_id", activityID, "rule_id", rule.ID, "schedule_id", scheduleID, "error", err)
		return
	}
	code, msg := runTaskWarning(te.Code, scheduleID)
	if code == "" {
		slog.Debug("run_task request not needed", "rule_id", rule.ID, "schedule_id", scheduleID, "reason", te.Code, "details", te.Details)
		return
	}
	if err := db.SetRuleWarning(ctx, rule.ID, userID, code, msg); err != nil {
		slog.Warn("set rule warning", "rule_id", rule.ID, "error", err)
	}
}

// runTaskWarning maps a RuleRunNow error code to the rule warning code and
// its (German) message; "" for the hourly marker and the run gap, which are
// no warnings.
func runTaskWarning(errCode, scheduleID string) (code, msg string) {
	switch errCode {
	case tasks.ErrCodeRuleMarker, tasks.ErrCodeTooSoon:
		return "", ""
	case tasks.ErrCodeNotFound:
		return ruleWarningTaskNotFound, fmt.Sprintf("Aufgabe %s nicht gefunden", scheduleID)
	case tasks.ErrCodeDisabled:
		return ruleWarningTaskDisabled, fmt.Sprintf("Aufgabe %s ist deaktiviert", scheduleID)
	default:
		return ruleWarningTaskNotStartable, fmt.Sprintf("Aufgabe %s kann nicht gestartet werden", scheduleID)
	}
}
