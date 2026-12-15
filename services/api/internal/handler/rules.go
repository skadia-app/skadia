package handler

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func (h *Handler) ListRules(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	items, err := h.DB.ListRules(r.Context(), userID)
	if err != nil {
		slog.Error("list rules failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list rules", r.URL.Path)
		return
	}

	for i := range items {
		rule := &items[i]
		err := database.ValidateRuleTargets(r.Context(), h.DB.Pool, userID, *rule)
		if e, ok := errors.AsType[*rules.ValidationError](err); ok {
			rule.ValidationWarnings = []model.RuleDiagnostic{{Path: e.Path, Code: e.Code}}
		} else if errors.Is(err, database.ErrRuleReference) {
			rule.ValidationWarnings = []model.RuleDiagnostic{{Path: "conditions", Code: "invalid_reference"}}
		} else if err != nil {
			httputil.WriteError(w, 500, "Internal Error", "failed to validate rules", r.URL.Path)
			return
		} else if rule.TriggerEvent == "on_manual_apply" {
			copy := *rule
			if e, ok := errors.AsType[*rules.ValidationError](rules.NormalizeRule(&copy, nil)); ok && e.Code == "action_trigger" {
				rule.ValidationWarnings = []model.RuleDiagnostic{{Path: e.Path, Code: "external_suppressed"}}
			}
		}
	}
	httputil.WriteJSON(w, http.StatusOK, items)
}

func writeVersionedRule(w http.ResponseWriter, status int, rule *model.AutomationRule) {
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(rule.Version)))
	httputil.WriteJSON(w, status, rule)
}

func (h *Handler) GetRule(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	rule, err := h.DB.GetRule(r.Context(), chi.URLParam(r, "id"), userID)
	if err != nil {
		slog.Error("get rule failed", "error", err)
		httputil.WriteError(w, 500, "Internal Error", "failed to get rule", r.URL.Path)
		return
	}
	if rule == nil {
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
		return
	}
	writeVersionedRule(w, http.StatusOK, rule)
}

func (h *Handler) CreateRule(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	create, ok := httputil.DecodeJSON[model.AutomationRuleCreate](w, r)
	if !ok {
		return
	}
	if create.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if err := rewriteCreateRuleSportTaxonomy(&create); err != nil {
		writeRuleSaveError(w, r, rules.MarkSportTaxonomyValidationError(err))
		return
	}
	rule, err := h.DB.CreateRule(r.Context(), userID, &create)
	if err != nil {
		if writeRuleSaveError(w, r, err) {
			return
		}
		slog.Error("create rule failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create rule", r.URL.Path)
		return
	}

	writeVersionedRule(w, http.StatusCreated, rule)
}

func (h *Handler) UpdateRule(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	update, ok := httputil.DecodeJSON[model.AutomationRuleUpdate](w, r)
	if !ok {
		return
	}
	headerVersion, state := parseIfMatchVersion(strings.Join(r.Header.Values("If-Match"), ","))
	if state == ifMatchMalformed || headerVersion > math.MaxInt || (update.ExpectedVersion != nil && *update.ExpectedVersion <= 0) {
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "version", Code: "invalid_version"})
		return
	}
	if state == ifMatchValid {
		version := int(headerVersion)
		if update.ExpectedVersion != nil && *update.ExpectedVersion != version {
			httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "version", Code: "conflicting_version_constraint"})
			return
		}
		update.ExpectedVersion = &version
	} else if update.ExpectedVersion == nil {
		slog.Warn("updating automation rule without version constraint")
	}

	rule, err := h.DB.UpdateRule(r.Context(), id, userID, &update)
	if errors.Is(err, database.ErrRuleVersionMismatch) {
		if state == ifMatchValid {
			writeVersionedRule(w, http.StatusPreconditionFailed, rule)
		} else {
			w.Header().Set("ETag", strconv.Quote(strconv.Itoa(rule.Version)))
			httputil.WriteJSON(w, http.StatusConflict, map[string]any{
				"code": "version_conflict", "message": "Rule has changed", "rule": rule,
			})
		}
		return
	}
	if err != nil {
		if err.Error() == "this system rule is read-only" {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "this system rule is read-only", r.URL.Path)
			return
		}
		if writeRuleSaveError(w, r, err) {
			return
		}
		slog.Error("update rule failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update rule", r.URL.Path)
		return
	}
	if rule == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "rule not found", r.URL.Path)
		return
	}

	writeVersionedRule(w, http.StatusOK, rule)
}

