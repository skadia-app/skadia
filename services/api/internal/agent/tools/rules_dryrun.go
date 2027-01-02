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
    "view":{"type":"string","enum":["conditions","effects"]},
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
		Name:  "dry_run_rule",
		Group: GroupAutomationTags,
		// Evaluates free conditions over the user's activities and lists the hits.
		Rights:              rightsIn(agent.ScopeTags, agent.ScopeActivities),
		ForeignText:         ForeignTextNone,
		Input:               InputHelp{OnlyAnswer: "invalid rule preview arguments: check source, dates and limits"},
		StrictArgs:          true,
		Description:         "Test rule conditions, or a stored rule's effects if asked. Conditions: latest 50 (500 for counts). Inclusive UTC. Note local-day differences. Give scope, skips, else. No estimates. Branch +1. Pages: reset on change, never sum.",
		ExternalDescription: "Test the conditions of a rule, or the effects of a stored one if asked. Pass its rule_id from list_automation_rules, or a draft as rule_body. Conditions: latest 50 activities (500 for counts). Inclusive UTC. Note local-day differences. Give scope, skips, else. No estimates. Branch +1. Pages: reset on change, never sum.",
		InputSchema:         dryRunRuleInputSchema,
		Permission:          PermissionRead,
		AuditMode:           AuditPreview,
		Replay:              ReplayNever,
		IsUserOwned:         true,
		ExecutePreview:      executeDryRunRule,
	}
}

func RegisterRulePreviewTools(reg *Registry) { reg.Register(DryRunRuleTool()) }

// previewConnWait limits how long one rule preview waits for application
// connections while it holds its reader, which others then have to wait for.
const previewConnWait = 5 * time.Second

// rulePreviewReads answers what the restricted role cannot read. Only these
// answers cross into the tool, never the application pool.
type rulePreviewReads struct {
	segments     func(tx pgx.Tx, draft bool) database.SegmentCheck
	sources      func(ctx context.Context, includeGear bool) (automation.SimulationSources, error)
	previewReads automation.PreviewReads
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
		sources: func(ctx context.Context, includeGear bool) (automation.SimulationSources, error) {
			return automation.LoadSimulationSources(ctx, db, owner, includeGear)
		},
		previewReads: automation.PreviewReads{
			TagRemovals: func(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string][]string, error) {
				if userID != owner {
					return nil, dbaccount.ErrCrossed
				}
				return db.PreviewTagRemovals(ctx, tx, userID, ids)
			},
			OwnClimbs: func(ctx context.Context, tx pgx.Tx, userID string, inputs map[string]map[string]any) error {
				if userID != owner {
					return dbaccount.ErrCrossed
				}
				return db.PreviewOwnClimbs(ctx, tx, userID, inputs)
			},
		},
	}
}

const invalidDraft = agent.ToolInputError("invalid rule_body or invalid_reference")

