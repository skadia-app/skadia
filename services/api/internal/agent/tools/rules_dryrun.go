package tools

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

var dryRunRuleInputSchema = json.RawMessage(`{
  "type":"object","properties":{
    "rule_id":{"type":"string","format":"uuid"},
    "rule_body":{"type":"object","description":"create_automation_rule"},
    "sample_size":{"type":"integer","minimum":1,"maximum":500},
    "limit":{"type":"integer","minimum":1,"maximum":10},
    "offset":{"type":"integer","minimum":0},
    "filter":{"type":"object","properties":{
      "sport_type":{"type":"string"},
      "since":{"type":"string","format":"date"},
      "until":{"type":"string","format":"date"}
    },"additionalProperties":false}
  },"additionalProperties":false
}`)

func DryRunRuleTool() *Tool {
	return &Tool{
		Name:           "dry_run_rule",
		Description:    "Test rule conditions only. ID or draft. Latest 50 (500 for counts) by default. Inclusive UTC. Explain local-day differences. Give scope, skips, else. No estimates or effects. Branch +1. Fresh pages: reset on change, never sum.",
		InputSchema:    dryRunRuleInputSchema,
		Permission:     PermissionRead,
		AuditMode:      AuditPreview,
		Replay:         ReplayNever,
		IsUserOwned:    true,
		ExecutePreview: executeDryRunRule,
	}
}

func RegisterRulePreviewTools(reg *Registry) { reg.Register(DryRunRuleTool()) }

// previewConnWait limits how long one rule preview waits for application
// connections while it holds its reader. An activity selection preview takes
// the two pools in the opposite order.
const previewConnWait = 5 * time.Second

// rulePreviewReads answers what the restricted role cannot read. Only these
// answers cross into the tool, never the application pool.
type rulePreviewReads struct {
	segments func(tx pgx.Tx, draft bool) database.SegmentCheck
}

func bindRulePreviewReads(deps *Deps, owner string) *rulePreviewReads {
	db := deps.DB.ForRulePreview(deps.Readonly, previewConnWait)
	return &rulePreviewReads{
		segments: func(tx pgx.Tx, draft bool) database.SegmentCheck {
			check := db.PreviewSegments(tx, draft)
			return func(ctx context.Context, userID, segmentID string) (bool, error) {
				if userID != owner {
					return false, dbaccount.ErrCrossed
				}
				return check(ctx, userID, segmentID)
			}
		},
	}
}

const invalidDraft = agent.ToolInputError("invalid rule_body or invalid_reference")

func decodeDryRunRuleArgs(args json.RawMessage) (agent.RulePreviewArgs, database.ActivityRuleFilter, error) {
	in, filter, err := agent.ParseRulePreviewArgs(args)
	if err != nil {
		return in, filter, err
	}
	if in.SampleSize == 0 {
		in.SampleSize = 50
	}
	if in.Limit == 0 {
		in.Limit = 3
	}
	if in.RuleBody != nil && validateArgs("create_automation_rule", createAutomationRuleInputSchema, in.RuleBody) != nil {
		return in, filter, invalidDraft
	}
	return in, filter, nil
}

func executeDryRunRule(ctx context.Context, deps *PreviewExecutionDeps, userID string, args json.RawMessage) (any, error) {
	if deps == nil || deps.Readonly == nil || deps.rules == nil {
		return nil, agent.ReaderUnavailableError{}
	}
	in, filter, err := decodeDryRunRuleArgs(args)
	if err != nil {
		return nil, err
	}
	db := &database.DB{ReadonlyPool: deps.Readonly}
	var result map[string]any
	err = db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
		rule, err := loadDryRunRule(ctx, tx, db, userID, in)
		if err != nil {
			return err
		}
		draft := in.RuleBody != nil
		result = map[string]any{
			"check": "conditions_only", "changes_checked": false, "target": "activity",
			"rule_id": rule.ID, "is_active": rule.IsActive,
			"filter": in.Filter, "sample_size": in.SampleSize,
		}
		rule.IsActive = true
		if !automation.CanApplyManually(rule) {
			result["reason"] = "not_manual"
			return nil
		}
		reason, err := checkSampleTargets(ctx, tx, deps.rules.segments(tx, draft), userID, rule, draft)
		if err != nil {
			return err
		}
		ids, total, err := database.ListActivityIDsForUserFiltered(ctx, tx, userID, filter, in.SampleSize)
		if err != nil {
			return err
		}
		sample := ruleSample{args: in, examples: []map[string]any{}}
		return sample.evaluate(ctx, tx, userID, rule, ids, total, reason, result)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *ruleSample) evaluate(ctx context.Context, tx pgx.Tx, userID string, rule model.AutomationRule, ids []string, total int, reason string, result map[string]any) error {
	if reason != "" {
		result["reason"] = reason
		s.skipped = len(ids)
	} else {
		if err := automation.WalkRulePreview(ctx, tx, userID, rule, ids, rules.NeedsGear(rule), s.visit); err != nil {
			return err
		}
		if err := s.addTitles(ctx, tx, userID); err != nil {
			return err
		}
	}
	s.report(result, total, len(ids))
	return nil
}