func rewriteCreateRuleSportTaxonomy(create *model.AutomationRuleCreate) error {
	rewritten, _, err := rules.NormalizeAndValidateSportTaxonomyRuleJSON(rules.SportTaxonomyRuleJSON{
		ConditionsLogic: create.ConditionsLogic,
		Conditions:      create.Conditions,
		ConditionGroups: create.ConditionGroups,
		Branches:        create.Branches,
		Actions:         create.Actions,
	})
	if err != nil {
		return err
	}
	create.Conditions = rewritten.Conditions
	create.ConditionGroups = rewritten.ConditionGroups
	create.Branches = rewritten.Branches
	create.Actions = rewritten.Actions
	return nil
}

// writeRuleSaveError maps rule validation errors from the database layer to
// 400/403 responses. It reports false for errors it does not handle.
func writeRuleSaveError(w http.ResponseWriter, r *http.Request, err error) bool {
	if invalid, ok := errors.AsType[*rules.ValidationError](err); ok {
		httputil.WriteJSON(w, http.StatusBadRequest, invalid)
		return true
	}
	switch {
	case errors.Is(err, database.ErrRuleReference):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "conditions", Code: "invalid_reference"})
		return true
	case errors.Is(err, database.ErrSystemRuleActionsImmutable):
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", err.Error(), r.URL.Path)
		return true
	case errors.Is(err, rules.ErrMixedSportConditions):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "conditions", Code: "mixed_sport_conditions"})
		return true
	case errors.Is(err, database.ErrInvalidRuleSchedule):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "actions", Code: "invalid_task_schedule"})
		return true
	case rules.IsSportTaxonomyValidationError(err), errors.Is(err, rules.ErrInvalidConditionValue):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "conditions", Code: "invalid_value"})
		return true
	case errors.Is(err, rules.ErrWebhookLimitExceeded):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "actions", Code: "webhook_limit"})
		return true
	case errors.Is(err, database.ErrInvalidRuleReference):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "actions", Code: "invalid_reference"})
		return true
	case errors.Is(err, rules.ErrInvalidActionParams):
		httputil.WriteJSON(w, http.StatusBadRequest, model.RuleDiagnostic{Path: "actions", Code: "invalid_params"})
		return true
	}
	return false
}