func decodeDryRunRuleArgs(args json.RawMessage) (agent.RulePreviewArgs, database.ActivityRuleFilter, error) {
	in, filter, err := agent.ParseRulePreviewArgs(args)
	if err != nil {
		return in, filter, err
	}
	if in.View == agent.RuleViewEffects {
		in.SampleSize = automation.PreviewLimit
	}
	if in.SampleSize == 0 {
		in.SampleSize = 50
	}
	if in.Limit == 0 {
		in.Limit = 3
	}
	if in.RuleBody != nil && validateArgs("create_automation_rule", InputHelp{}, createAutomationRuleInputSchema, in.RuleBody) != nil {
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
	var sources automation.SimulationSources
	if in.View == agent.RuleViewEffects {
		// Runs before the reader is held. A rule that depends on gear is
		// refused below if the right is missing.
		if sources, err = deps.rules.sources(ctx, agent.AccessRightsFrom(ctx).CanRead(agent.ScopeGear)); err != nil {
			return nil, err
		}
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
		if in.View == agent.RuleViewEffects {
			result = effectsHeader(rule, in)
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
		if in.View == agent.RuleViewEffects {
			effects, err := automation.SimulateRuleEffects(ctx, tx, userID, rule, sources, deps.rules.previewReads, automation.RuleEffectOptions{
				Filter: filter, Offset: in.Offset, Limit: in.Limit, Uncheckable: reason,
			})
			if err != nil {
				return err
			}
			return reportRuleEffects(ctx, tx, userID, in, reason, effects, result)
		}
		sample := ruleSample{args: in, page: newExampleRows()}
		return sample.evaluate(ctx, tx, userID, deps.rules.previewReads.OwnClimbs, rule, filter, reason, result)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *ruleSample) evaluate(ctx context.Context, tx pgx.Tx, userID string, ownClimbs automation.OwnClimbs, rule model.AutomationRule, filter database.ActivityRuleFilter, reason string, result map[string]any) error {
	ids, total, err := database.ListActivityIDsForUserFiltered(ctx, tx, userID, filter, s.args.SampleSize)
	if err != nil {
		return err
	}
	if reason != "" {
		s.decisions.Skipped = len(ids)
	} else {
		if err := automation.WalkRulePreview(ctx, tx, userID, rule, ids, rules.NeedsGear(rule), ownClimbs, s.visit); err != nil {
			return err
		}
		if err := s.page.addTitles(ctx, tx, userID); err != nil {
			return err
		}
	}
	reportRuleDecisions(result, reason, s.decisions, total, len(ids))
	s.page.report(result, s.args.Offset, s.decisions.Matched)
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
	_, bad := errors.AsType[*rules.ValidationError](err)
	missing := errors.Is(err, database.ErrRuleReference) || errors.Is(err, database.ErrInvalidRuleReference)
	if draft && (missing || bad) {
		return "", invalidDraft
	}
	if missing {
		return "invalid_reference", nil
	}
	if bad {
		if rules.OnlyLegacyTimes(r) {
			return "legacy_time_of_day", nil
		}
		return "", agent.ToolInputError("invalid rule definition")
	}
	return "", err
}

type ruleSample struct {
	args      agent.RulePreviewArgs
	decisions automation.DecisionCounts
	page      exampleRows
}

func (s *ruleSample) visit(id string, input map[string]any, d rules.Decision) error {
	if input == nil {
		return database.ErrNotFound
	}
	s.decisions.Add(d)
	if d.Status != "matched" || s.decisions.Matched <= s.args.Offset || len(s.page.examples) >= s.args.Limit {
		return nil
	}
	started, ok := input["started_at"].(time.Time)
	if !ok {
		return errors.New("missing activity start")
	}
	row := s.page.add(id, started, d)
	actions := automation.PreviewActions(d, maxExampleActions)
	if len(actions) < len(d.Actions) {
		row["actions_truncated"] = true
		s.page.limited = true
	}
	row["actions"] = actions
	return nil
}

// effectsHeader names the rule as it is stored. The simulation treats an
// inactive one as if it were switched on.
func effectsHeader(rule model.AutomationRule, in agent.RulePreviewArgs) map[string]any {
	out := map[string]any{
		"check": agent.RuleEffectsCheck, "target": "activity",
		"rule_id": rule.ID, "rule_version": rule.Version, "is_active": rule.IsActive,
		"filter": in.Filter, "keeps_removed_tags": true,
		"note": "total_matches includes held-back and unchanged actions; total_executable: something could run. Removals and kept values count actions. Actions may undo each other.",
	}
	if !rule.IsActive {
		out["assumes_active"] = true
	}
	return out
}

func reportRuleEffects(ctx context.Context, tx pgx.Tx, userID string, in agent.RulePreviewArgs, reason string, e automation.RuleEffects, out map[string]any) error {
	page := newExampleRows()
	for _, x := range e.Examples {
		row := page.add(x.ActivityID, x.StartedAt, x.Decision)
		if len(x.Effects) > maxExampleActions {
			// A part of the list could hide the one action that can run.
			row["effects_truncated"], row["effects_total"], row["effects_executable"] = true, len(x.Effects), x.Executable()
			page.limited = true
			continue
		}
		for i := range x.Effects {
			x.Effects[i].Tag = singleLineName(x.Effects[i].Tag)
		}
		row["effects"] = x.Effects
	}
	if err := page.addTitles(ctx, tx, userID); err != nil {
		return err
	}
	reportRuleDecisions(out, reason, e.Decisions, e.Selected, e.Evaluated)
	out["total_matches"], out["total_executable"] = e.Reported, e.Executable
	out["suppressed_tag_removals_total"] = e.SuppressedTagRemovals
	out["suppressed_tag_removal_activities_total"] = e.SuppressedTagRemovalActivities
	out["kept_manual_values_total"] = e.KeptManualValues
	page.report(out, in.Offset, e.Reported)
	return nil
}

// reportRuleDecisions covers all evaluated activities, not only the examples.
func reportRuleDecisions(out map[string]any, reason string, d automation.DecisionCounts, total, evaluated int) {
	out["total_activities"], out["total_evaluated"], out["scan_capped"] = total, evaluated, total > evaluated
	out["total_matched"], out["condition_matched"], out["else_matched"] = d.Matched, d.Matched-d.Otherwise, d.Otherwise
	out["no_match"], out["skipped"], out["invalid"] = d.Missed, d.Skipped, d.Invalid
	if reason == "" && d.Skipped > 0 {
		reason = "source_unavailable"
	}
	if reason != "" {
		out["reason"] = reason
	}
	if d.Invalid > 0 {
		out["invalid_reason"] = "invalid_definition"
	}
}

const maxExampleActions = 10

// exampleRows holds the activities a rule preview names.
type exampleRows struct {
	limited  bool // an example leaves something out
	examples []map[string]any
	ids      []string
}

func newExampleRows() exampleRows { return exampleRows{examples: []map[string]any{}} }

func (p *exampleRows) add(id string, started time.Time, d rules.Decision) map[string]any {
	row := map[string]any{"activity_id": id}
	if !started.IsZero() {
		row["day_utc"] = started.UTC().Format(time.DateOnly)
	}
	if d.BranchType != "" {
		row["branch_type"] = d.BranchType
	}
	if d.BranchIndex >= 0 {
		row["branch_index"] = d.BranchIndex
	}
	p.examples = append(p.examples, row)
	p.ids = append(p.ids, id)
	return row
}

func (p *exampleRows) addTitles(ctx context.Context, tx pgx.Tx, userID string) error {
	if len(p.ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT a.id::text,`+activityTitleSQL("a")+`,a.sport_type FROM activities a WHERE a.user_id=$1 AND a.id=ANY($2::uuid[])`, userID, p.ids)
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
	for i, id := range p.ids {
		title, ok := names[id]
		if !ok {
			return database.ErrNotFound
		}
		p.examples[i]["title"] = title
	}
	return nil
}

func (p *exampleRows) report(out map[string]any, offset, total int) {
	out["examples"] = p.examples
	agent.RuleSamplePage(out, offset, len(p.examples), total)
	if p.limited || offset > 0 || out["truncated"] == true {
		out["details_limited"] = true
	}
}
