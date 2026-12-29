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
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

func (h *Handler) ListRules(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	items, err := h.DB.ListRulesWithCounts(r.Context(), userID)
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
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", publicerr.Text(err), r.URL.Path)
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
	opts, valid := ruleApplicationOptions(w, r)
	if !valid {
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		h.previewRules(w, r, userID, "", opts)
		return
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

	h.startRuleApplication(w, r, userID, activeRules, nil, opts)
}

func ruleApplicationOptions(w http.ResponseWriter, r *http.Request) (automation.ApplyOptions, bool) {
	q := r.URL.Query()
	filter, err := database.ParseActivityRuleFilter(q.Get("from"), q.Get("to"), q.Get("sport_type"))
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return automation.ApplyOptions{}, false
	}
	return automation.ApplyOptions{Filter: filter, OverrideTagRemovals: q.Get("override_tag_removals") == "true"}, true
}

func (h *Handler) startRuleApplication(w http.ResponseWriter, r *http.Request, userID string, active []model.AutomationRule, ruleID *string, opts automation.ApplyOptions) {
	ids, _, err := database.ListActivityIDsForUserFiltered(r.Context(), h.DB.Pool, userID, opts.Filter, 0)
	if err != nil {
		httputil.WriteError(w, 500, "Internal Error", "failed to list activities", r.URL.Path)
		return
	}
	name, kind := "Apply automation rules", database.JobTypeApplyRules
	if ruleID != nil {
		name, kind = fmt.Sprintf("Apply rule '%s'", active[0].Name), database.JobTypeApplyRule
	}
	insertCtx, cancelInsert := jobInsertContext(r.Context())
	id, created, err := h.DB.InsertRuleApplyJobGuarded(insertCtx, userID, kind, ruleID, &name, int64(len(ids)))
	cancelInsert()
	if err != nil {
		slog.Error("reserve rule application", "error", err)
		httputil.WriteError(w, 500, "Internal Error", "failed to create rule job", r.URL.Path)
		return
	}
	if !created {
		httputil.WriteJSON(w, http.StatusConflict, map[string]string{"error": "rule apply already running", "job_id": id})
		return
	}
	job := automation.RuleApplication{UserID: userID, JobID: id, IDs: ids, Rules: active, Options: opts, Reconciler: h.activitySync()}
	h.goLegacyJob(r.Context(), id, kind, userID, job.Run)
	httputil.WriteJSON(w, http.StatusAccepted, map[string]string{"status": "apply rules started", "job_id": id})
}

// ApplyRulesToActivity applies automation rules and reconciles derived
// activity side effects whenever at least one committed mutation occurred.
func (h *Handler) ApplyRulesToActivity(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	_, err := h.applyRulesAndReconcile(ctx, activityID, userID, allRules, triggerEvent, automation.ApplyOptions{AllowExternal: true}, activitysync.ReconcileOptions{})
	return err
}

// ApplyRulesToActivityBatch avoids goroutine fan-out and external actions.
func (h *Handler) ApplyRulesToActivityBatch(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	_, err := h.applyRulesAndReconcile(ctx, activityID, userID, allRules, triggerEvent, automation.ApplyOptions{}, activitysync.ReconcileOptions{SyncBestEfforts: true})
	return err
}

// Retry derived writes even if a previous attempt committed the rule actions
// and failed while publishing their effects.
func (h *Handler) ReapplyRulesToActivity(ctx context.Context, activityID, userID string, allRules []model.AutomationRule, triggerEvent automation.Occasion) error {
	_, err := h.applyRulesAndReconcile(ctx, activityID, userID, allRules, triggerEvent, automation.ApplyOptions{}, activitysync.ReconcileOptions{
		SyncBestEfforts: true, ForceGroupingRefresh: true, ForceSidecarRefresh: true, ForceFilePathRefresh: true,
	})
	return err
}

// Return the committed mutation separately from any later failure. The caller
// may already own the postprocess lock, so reconciliation must not reacquire it.
func (h *Handler) applyRulesAndReconcile(
	ctx context.Context,
	activityID, userID string,
	allRules []model.AutomationRule,
	triggerEvent automation.Occasion,
	opts automation.ApplyOptions,
	syncOpts activitysync.ReconcileOptions,
) (bool, error) {
	if h.DB == nil {
		return false, errors.New("load activity before rules: database not configured")
	}
	before, err := h.DB.GetActivity(ctx, activityID)
	if err != nil {
		return false, fmt.Errorf("load activity before rules: %w", err)
	}
	if before == nil || before.UserID != userID {
		return false, database.ErrNotFound
	}
	opts.Changes = &syncOpts.RuleChanges
	var changed bool
	if len(allRules) != 0 {
		changed, err = automation.ApplyRulesToActivityWithOptions(ctx, h.DB, activityID, userID, allRules, triggerEvent, opts)
	}
	if !changed && !syncOpts.ForceSidecarRefresh && !syncOpts.ForceGroupingRefresh && !syncOpts.ForceFilePathRefresh {
		return false, err
	}

	// Earlier writes survive a later failed action or a cancelled request.
	reconcile, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	after, getErr := h.DB.GetActivity(reconcile, activityID)
	if getErr != nil {
		return changed, errors.Join(err, fmt.Errorf("reload activity after rule change: %w", getErr))
	}
	if after == nil || after.UserID != userID {
		return changed, errors.Join(err, database.ErrNotFound)
	}
	_, recErr := h.activitySync().ReconcileAfterChange(reconcile, before, after, syncOpts)
	return changed, errors.Join(err, recErr)
}

const maxSyncDryRunActivities = automation.PreviewLimit

func (h *Handler) previewRules(w http.ResponseWriter, r *http.Request, userID, id string, opts automation.ApplyOptions) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > 200 {
		limit = 50
	}
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	result, err := automation.SimulateSavedRulesWithOptions(r.Context(), h.DB, userID, id, r.URL.Query().Get("compare") == "true", offset, limit, opts)
	switch {
	case err == nil:
		httputil.WriteJSON(w, http.StatusOK, result)
	case errors.Is(err, database.ErrNotFound):
		httputil.WriteError(w, 404, "Not Found", "rule not found", r.URL.Path)
	case errors.Is(err, automation.ErrGearCompare):
		httputil.WriteError(w, 400, "Bad Request", publicerr.Text(err), r.URL.Path)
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
	opts, valid := ruleApplicationOptions(w, r)
	if !valid {
		return
	}
	if r.URL.Query().Get("dry_run") == "true" {
		h.previewRules(w, r, userID, ruleID, opts)
		return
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

	h.startRuleApplication(w, r, userID, []model.AutomationRule{*targetRule}, &ruleID, opts)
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