func (h *Handler) DeleteRule(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	if err := h.DB.DeleteRule(r.Context(), id, userID); err != nil {
		if err.Error() == "rule not found" {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "rule not found", r.URL.Path)
			return
		}
		if err.Error() == "system rules cannot be deleted" {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "system rules cannot be deleted", r.URL.Path)
			return
		}
		slog.Error("delete rule failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete rule", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ApplyRules evaluates all manually applicable automation rules across the user's activities.
// POST /api/v1/automation-rules/apply?dry_run=true|false&compare=true|false&override_tag_removals=true|false
func (h *Handler) ApplyRules(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	if r.URL.Query().Get("compare") == "true" && r.URL.Query().Get("dry_run") != "true" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "compare requires dry_run", r.URL.Path)
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		h.previewRules(w, r, userID, "")
		return
	}
	opts := automation.ApplyOptions{
		OverrideTagRemovals: r.URL.Query().Get("override_tag_removals") == "true",
	}

	// Load all active rules upfront (fast, no heavy work in the request goroutine).
	allRules, err := h.DB.ListRules(r.Context(), userID)
	if err != nil {
		slog.Error("apply rules: list failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list rules", r.URL.Path)
		return
	}

	var activeRules []model.AutomationRule
	for _, rule := range allRules {
		if automation.CanApplyManually(rule) {
			activeRules = append(activeRules, rule)
		}
	}

	if len(activeRules) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{
			"job_id":   nil,
			"applied":  0,
			"affected": 0,
		})
		return
	}

	// Load activity IDs to know the total for the progress counter.
	activityIDs, err := h.DB.ListActivityIDsForUser(r.Context(), userID)
	if err != nil {
		slog.Error("apply rules: list activities failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	// Create a background job record so the UI can track progress.
	jobName := "Automation rules"
	jobID, created, err := h.DB.InsertRuleApplyJobGuarded(r.Context(), userID, "apply_rules", nil, &jobName, int64(len(activityIDs)))
	if err != nil {
		slog.Error("apply rules: failed to insert background job", "error", err)
		httputil.WriteError(w, 500, "Internal Error", "failed to create rule job", r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{"error": "rule apply already running", "job_id": jobID})
		return
	}

	// All heavy processing happens in a goroutine; we return 202 immediately.
	go func() {
		ctx := context.Background()
		failed := false
		errText := ""
		pausedCount := 0

		for i, activityID := range activityIDs {
			if err := h.applyRulesToActivityWithSync(ctx, activityID, userID, activeRules, automation.Manual, true, false, opts); err != nil {
				if errors.Is(err, automation.ErrRulesEnginePaused) {
					pausedCount++
					failed = true
					if errText == "" {
						errText = err.Error()
					}
					slog.Warn("apply rules skipped because rules engine is paused", "activity_id", activityID, "error", err)
				} else {
					failed = true
					if errText == "" {
						errText = fmt.Sprintf("activity %s: %v", activityID, err)
					}
					slog.Warn("apply rules to activity", "activity_id", activityID, "error", err)
				}
			}

			if i%10 == 0 || i == len(activityIDs)-1 {
				if err := h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i+1)); err != nil {
					slog.Warn("apply rules: update progress", "job_id", jobID, "error", err)
				}
			}
		}

		slog.Info("apply rules: done", "user_id", userID, "total", len(activityIDs), "paused_skipped", pausedCount)

		if jobID != "" {
			if err := h.DB.CompleteBackgroundJob(ctx, jobID, failed, errText); err != nil {
				slog.Warn("apply rules: complete job failed", "job_id", jobID, "error", err)
			}
		}
	}()

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "apply rules started",
		"job_id": jobID,
	})
}

// ApplyRulesToActivity applies automation rules and reconciles derived
// activity side effects whenever at least one committed mutation occurred.
func (h *Handler) ApplyRulesToActivity(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	return h.applyRulesToActivityWithSync(ctx, activityID, userID, allRules, triggerEvent, false, false, automation.ApplyOptions{})
}

// ApplyRulesToActivityBatch applies automation rules in a batch/loop context
// with synchronous best-effort recomputation to avoid goroutine fan-out.
func (h *Handler) ApplyRulesToActivityBatch(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	return h.applyRulesToActivityWithSync(ctx, activityID, userID, allRules, triggerEvent, true, false, automation.ApplyOptions{})
}

// ReapplyRulesToActivity re-applies automation rules without external actions
// after a lift correction. Retry derived writes even if a previous attempt
// committed the rule actions and failed while publishing their effects.
func (h *Handler) ReapplyRulesToActivity(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	return h.applyRulesToActivityWithSync(ctx, activityID, userID, allRules, triggerEvent, false, true, automation.ApplyOptions{})
}

