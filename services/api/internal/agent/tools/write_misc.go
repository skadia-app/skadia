package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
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

// derivedRefreshJobType is distinct from the bulk recompute type so the per-user running-job
// index of one does not drop the other.
const derivedRefreshJobType = "activity_derived_refresh"

type startRecomputeActivitiesArgs struct {
	ActivityIDs []string `json:"activity_ids"`
	Scope       []string `json:"scope,omitempty"`
}

type savePlannedRouteArgs struct {
	PreviewToken       string          `json:"preview_token"`
	Name               string          `json:"name"`
	Description        *string         `json:"description,omitempty"`
	SportType          string          `json:"sport_type"`
	SubType            *string         `json:"sub_type,omitempty"`
	IsElectric         bool            `json:"is_electric,omitempty"`
	IsIndoor           bool            `json:"is_indoor,omitempty"`
	IsVirtual          bool            `json:"is_virtual,omitempty"`
	IsCommute          bool            `json:"is_commute,omitempty"`
	Difficulty         *string         `json:"difficulty,omitempty"`
	Profile            string          `json:"profile"`
	GeometryGeoJSON    string          `json:"geometry_geojson"`
	Waypoints          json.RawMessage `json:"waypoints,omitempty"`
	Segments           json.RawMessage `json:"segments,omitempty"`
	TotalDistanceM     *float64        `json:"total_distance_m,omitempty"`
	TotalElevationGain *float64        `json:"total_elevation_gain,omitempty"`
	TotalElevationLoss *float64        `json:"total_elevation_loss,omitempty"`
	EstimatedTimeMin   *int            `json:"estimated_time_min,omitempty"`
	ElevationProfile   json.RawMessage `json:"elevation_profile,omitempty"`
	Enrichment         json.RawMessage `json:"enrichment,omitempty"`
	RoutingEngine      *string         `json:"routing_engine,omitempty"`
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
		Name:                 "merge_tags",
		Description:          "Merge one user-owned tag into another after user confirmation.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["source_tag_id","target_tag_id"],"properties":{"source_tag_id":{"type":"string","format":"uuid"},"target_tag_id":{"type":"string","format":"uuid"}},"additionalProperties":false}`),
		Permission:           PermissionWriteDestructive,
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
		Name:                 "apply_automation_rule_retroactively",
		Description:          "Apply one existing automation rule to the current user's activities in a background job after confirmation. Optionally filter by sport_type, from and to (date or RFC3339).",
		InputSchema:          json.RawMessage(`{"type":"object","required":["rule_id"],"properties":{"rule_id":{"type":"string","format":"uuid"},"expected_version":{"type":"integer","minimum":1},"from":{"type":"string"},"to":{"type":"string"},"sport_type":{"type":"string"}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       ruleSummary(prepareApplyAutomationRuleRetroactively),
		PrepareWrite:         prepareApplyAutomationRuleRetroactively,
		SummaryParams:        []string{"rule"},
		ExecuteWrite:         executeApplyAutomationRuleRetroactively,
	}
}

func StartRecomputeActivitiesTool() *Tool {
	return &Tool{
		Name:                 "start_recompute_activities",
		Description:          "Start a background recompute for concrete activity IDs. This recomputes derived gear/lift data only; it does not re-import original files.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["activity_ids"],"properties":{"activity_ids":{"type":"array","minItems":1,"maxItems":5000,"items":{"type":"string","format":"uuid"}},"scope":{"type":"array","items":{"type":"string","enum":["gear_usage","lift_stats"]}}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeStartRecomputeActivities,
		SummaryParams:        []string{"count"},
		PrepareWrite:         prepareStartRecomputeActivities,
		ExecuteWrite:         executeStartRecomputeActivities,
	}
}

func SavePlannedRouteTool() *Tool {
	return &Tool{
		Name:                 "save_planned_route",
		Description:          "Save a planned route from a previous route preview after user confirmation.",
		InputSchema:          json.RawMessage(`{"type":"object","required":["preview_token","name","sport_type","profile","geometry_geojson"],"properties":{"preview_token":{"type":"string","format":"uuid"},"name":{"type":"string","minLength":1},"description":{"type":"string"},"sport_type":{"type":"string","minLength":1},"sub_type":{"type":"string"},"is_electric":{"type":"boolean"},"is_indoor":{"type":"boolean"},"is_virtual":{"type":"boolean"},"is_commute":{"type":"boolean"},"difficulty":{"type":"string"},"profile":{"type":"string","minLength":1},"geometry_geojson":{"type":"string","maxLength":500000},"waypoints":{"type":"array"},"segments":{"type":"array"},"total_distance_m":{"type":"number"},"total_elevation_gain":{"type":"number"},"total_elevation_loss":{"type":"number"},"estimated_time_min":{"type":"integer"},"elevation_profile":{},"enrichment":{},"routing_engine":{"type":"string"}},"additionalProperties":false}`),
		Permission:           PermissionWriteSafe,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeSavePlannedRoute,
		SummaryParams:        []string{"route"},
		PrepareWrite:         prepareSavePlannedRoute,
		ExecuteWrite:         executeSavePlannedRoute,
	}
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
	if len(res.RecheckUsers) > 0 {
		db := deps.DB
		recheckUsers := append([]string(nil), res.RecheckUsers...)
		if err := appendAfterCommit(deps, func(jobCtx context.Context) {
			db.StartQueuedRecompute(jobCtx, recheckUsers...)
		}); err != nil {
			return nil, err
		}
	}
	if len(res.AffectedIDs) > 0 {
		db := deps.DB
		reconciler := deps.ActivitySync
		if reconciler == nil {
			reconciler = &activitysync.Reconciler{DB: db}
		}
		affectedIDs := append([]string(nil), res.AffectedIDs...)
		beforeSnapshots := res.BeforeSnapshots
		if err := appendAfterCommitSync(deps, func(postCtx context.Context) error {
			return reconcileMergeTagActivities(postCtx, db, reconciler, userID, affectedIDs, beforeSnapshots)
		}); err != nil {
			return nil, err
		}
	}
	return map[string]any{"status": "ok", "target_tag_id": res.Tag.ID, "source_tag_id": args.SourceTagID}, nil
}

func reconcileMergeTagActivities(
	ctx context.Context,
	db *database.DB,
	reconciler *activitysync.Reconciler,
	userID string,
	affectedIDs []string,
	beforeSnapshots map[string]*model.Activity,
) error {
	var errs []error
	for _, activityID := range affectedIDs {
		before := beforeSnapshots[activityID]
		if before == nil {
			before = beforeSnapshots[strings.ToLower(activityID)]
		}
		if before == nil {
			err := fmt.Errorf("missing before-snapshot for activity %s", activityID)
			slog.Warn("agent merge tags: missing before-snapshot for activity", "activity_id", activityID)
			errs = append(errs, err)
			continue
		}
		after, getErr := db.GetActivity(ctx, activityID)
		if getErr != nil {
			slog.Warn("agent merge tags: reload activity after tag merge failed", "activity_id", activityID, "error", getErr)
			errs = append(errs, fmt.Errorf("reload activity %s after tag merge: %w", activityID, getErr))
			continue
		}
		if after == nil || after.UserID != userID {
			slog.Warn("agent merge tags: activity missing after tag merge", "activity_id", activityID)
			errs = append(errs, fmt.Errorf("reload activity %s after tag merge: %w", activityID, database.ErrNotFound))
			continue
		}
		if _, recErr := reconciler.ReconcileAfterChange(ctx, before, after, activitysync.ReconcileOptions{
			SyncBestEfforts: true,
		}); recErr != nil {
			slog.Warn("agent merge tags: reconcile activity side effects failed", "activity_id", activityID, "error", recErr)
			errs = append(errs, fmt.Errorf("reconcile activity %s: %w", activityID, recErr))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("tags merged, but side-effect reconciliation failed: %w", err)
	}
	return nil
}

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
		return nil, fmt.Errorf("automation rule cannot be applied to activities")
	}
	filter, err := database.ParseActivityRuleFilter(args.From, args.To, args.SportType)
	if err != nil {
		return nil, err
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
		SummaryParams: map[string]any{"rule": rule.Name}, Preview: preview, Args: pinned,
	}, nil
}

func executeApplyAutomationRuleRetroactively(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var args applyAutomationRuleRetroArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	filter, err := database.ParseActivityRuleFilter(args.From, args.To, args.SportType)
	if err != nil {
		return nil, err
	}
	rule, err := lockConfirmedRule(ctx, deps, userID, args.automationRuleIDArgs)
	if err != nil {
		return nil, err
	}
	if !automation.CanApplyManually(*rule) {
		return nil, fmt.Errorf("automation rule cannot be applied to activities")
	}
	activityIDs, _, err := database.ListActivityIDsForUserFiltered(ctx, deps.Tx, userID, filter, 0)
	if err != nil {
		return nil, err
	}
	jobName := fmt.Sprintf("Apply rule '%s'", rule.Name)
	jobID, created, err := deps.DB.InsertRuleApplyJobGuardedTx(ctx, deps.Tx, userID, database.JobTypeApplyRule, &args.RuleID, &jobName, int64(len(activityIDs)))
	if err != nil {
		return nil, err
	}
	if !created {
		return nil, fmt.Errorf("rule apply already running: %s", jobID)
	}
	reconciler := deps.ActivitySync
	if reconciler == nil {
		reconciler = &activitysync.Reconciler{DB: deps.DB}
	}
	job := automation.RuleApplication{JobID: jobID, UserID: userID, IDs: activityIDs, Rules: []model.AutomationRule{*rule}, Reconciler: reconciler}
	if err := appendAfterCommit(deps, func(context.Context) { job.Start() }); err != nil {
		return nil, err
	}
	return map[string]any{"status": "started", "job_id": jobID, "activity_count": len(activityIDs)}, nil
}

func summarizeStartRecomputeActivities(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var args startRecomputeActivitiesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return WriteSummary{}, err
	}
	return recomputeSummary(len(args.ActivityIDs)), nil
}

func recomputeSummary(count int) WriteSummary {
	return WriteSummary{
		Text:   fmt.Sprintf("Recompute %d activities", count),
		Params: map[string]any{"count": count},
	}
}

func prepareStartRecomputeActivities(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (*PreparedWrite, error) {
	var args startRecomputeActivitiesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	args.ActivityIDs = dedupeNonEmpty(args.ActivityIDs)
	if len(args.ActivityIDs) == 0 {
		return nil, fmt.Errorf("activity_ids required")
	}
	if len(args.ActivityIDs) > 5000 {
		return nil, fmt.Errorf("too many activities selected: %d > 5000", len(args.ActivityIDs))
	}
	if len(args.Scope) == 0 {
		args.Scope = []string{"gear_usage", "lift_stats"}
	}
	prepared, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Summary:       recomputeSummary(len(args.ActivityIDs)).Text,
		SummaryParams: recomputeSummary(len(args.ActivityIDs)).Params,
		Preview: map[string]any{
			"kind":           "activity_recompute",
			"activity_count": len(args.ActivityIDs),
			"scope":          args.Scope,
			"sample_ids":     sampleStrings(args.ActivityIDs, 10),
		},
		Args: prepared,
	}, nil
}

func executeStartRecomputeActivities(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	var args startRecomputeActivitiesArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	if len(args.ActivityIDs) == 0 || len(args.ActivityIDs) > 5000 {
		return nil, fmt.Errorf("invalid activity selection")
	}
	for _, id := range args.ActivityIDs {
		if err := requireOwnedActivity(ctx, deps, id, userID); err != nil {
			return nil, err
		}
	}
	if running, err := deps.DB.HasRunningJob(ctx, userID, derivedRefreshJobType); err != nil {
		return nil, err
	} else if running {
		return nil, errors.New("an activity refresh is already running; try again after it has finished")
	}
	jobName := "Assistant activity recompute"
	jobID := uuid.NewString()
	db := deps.DB
	scope := recomputeScopeSet(args.Scope)
	ids := append([]string(nil), args.ActivityIDs...)
	if err := appendAfterCommit(deps, func(jobCtx context.Context) {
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
		for i, activityID := range ids {
			if scope["lift_stats"] {
				if err := db.RecomputeLiftStats(jobCtx, userID, activityID); err != nil {
					failed = true
					if errText == "" {
						errText = err.Error()
					}
				}
			}
			if scope["gear_usage"] {
				if _, err := db.RefreshGearUsageForActivityMetricChange(jobCtx, activityID, userID); err != nil {
					failed = true
					if errText == "" {
						errText = err.Error()
					}
				}
			}
			if hasJobRow && (i%20 == 0 || i == len(ids)-1) {
				_ = db.UpdateBackgroundJobProgress(jobCtx, jobID, int64(i+1))
			}
		}
		if hasJobRow {
			_ = db.CompleteBackgroundJob(jobCtx, jobID, failed, errText)
		}
	}); err != nil {
		return nil, err
	}
	return map[string]any{"status": "started", "job_id": jobID, "activity_count": len(args.ActivityIDs)}, nil
}

func summarizeSavePlannedRoute(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	var args savePlannedRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return WriteSummary{}, err
	}
	return savePlannedRouteSummary(args.Name), nil
}

func savePlannedRouteSummary(name string) WriteSummary {
	name = strings.TrimSpace(name)
	return WriteSummary{
		Text:   fmt.Sprintf("Save route '%s'", name),
		Params: map[string]any{"route": name},
	}
}

func prepareSavePlannedRoute(_ context.Context, _ *Deps, userID string, raw json.RawMessage) (*PreparedWrite, error) {
	args, err := decodeSavePlannedRouteArgs(raw)
	if err != nil {
		return nil, err
	}
	snapshot, err := verifyRoutePreviewSaveArgs(userID, args)
	if err != nil {
		return nil, err
	}
	prepared, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return &PreparedWrite{
		Summary:       savePlannedRouteSummary(args.Name).Text,
		SummaryParams: savePlannedRouteSummary(args.Name).Params,
		Preview: map[string]any{
			"kind":             "planned_route",
			"name":             args.Name,
			"sport_type":       args.SportType,
			"sub_type":         args.SubType,
			"profile":          args.Profile,
			"preview_hash":     snapshot.Hash,
			"total_distance_m": args.TotalDistanceM,
		},
		Args: prepared,
	}, nil
}

func executeSavePlannedRoute(ctx context.Context, deps *WriteExecutionDeps, userID string, raw json.RawMessage) (any, error) {
	args, err := decodeSavePlannedRouteArgs(raw)
	if err != nil {
		return nil, err
	}
	if _, err := consumeRoutePreviewSaveArgs(userID, args); err != nil {
		return nil, err
	}
	route, err := args.toPlannedRoute(userID)
	if err != nil {
		return nil, err
	}
	routeID, err := deps.DB.CreateRouteTx(ctx, deps.Tx, route)
	if err != nil {
		return nil, err
	}
	return map[string]any{"status": "ok", "route_id": routeID}, nil
}

func decodeSavePlannedRouteArgs(raw json.RawMessage) (savePlannedRouteArgs, error) {
	var args savePlannedRouteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, err
	}
	args.Name = strings.TrimSpace(args.Name)
	args.PreviewToken = strings.TrimSpace(args.PreviewToken)
	args.SportType = strings.TrimSpace(args.SportType)
	args.Profile = strings.TrimSpace(args.Profile)
	if args.PreviewToken == "" || args.Name == "" || args.SportType == "" || args.Profile == "" {
		return args, fmt.Errorf("preview_token, name, sport_type, and profile are required")
	}
	if err := validateRouteGeometry(args.GeometryGeoJSON); err != nil {
		return args, err
	}
	if len(args.Waypoints) == 0 {
		args.Waypoints = json.RawMessage(`[]`)
	}
	if len(args.Segments) == 0 {
		args.Segments = json.RawMessage(`[]`)
	}
	return args, nil
}

func (args savePlannedRouteArgs) toPlannedRoute(userID string) (*model.PlannedRoute, error) {
	var waypoints []model.RouteWaypoint
	if err := json.Unmarshal(args.Waypoints, &waypoints); err != nil {
		return nil, fmt.Errorf("decode waypoints: %w", err)
	}
	var segments []model.RouteSegment
	if err := json.Unmarshal(args.Segments, &segments); err != nil {
		return nil, fmt.Errorf("decode segments: %w", err)
	}
	return &model.PlannedRoute{
		UserID:             userID,
		Name:               args.Name,
		Description:        args.Description,
		SportType:          args.SportType,
		SubType:            args.SubType,
		IsElectric:         args.IsElectric,
		IsIndoor:           args.IsIndoor,
		IsVirtual:          args.IsVirtual,
		IsCommute:          args.IsCommute,
		Difficulty:         args.Difficulty,
		Profile:            args.Profile,
		GeometryGeoJSON:    args.GeometryGeoJSON,
		Waypoints:          waypoints,
		Segments:           segments,
		TotalDistanceM:     args.TotalDistanceM,
		TotalElevationGain: args.TotalElevationGain,
		TotalElevationLoss: args.TotalElevationLoss,
		EstimatedTimeMin:   args.EstimatedTimeMin,
		ElevationProfile:   args.ElevationProfile,
		Enrichment:         args.Enrichment,
		RoutingEngine:      args.RoutingEngine,
	}, nil
}

func appendAfterCommit(deps *WriteExecutionDeps, fn func(context.Context)) error {
	if deps == nil || deps.AfterCommit == nil {
		return fmt.Errorf("after-commit hooks are not configured")
	}
	*deps.AfterCommit = append(*deps.AfterCommit, fn)
	return nil
}

func appendAfterCommitSync(deps *WriteExecutionDeps, fn func(context.Context) error) error {
	if deps == nil || deps.AfterCommitSync == nil {
		return fmt.Errorf("synchronous after-commit hooks are not configured")
	}
	*deps.AfterCommitSync = append(*deps.AfterCommitSync, fn)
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
		out[item] = true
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
