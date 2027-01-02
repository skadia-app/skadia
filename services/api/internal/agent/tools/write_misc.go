package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
)

type mergeTagsArgs struct {
	SourceTagID string `json:"source_tag_id"`
	TargetTagID string `json:"target_tag_id"`
}

type ruleApplyFilter struct {
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	SportType string `json:"sport_type,omitempty"`
}

type applyAutomationRuleRetroArgs struct {
	automationRuleIDArgs
	ruleApplyFilter
}

type startRecomputeActivitiesArgs struct {
	SelectionRef string   `json:"selection_ref"`
	Scope        []string `json:"scope,omitempty"`
}

type preparedRecompute struct {
	ActivityIDs []string `json:"activity_ids"`
	Scope       []string `json:"scope"`
}

func MiscWriteTools() []*Tool {
	return []*Tool{
		MergeTagsTool(),
		ApplyAutomationRuleRetroactivelyTool(),
		StartRecomputeActivitiesTool(),
		SavePlannedRouteTool(),
	}
}

func RegisterMiscWriteTools(reg *Registry) {
	for _, tool := range MiscWriteTools() {
		reg.Register(tool)
	}
}

func MergeTagsTool() *Tool {
	return &Tool{
		Name:        "merge_tags",
		Group:       GroupAutomationTags,
		Rights:      rightsIn(agent.ScopeTags),
		ForeignText: ForeignTextNone,
		// Moves every assignment of the source tag and deletes it.
		Impact:               Impact{Objects: ObjectsMany},
		Description:          "Merge one user-owned tag into another after user confirmation.",
		ExternalDescription:  "Ask the user to let one of their tags be merged into another. Nothing changes until the user approves it in Skadia. The source tag is then deleted.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["source_tag_id","target_tag_id"],"properties":{"source_tag_id":{"type":"string","format":"uuid"},"target_tag_id":{"type":"string","format":"uuid"}},"additionalProperties":false}`),
		Permission:           PermissionWriteDestructive,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalApproval},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareMergeTags),
		PrepareWrite:         prepareMergeTags,
		SummaryParams:        []string{"already_present_assignments", "assignments", "discarded_assignments", "routes", "rules", "source", "target", "transferable_assignments", "zone_effect"},
		ExecuteWrite:         executeMergeTags,
	}
}