func (h *Handler) applyRulesToActivityWithSync(
	ctx context.Context,
	activityID, userID string,
	allRules []model.AutomationRule,
	triggerEvent automation.Occasion,
	syncBestEfforts bool,
	reapply bool,
	opts automation.ApplyOptions,
) error {
	if h.DB == nil {
		return errors.New("load activity before rules: database not configured")
	}
	before, beforeErr := h.DB.GetActivity(ctx, activityID)
	if beforeErr != nil {
		return fmt.Errorf("load activity before rules: %w", beforeErr)
	}
	if before == nil || before.UserID != userID {
		return database.ErrNotFound
	}
	var (
		changed bool
		err     error
	)
	var changes database.RuleChanges
	opts.Changes = &changes
	if reapply {
		changed, err = automation.ReapplyRulesToActivity(ctx, h.DB, activityID, userID, allRules, triggerEvent)
	} else {
		changed, err = automation.ApplyRulesToActivityWithOptions(ctx, h.DB, activityID, userID, allRules, triggerEvent, opts)
	}
	var reconcileErr error
	if changed || (reapply && err == nil) {
		after, getErr := h.DB.GetActivity(ctx, activityID)
		if getErr != nil {
			reconcileErr = fmt.Errorf("reload activity after rule change: %w", getErr)
		} else if after == nil || after.UserID != userID {
			reconcileErr = fmt.Errorf("reload activity after rule change: %w", database.ErrNotFound)
		} else if _, recErr := h.activitySync().ReconcileAfterChange(ctx, before, after, activitysync.ReconcileOptions{
			RuleChanges:          changes,
			SyncBestEfforts:      syncBestEfforts || reapply,
			ForceGroupingRefresh: reapply,
			ForceSidecarRefresh:  reapply,
			ForceFilePathRefresh: reapply,
		}); recErr != nil {
			reconcileErr = fmt.Errorf("reconcile activity side effects: %w", recErr)
		}
	}
	return errors.Join(err, reconcileErr)
}

const maxSyncDryRunActivities = automation.PreviewLimit

func (h *Handler) previewRules(w http.ResponseWriter, r *http.Request, userID, id string) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > 200 {
		limit = 50
	}
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	opts := automation.ApplyOptions{
		OverrideTagRemovals: r.URL.Query().Get("override_tag_removals") == "true",
	}
	result, err := automation.SimulateSavedRulesWithOptions(r.Context(), h.DB, userID, id, r.URL.Query().Get("compare") == "true", offset, limit, opts)
	switch {
	case err == nil:
		httputil.WriteJSON(w, http.StatusOK, result)
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
	case errors.Is(err, automation.ErrGearCompare):
		httputil.WriteError(w, 400, "Bad Request", err.Error(), r.URL.Path)
	default:
		slog.Error("preview rules", "error", err)
		httputil.WriteError(w, 500, "Internal Error", "failed to preview rules", r.URL.Path)
	}
}