func loadDryRunRule(ctx context.Context, tx pgx.Tx, db *database.DB, userID string, in agent.RulePreviewArgs) (model.AutomationRule, error) {
	var r model.AutomationRule
	var draft *model.AutomationRuleCreate
	if in.RuleBody == nil {
		list, err := db.PreviewRulesTx(ctx, tx, userID, in.RuleID)
		if errors.Is(err, database.ErrNotFound) {
			return r, agent.ToolInputError("rule not found")
		}
		if err != nil {
			return r, err
		}
		r = list[0]
	} else {
		var err error
		draft, err = parseRuleCreate(in.RuleBody)
		if err != nil {
			return r, invalidDraft
		}
		r = ruleFromCreate(draft)
	}
	if rules.NeedsGear(r) && !agent.AccessRightsFrom(ctx).CanRead(agent.ScopeGear) {
		return r, &agent.AccessDeniedError{Tool: "dry_run_rule", Reason: agent.ToolUnavailableDisabledByUser, Areas: []agent.ReadScope{agent.ScopeGear}}
	}
	if draft != nil {
		codes, err := database.RuleTagCodes(ctx, tx, userID)
		if err != nil {
			return r, err
		}
		if normalizeAutomationRuleCreate(draft, codes) != nil {
			return r, invalidDraft
		}
		r = ruleFromCreate(draft)
		r.ID, r.UserID = "draft", userID
	}
	if r.TriggerEvent == "on_gear_usage_update" || validateAutomationTriggerEvent(r.TriggerEvent) != nil {
		return r, agent.ToolInputError("only activity rules can be checked")
	}
	return r, nil
}

func checkSampleTargets(ctx context.Context, tx pgx.Tx, segments database.SegmentCheck, userID string, r model.AutomationRule, draft bool) (string, error) {
	err := database.ValidatePreviewRuleTargets(ctx, tx, segments, userID, r)
	if err == nil && draft {
		err = database.ValidateDraftTargets(ctx, tx, userID, r)
	}
	if err == nil {
		return "", nil
	}
	validation, bad := errors.AsType[*rules.ValidationError](err)
	missing := errors.Is(err, database.ErrRuleReference) || errors.Is(err, database.ErrInvalidRuleReference)
	if draft && (missing || bad) {
		return "", invalidDraft
	}
	if missing {
		return "invalid_reference", nil
	}
	if bad {
		if validation.Code == "legacy_time_of_day" {
			return "legacy_time_of_day", nil
		}
		return "", agent.ToolInputError("invalid rule definition")
	}
	return "", err
}

type ruleSample struct {
	limited                                      bool
	args                                         agent.RulePreviewArgs
	matched, otherwise, missed, skipped, invalid int
	examples                                     []map[string]any
	ids                                          []string
}

func (s *ruleSample) visit(id string, input map[string]any, d rules.Decision) error {
	if input == nil {
		return database.ErrNotFound
	}
	switch d.Status {
	case "matched":
		s.matched++
		if d.BranchType == "else" {
			s.otherwise++
		}
		if s.matched <= s.args.Offset || len(s.examples) >= s.args.Limit {
			return nil
		}
		started, ok := input["started_at"].(time.Time)
		if !ok {
			return errors.New("missing activity start")
		}
		row := map[string]any{"activity_id": id, "day_utc": started.UTC().Format(time.DateOnly), "branch_type": d.BranchType}
		if d.BranchIndex >= 0 {
			row["branch_index"] = d.BranchIndex
		}
		const maxActions = 10
		actions := automation.PreviewActions(d, maxActions)
		if len(actions) < len(d.Actions) {
			row["actions_truncated"] = true
			s.limited = true
		}
		row["actions"] = actions
		s.examples = append(s.examples, row)
		s.ids = append(s.ids, id)
	case "no_match":
		s.missed++
	case "skipped":
		s.skipped++
	case "invalid":
		s.invalid++
	default:
		return errors.New("unexpected rule decision")
	}
	return nil
}

func (s *ruleSample) addTitles(ctx context.Context, tx pgx.Tx, userID string) error {
	if len(s.ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text,`+activityTitleSQL("a")+`,a.sport_type FROM activities a WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, userID, s.ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	names := map[string]string{}
	for rows.Next() {
		var id, sport string
		var pair []string
		if err := rows.Scan(&id, &pair, &sport); err != nil {
			return err
		}
		title := readActivityTitle(pair[0], pair[1])
		if title == "" {
			title = singleLineName(sport)
		}
		names[id] = title
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, id := range s.ids {
		title, ok := names[id]
		if !ok {
			return database.ErrNotFound
		}
		s.examples[i]["title"] = title
	}
	return nil
}

func (s *ruleSample) report(out map[string]any, total, n int) {
	out["total_activities"], out["total_evaluated"], out["scan_capped"] = total, n, total > n
	out["total_matched"], out["condition_matched"], out["else_matched"] = s.matched, s.matched-s.otherwise, s.otherwise
	out["no_match"], out["skipped"], out["invalid"] = s.missed, s.skipped, s.invalid
	if s.skipped > 0 && out["reason"] == nil {
		out["reason"] = "source_unavailable"
	}
	if s.invalid > 0 {
		out["invalid_reason"] = "invalid_definition"
	}
	out["examples"] = s.examples
	agent.RuleSamplePage(out, s.args.Offset, len(s.examples), s.matched)
	if s.limited || s.args.Offset > 0 || out["truncated"] == true {
		out["details_limited"] = true
	}
}