func ApplyAutomationRuleRetroactivelyTool() *Tool {
	return &Tool{
		Name:        "apply_automation_rule_retroactively",
		Group:       GroupAutomationTags,
		Rights:      rightsIn(agent.ScopeTags),
		ForeignText: ForeignTextNone,
		Impact:      Impact{Broad: true, Objects: ObjectsMany},
		// Follows a dry run.
		Requires:             []string{"dry_run_rule"},
		Description:          "Apply one existing automation rule to the current user's activities in a background job after confirmation. Values set by hand and removed tags stay as they are. Optionally filter by sport_type, from and to (date or RFC3339).",
		ExternalDescription:  "Ask the user to let a stored rule run over their existing activities. Nothing changes until the user approves it in Skadia. Then a background job runs, and the result names its job_id. Values set by hand and removed tags stay as they are. Optionally filter by sport_type, from and to (date or RFC3339).",
		InputSchema:          json.RawMessage(`{"type":"object","required":["rule_id"],"properties":{"rule_id":{"type":"string","format":"uuid"},"expected_version":{"type":"integer","minimum":1},"from":{"type":"string"},"to":{"type":"string"},"sport_type":{"type":"string"}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalApproval},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareApplyAutomationRuleRetroactively),
		PrepareWrite:         prepareApplyAutomationRuleRetroactively,
		SummaryParams:        []string{"rule"},
		ExecuteWrite:         executeApplyAutomationRuleRetroactively,
	}
}

const recomputeScopeSchema = `{"type": "array", "items": {"type": "string", "enum": ["gear_usage", "lift_stats"]}}`

var preparedRecomputeSchema = json.RawMessage(`{
  "type": "object",
  "properties": {"activity_ids": ` + boundActivityIDsSchema + `, "scope": ` + recomputeScopeSchema + `},
  "required": ["activity_ids", "scope"],
  "additionalProperties": false
}`)

func StartRecomputeActivitiesTool() *Tool {
	return &Tool{
		Name:        "start_recompute_activities",
		Group:       GroupActivities,
		Rights:      rightsIn(agent.ScopeActivities),
		ForeignText: ForeignTextNone,
		Impact:      Impact{Broad: true, Objects: ObjectsDynamic, CountObjects: countBoundActivities},
		// Acts on a previewed selection.
		Requires:             []string{"preview_activity_selection"},
		Input:                explained,
		Description:          "Recompute gear/lift data of previewed IDs.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["selection_ref"],"properties":{"selection_ref":{"type":"string"},"scope":` + recomputeScopeSchema + `},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Unavailable: "requires a short-lived chat reference"},
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeStartRecomputeActivities,
		SummaryParams:        []string{"count"},
		ExecuteWrite:         executeStartRecomputeActivities,
		Bound: &BoundWrite{
			Request: recomputeRequest, Prepare: prepareStartRecomputeActivities, PreparedSchema: preparedRecomputeSchema,
			Earlier: &earlierInput{Schema: earlierRecomputeSchema, Request: earlierRecomputeRequest},
		},
	}
}

func recomputeRequest(raw json.RawMessage) (json.RawMessage, error) {
	args, err := decodeRecomputeArgs(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(args)
}

func decodeRecomputeArgs(raw json.RawMessage) (args startRecomputeActivitiesArgs, err error) {
	err = json.Unmarshal(raw, &args)
	args.Scope = recomputeScope(args.Scope)
	return args, err
}

// recomputeScope treats a missing and an empty scope as the default.
func recomputeScope(scope []string) []string {
	if len(scope) == 0 {
		return []string{"gear_usage", "lift_stats"}
	}
	return scope
}

func decodeMergeTagsArgs(raw json.RawMessage) (mergeTagsArgs, error) {
	var in mergeTagsArgs
	if err := json.Unmarshal(raw, &in); err != nil {
		return in, agent.ToolInputError("Tag IDs must be UUIDs")
	}
	var err error
	in.SourceTagID, err = canonicalTagID("source_tag_id", in.SourceTagID)
	if err != nil {
		return in, err
	}
	in.TargetTagID, err = canonicalTagID("target_tag_id", in.TargetTagID)
	if err != nil {
		return in, err
	}
	if in.SourceTagID == in.TargetTagID {
		return in, agent.ToolInputError("Source and target tags must differ")
	}
	return in, nil
}

// Only fixed reasons can be shown to the model. A conflict can include private rule details.
func mergeTagRefusal(reason string) error {
	switch reason {
	case "source_is_system":
		return agent.ToolInputError("A system tag cannot be the source")
	case "rule_conflict":
		return agent.ToolInputError("An automation rule prevents this merge")
	default:
		return errors.New("tag merge blocked")
	}
}

func mergeZoneEffect(p *database.TagMergePreview) (string, string) {
	switch {
	case p.SourceHasZone && p.TargetHasZone:
		return "discard", "Keep the target zone and delete the source zone."
	case p.SourceHasZone:
		return "transfer", "Transfer the source zone to the target."
	case p.TargetHasZone:
		return "keep", "Keep the target zone."
	default:
		return "none", "Neither tag has a zone."
	}
}

func prepareMergeTags(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	args, err := decodeMergeTagsArgs(raw)
	if err != nil {
		return nil, err
	}
	preview, err := deps.DB.GetTagMergePreview(ctx, userID, args.TargetTagID, args.SourceTagID)
	if err != nil {
		return nil, err
	}
	if preview.BlockedReason != nil {
		return nil, mergeTagRefusal(*preview.BlockedReason)
	}
	source, err := deps.DB.GetTagByID(ctx, args.SourceTagID, userID)
	if err != nil || source == nil {
		return nil, errors.New("source tag not found")
	}
	target, err := deps.DB.GetTagByID(ctx, args.TargetTagID, userID)
	if err != nil || target == nil {
		return nil, errors.New("target tag not found")
	}
	pinned, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	zone, zoneText := mergeZoneEffect(preview)
	ruleCount := len(preview.AffectedRules)
	return &PreparedWrite{
		Args: pinned,
		Summary: fmt.Sprintf("Merge '%s' into '%s' and delete the source tag. Source activities (%d) · Newly tagged (%d) · Already tagged (%d) · Ineligible for their sport (%d) · Affected rules (%d) · Source route links (%d). %s",
			source.Name, target.Name, preview.ActivityAssignments, preview.TransferableAssignments, preview.AlreadyPresentAssignments, preview.DiscardedAssignments, ruleCount, preview.RouteLinks, zoneText),
		SummaryParams: map[string]any{
			"source":                      source.Name,
			"target":                      target.Name,
			"rules":                       ruleCount,
			"assignments":                 preview.ActivityAssignments,
			"transferable_assignments":    preview.TransferableAssignments,
			"already_present_assignments": preview.AlreadyPresentAssignments,
			"discarded_assignments":       preview.DiscardedAssignments,
			"routes":                      preview.RouteLinks,
			"zone_effect":                 zone,
		},
	}, nil
}

func executeMergeTags(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	args, err := decodeMergeTagsArgs(raw)
	if err != nil {
		return nil, err
	}
	res, err := deps.DB.MergeTagTxWithResult(ctx, deps.Tx, args.TargetTagID, args.SourceTagID, userID)
	if err != nil {
		if conflict, ok := errors.AsType[*database.TagMergeConflictError](err); ok {
			return nil, mergeTagRefusal(conflict.Reason)
		}
		return nil, err
	}
	if err := startTagRechecksAfterCommit(deps, res.RecheckUsers); err != nil {
		return nil, err
	}
	if len(res.AffectedIDs) > 0 {
		db := deps.DB
		reconciler := deps.ActivitySync
		if reconciler == nil {
			reconciler = &activitysync.Reconciler{DB: db}
		}
		if err := appendAfterCommit(deps, func(postCtx context.Context) {
			// Failures are logged per activity. The merge has already been saved.
			_ = reconciler.ReconcileSnapshots(postCtx, db, userID, res.AffectedIDs, res.BeforeSnapshots, activitysync.SnapshotOptions{SyncBestEfforts: true})
		}); err != nil {
			return nil, err
		}
	}
	return map[string]any{"status": "ok", "target_tag_id": res.Tag.ID, "source_tag_id": args.SourceTagID}, nil
}

var errRuleNotApplicable = errors.New("automation rule cannot be applied to activities")

func prepareApplyAutomationRuleRetroactively(ctx context.Context, deps *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	var args applyAutomationRuleRetroArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	rule, err := ownedAutomationRule(ctx, deps, userID, args.RuleID)
	if err != nil {
		return nil, err
	}
	if !automation.CanApplyManually(*rule) {
		return nil, errRuleNotApplicable
	}
	if err := requireRuleAreas(ctx, "apply_automation_rule_retroactively", *rule); err != nil {
		return nil, err
	}
	filter, err := database.ParseActivityRuleFilter(args.From, args.To, args.SportType)
	if err != nil {
		return nil, agent.ArgumentError(err)
	}
	var count int
	if err := withReadonlyUserTx(ctx, deps, userID, func(tx pgx.Tx) error {
		_, total, err := database.ListActivityIDsForUserFiltered(ctx, tx, userID, filter, 1)
		count = total
		return err
	}); err != nil {
		return nil, err
	}
	preview, err := previewRule(ctx, deps, userID, *rule, nil)
	if err != nil {
		return nil, err
	}
	preview.Filter, preview.ActivityCount = &args.ruleApplyFilter, &count
	args.ExpectedVersion = &rule.Version
	pinned, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Summary:       fmt.Sprintf("Apply rule '%s' retroactively to %d activities", rule.Name, count),
		SummaryParams: map[string]any{"rule": rule.Name}, Preview: preview, Args: pinned, ExternalScopes: ruleScopes(*rule),
	}, nil
}

func executeApplyAutomationRuleRetroactively(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var args applyAutomationRuleRetroArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	filter, err := database.ParseActivityRuleFilter(args.From, args.To, args.SportType)
	if err != nil {
		return nil, agent.ArgumentError(err)
	}
	rule, err := lockConfirmedRule(ctx, deps, userID, args.automationRuleIDArgs)
	if err != nil {
		return nil, err
	}
	if !automation.CanApplyManually(*rule) {
		return nil, errRuleNotApplicable
	}
	if err := requireRuleAreas(ctx, "apply_automation_rule_retroactively", *rule); err != nil {
		return nil, err
	}
	activityIDs, _, err := database.ListActivityIDsForUserFiltered(ctx, deps.Tx, userID, filter, 0)
	if err != nil {
		return nil, err
	}
	jobID, err := scheduleActivityJob(ctx, deps, userID, activityJob{ids: activityIDs, rule: rule, ruleRef: args.RuleID})
	if err != nil {
		return nil, err
	}
	result := map[string]any{"status": "started", "job_id": jobID, "activity_count": len(activityIDs)}
	if agent.AccessFrom(ctx).IsExternal() {
		// A stored job has not started yet. How many activities there are, the
		// person who approved it has seen.
		result = map[string]any{"status": "accepted", "job_id": jobID}
	}
	return result, nil
}

func summarizeStartRecomputeActivities(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var args preparedRecompute
	if err := decodePrepared("start_recompute_activities", preparedRecomputeSchema, raw, &args); err != nil {
		return WriteSummary{}, err
	}
	return recomputeSummary(args), nil
}

func recomputeSummary(args preparedRecompute) WriteSummary {
	return WriteSummary{
		Text:   fmt.Sprintf("Recompute %d activities (%s)", len(args.ActivityIDs), strings.Join(args.Scope, ", ")),
		Params: map[string]any{"count": len(args.ActivityIDs)},
	}
}

func prepareStartRecomputeActivities(ctx context.Context, deps *Deps, userID string, raw json.RawMessage, selection *selectionReference) (*PreparedWrite, error) {
	in, err := decodeRecomputeArgs(raw)
	if err != nil {
		return nil, err
	}
	if !selection.stored.ByID {
		return nil, agent.ToolInputError("a recompute needs a preview with explicit activity_ids")
	}
	ids, err := selection.readBound(ctx, deps, userID)
	if err != nil {
		return nil, err
	}
	bound := preparedRecompute{ActivityIDs: ids, Scope: in.Scope}
	args, err := json.Marshal(bound)
	if err != nil {
		return nil, err
	}
	preview := selection.describe(map[string]any{"activity_count": len(ids), "scope": in.Scope}, ids)
	if slices.Contains(in.Scope, "lift_stats") {
		// New lift values change the distance that counts for the gear.
		preview["gear_usage_may_change"] = true
	}
	summary := recomputeSummary(bound)
	return &PreparedWrite{Args: args, Summary: summary.Text, SummaryParams: summary.Params, Preview: preview}, nil
}

func executeStartRecomputeActivities(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var args preparedRecompute
	if err := decodePrepared("start_recompute_activities", preparedRecomputeSchema, raw, &args); err != nil {
		return nil, err
	}
	ids, err := normalizeStrictActivityIDs(args.ActivityIDs, maxBulkTagActivityIDs)
	if err != nil {
		return nil, err
	}
	// Nobody can delete one of them until the acceptance is saved.
	if err := database.HoldOwnedActivitiesTx(ctx, deps.Tx, userID, ids); err != nil {
		return nil, err
	}
	jobID, err := scheduleActivityJob(ctx, deps, userID, activityJob{ids: ids, scope: recomputeScopeSet(args.Scope)})
	if err != nil {
		return nil, err
	}
	return recomputeAccepted(jobID, len(ids)), nil
}

// recomputeAccepted says only what is saved with the change. Whether the work
// starts shows after the commit, and it can still be lost with the process. The
// ID was only assigned: a job with it may never exist.
func recomputeAccepted(jobID string, count int) map[string]any {
	return map[string]any{"status": "accepted", "job_id": jobID, "activity_count": count, "message": "Accepted for an attempt to start. This does not prove that the recompute started."}
}

func appendAfterCommit(deps *WriteExecutionDeps, fn func(context.Context)) error {
	if deps == nil || deps.AfterCommit == nil {
		return fmt.Errorf("after-commit hooks are not configured")
	}
	*deps.AfterCommit = append(*deps.AfterCommit, fn)
	return nil
}

func recomputeScopeSet(scope []string) map[string]bool {
	out := map[string]bool{}
	if len(scope) == 0 {
		out["gear_usage"] = true
		out["lift_stats"] = true
		return out
	}
	for _, item := range scope {
		if item == "gear_usage" || item == "lift_stats" {
			out[item] = true
		}
	}
	return out
}

func dedupeNonEmpty(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, value := range in {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func sampleStrings(in []string, limit int) []string {
	if len(in) <= limit {
		return append([]string(nil), in...)
	}
	return append([]string(nil), in[:limit]...)
}
