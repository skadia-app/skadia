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
	ruleWarningTaskNotFound     = "task_not_found"
	ruleWarningTaskDisabled     = "task_disabled"
	ruleWarningTaskRateLimited  = "task_rate_limited"
	ruleWarningTaskNotStartable = "task_not_startable"
)

// runTaskWarningCodes are the warning codes the run_task action owns; a
// request that went through clears only these.
var runTaskWarningCodes = []string{
	ruleWarningTaskNotFound, ruleWarningTaskDisabled, ruleWarningTaskRateLimited, ruleWarningTaskNotStartable,
}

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
// only for new imports and completed enrichment, never for "Regeln
// anwenden", manual-apply rules or the re-apply of a bulk recompute
// (trigger ""), so that a rule cannot start the recompute from inside its
// own run and old activities never start jobs.
func runTaskFires(triggerEvent string) bool {
	return triggerEvent == "on_import" || triggerEvent == "on_enrichment_complete"
}

// runTaskChange performs a run_task change (Value is the schedule id): it
// requests a run of the rule owner's schedule through the engine. A request
// skipped by the hourly marker changes nothing; a refused one sets a rule
// warning with its code; one that went through clears the run_task
// warnings, never a warning of another action.
func runTaskChange(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule, change rules.ActivityChange, triggerEvent string) {
	if !runTaskFires(triggerEvent) {
		slog.Debug("run_task skipped for this trigger", "rule_id", rule.ID, "trigger_event", triggerEvent)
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
		if err := db.ClearRuleWarningCode(ctx, rule.ID, userID, runTaskWarningCodes...); err != nil {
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
		return // the hourly marker: a request of this rule run already went out
	}
	if err := db.SetRuleWarning(ctx, rule.ID, userID, code, msg); err != nil {
		slog.Warn("set rule warning", "rule_id", rule.ID, "error", err)
	}
}

// runTaskWarning maps a RuleRunNow error code to the rule warning code and
// its (German) message; "" for the marker, which is no warning.
func runTaskWarning(errCode, scheduleID string) (code, msg string) {
	switch errCode {
	case tasks.ErrCodeRuleMarker:
		return "", ""
	case tasks.ErrCodeNotFound:
		return ruleWarningTaskNotFound, fmt.Sprintf("Aufgabe %s nicht gefunden", scheduleID)
	case tasks.ErrCodeDisabled:
		return ruleWarningTaskDisabled, fmt.Sprintf("Aufgabe %s ist deaktiviert", scheduleID)
	case tasks.ErrCodeTooSoon:
		return ruleWarningTaskRateLimited, fmt.Sprintf("Aufgabe %s lief erst vor kurzem und wurde nicht erneut gestartet", scheduleID)
	default:
		return ruleWarningTaskNotStartable, fmt.Sprintf("Aufgabe %s kann nicht gestartet werden", scheduleID)
	}
}