// ApplySingleRule evaluates a single rule against all activities for the user.
// POST /api/v1/automation-rules/{id}/apply?dry_run=true|false&compare=true|false&override_tag_removals=true|false
func (h *Handler) ApplySingleRule(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ruleID := chi.URLParam(r, "id")
	if r.URL.Query().Get("compare") == "true" && r.URL.Query().Get("dry_run") != "true" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "compare requires dry_run", r.URL.Path)
		return
	}
	if _, err := uuid.Parse(ruleID); err != nil {
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		h.previewRules(w, r, userID, ruleID)
		return
	}
	opts := automation.ApplyOptions{
		OverrideTagRemovals: r.URL.Query().Get("override_tag_removals") == "true",
	}
	targetRule, err := h.DB.GetRule(r.Context(), ruleID, userID)
	if err != nil {
		httputil.WriteError(w, 500, "Internal Error", "failed to load rule", r.URL.Path)
		return
	}
	if targetRule == nil {
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
		return
	}
	if targetRule.TriggerEvent == "on_gear_usage_update" {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "gear rules run automatically on usage changes", r.URL.Path)
		return
	}
	if !targetRule.IsActive {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "cannot apply an inactive rule", r.URL.Path)
		return
	}
	if isReadonlySyncSystemRule(targetRule.SystemType) {
		httputil.WriteError(w, http.StatusConflict, "Conflict", "system sync rules are managed automatically", r.URL.Path)
		return
	}

	actIDs, err := h.DB.ListActivityIDsForUser(r.Context(), userID)
	if err != nil {
		slog.Error("apply single rule: list activities", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}

	jobName := fmt.Sprintf("Regel '%s' anwenden", targetRule.Name)
	jobID, created, err := h.DB.InsertRuleApplyJobGuarded(r.Context(), userID, "rule_apply", &ruleID, &jobName, int64(len(actIDs)))
	if err != nil {
		slog.Error("apply single rule: insert job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create job", r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{"error": "rule apply already running", "job_id": jobID})
		return
	}
	rule := *targetRule
	go func() {
		ctx := context.Background()
		applyErr := h.applySingleRuleToAll(ctx, userID, rule, jobID, opts)
		failed := applyErr != nil
		errText := ""
		if applyErr != nil {
			errText = applyErr.Error()
		}
		if err := h.DB.CompleteBackgroundJob(ctx, jobID, failed, errText); err != nil {
			slog.Warn("apply single rule: complete job", "job_id", jobID, "error", err)
		}
	}()

	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

// isReadonlySyncSystemRule reports whether systemType is one of the
// trigger-managed sync rules that have no actions to apply.
func isReadonlySyncSystemRule(systemType *string) bool {
	if systemType == nil {
		return false
	}
	switch *systemType {
	case "electric_sync", "virtual_sync", "indoor_sync":
		return true
	}
	return false
}

func (h *Handler) applySingleRuleToAll(ctx context.Context, userID string, rule model.AutomationRule, jobID string, opts automation.ApplyOptions) error {
	actIDs, err := h.DB.ListActivityIDsForUser(ctx, userID)
	if err != nil {
		return err
	}
	singleRule := []model.AutomationRule{rule}
	var errorCount int
	var pausedCount int
	var firstFailedID string
	var firstFailedErr error
	for i, actID := range actIDs {
		if err := h.applyRulesToActivityWithSync(ctx, actID, userID, singleRule, automation.Manual, true, false, opts); err != nil {
			if errors.Is(err, automation.ErrRulesEnginePaused) {
				pausedCount++
				slog.Warn("apply single rule skipped because rules engine is paused", "activity_id", actID, "rule_id", rule.ID, "error", err)
			} else {
				errorCount++
				if firstFailedID == "" {
					firstFailedID = actID
					firstFailedErr = err
				}
				slog.Warn("apply single rule to activity", "activity_id", actID, "rule_id", rule.ID, "error", err)
			}
		}
		if i%50 == 0 || i == len(actIDs)-1 {
			if err := h.DB.UpdateBackgroundJobProgress(ctx, jobID, int64(i+1)); err != nil {
				slog.Warn("apply single rule: update progress", "job_id", jobID, "error", err)
			}
		}
	}
	slog.Info("apply single rule: done", "user_id", userID, "rule_id", rule.ID, "total", len(actIDs), "errors", errorCount, "paused_skipped", pausedCount)
	if pausedCount > 0 {
		return automation.ErrRulesEnginePaused
	}
	if errorCount > 0 {
		return fmt.Errorf("%d errors processing %d activities (first failure: activity %s: %w)", errorCount, len(actIDs), firstFailedID, firstFailedErr)
	}
	return nil
}

func (h *Handler) SetGearDelivery(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	in, ok := httputil.DecodeJSON[struct {
		Enabled *bool  `json:"enabled"`
		Digest  string `json:"definition_digest"`
	}](w, r)
	if !ok {
		return
	}
	if _, err := uuid.Parse(chi.URLParam(r, "id")); err != nil {
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
		return
	}
	_, decodeErr := hex.DecodeString(in.Digest)
	if in.Enabled == nil || (*in.Enabled && (len(in.Digest) != 64 || decodeErr != nil)) {
		httputil.WriteError(w, 400, "Bad Request", "invalid delivery confirmation", r.URL.Path)
		return
	}
	err := h.DB.SetGearDelivery(r.Context(), userID, chi.URLParam(r, "id"), *in.Enabled, in.Digest)
	switch {
	case err == nil:
		httputil.WriteJSON(w, 200, map[string]bool{"delivery_enabled": *in.Enabled})
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
	case errors.Is(err, database.ErrGearDefinitionChanged):
		httputil.WriteError(w, 409, "Conflict", "review the saved gear rule again", r.URL.Path)
	default:
		if !writeRuleSaveError(w, r, err) {
			httputil.WriteError(w, 500, "Internal Error", "failed to change delivery", r.URL.Path)
		}
	}
}
