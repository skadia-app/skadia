package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

var ErrRulesEnginePaused = errors.New("rules engine paused for maintenance")

// sport taxonomy cleanup rules pause
const (
	rulesEnginePauseLockNamespace = 330339
	rulesEnginePauseLockKey       = 1
)

var rulesEnginePauseProbe = probeRulesEnginePause

func probeRulesEnginePause(ctx context.Context, db *database.DB) (bool, error) {
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()

	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock_shared($1, $2)`, rulesEnginePauseLockNamespace, rulesEnginePauseLockKey).Scan(&acquired); err != nil {
		return false, err
	}
	if !acquired {
		return true, nil
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_shared($1, $2)`, rulesEnginePauseLockNamespace, rulesEnginePauseLockKey); err != nil {
		return false, err
	}
	return false, nil
}

// sendWebhookChange queues a webhook delivery for an ActivityChange with
// field=="webhook" (Value is the target URL). It never blocks rule evaluation:
// delivery, SSRF checks and error logging happen on the webhook dispatcher.
func sendWebhookChange(userID, activityID string, rule model.AutomationRule, change rules.ActivityChange) bool {
	webhookURL, ok := change.Value.(string)
	if !ok || strings.TrimSpace(webhookURL) == "" {
		slog.Debug("webhook action without URL skipped", "rule_id", rule.ID)
		return false
	}
	payload, err := json.Marshal(map[string]any{
		"activity_id": activityID,
		"rule_id":     rule.ID,
		"rule_name":   rule.Name,
	})
	if err != nil {
		slog.Warn("webhook payload", "rule_id", rule.ID, "error", err)
		return false
	}
	return defaultWebhookDispatcher.Enqueue(userID, rule.ID, webhookURL, payload)
}

// Occasion describes an invocation, independent of the trigger stored on a rule.
type Occasion string

const (
	Manual    Occasion = "manual"
	Recompute Occasion = "recompute"
	Backfill  Occasion = "backfill"
	Import    Occasion = "on_import"
	Enriched  Occasion = "on_enrichment_complete"
)

// ReachesOlderActivities reports whether a rule also applies by itself to
// activities from before it was created. System rules always do, whatever
// their setting says.
func ReachesOlderActivities(rule model.AutomationRule) bool {
	return rule.IsSystem || rule.ApplyRetroactive
}

func CanApplyManually(r model.AutomationRule) bool {
	return shouldEvaluateRule(r, string(Manual))
}

func shouldEvaluateRule(rule model.AutomationRule, triggerEvent string) bool {
	if !rule.IsActive {
		return false
	}
	if rule.SystemType != nil {
		switch *rule.SystemType {
		case "electric_sync", "virtual_sync", "indoor_sync":
			return false
		}
	}
	switch Occasion(rule.TriggerEvent) {
	case Import, Enriched:
		switch Occasion(triggerEvent) {
		case Manual, Recompute, Backfill:
			return true
		default:
			return triggerEvent == rule.TriggerEvent
		}
	case "on_manual_apply":
		return Occasion(triggerEvent) == Manual || triggerEvent == "on_manual_apply"
	}
	return false
}

// ApplyOptions controls optional behavior during a single rule run.
type ApplyOptions struct {
	Filter database.ActivityRuleFilter
	// Only the file importer can defer usage until FinishRuleGearImport.
	DeferGearTotals bool
	// External effects are opt-in and limited to fresh import phases.
	AllowExternal bool
	// OverrideTagRemovals is honored only for explicit manual runs.
	OverrideTagRemovals bool
	// OverrideManualValues lets an explicit manual run replace values set by hand.
	OverrideManualValues bool
	Changes              *database.RuleChanges
	// Unavailable are rule sources that this run must not read, in addition to
	// those stored with the activity (rule_unavailable_sources).
	Unavailable []string
}

type applyContext struct {
	templateOptions     rules.TemplateOptions
	lookup              StateLookup
	outcomes            *[]CommittedChangeOutcome
	totals              map[string]*ruleStats
	targets             map[string]error
	stats               *ruleStats
	overrideTagRemovals bool
	overrideManual      bool
	changes             *database.RuleChanges
	trigger             string
	allowExternal       bool
	deferGearTotals     bool
	unavailable         []string
}

func (ac applyContext) record(mutated bool, field string, value any) {
	if mutated && ac.outcomes != nil {
		*ac.outcomes = append(*ac.outcomes, CommittedChangeOutcome{field, value})
	}
}

// byUser reports the user's own request to apply the rules.
func (ac applyContext) byUser() bool {
	return Occasion(ac.trigger) == Manual || ac.trigger == "on_manual_apply"
}

func (ac applyContext) external() bool { return ac.allowExternal && runTaskFires(ac.trigger) }

func (ac applyContext) eligible(rule model.AutomationRule, created time.Time) bool {
	if !shouldEvaluateRule(rule, ac.trigger) {
		return false
	}
	if ac.byUser() || ReachesOlderActivities(rule) {
		return true
	}
	return !created.IsZero() && !rule.CreatedAt.IsZero() && !created.Before(rule.CreatedAt)
}

// ApplyRulesToActivity runs a new import phase or an explicit maintenance/manual invocation.
// Returns changed=true whenever at least one committed rule action or
// retraction mutated the activity, including when a later action fails.
func ApplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion) (bool, error) {
	return ApplyRulesToActivityWithOptions(ctx, db, activityID, userID, allRules, occasion, ApplyOptions{AllowExternal: true})
}

// ApplyRulesToActivityWithOptions can collect committed changes for reconciliation.
func ApplyRulesToActivityWithOptions(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion, opts ApplyOptions) (bool, error) {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{
		trigger:             string(occasion),
		deferGearTotals:     opts.DeferGearTotals,
		allowExternal:       opts.AllowExternal,
		changes:             opts.Changes,
		overrideTagRemovals: occasion == Manual && opts.OverrideTagRemovals,
		overrideManual:      occasion == Manual && opts.OverrideManualValues,
		unavailable:         opts.Unavailable,
	})
}

// ReapplyRulesToActivity handles corrections, replacements and resumed imports without external effects.
func ReapplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion) (bool, error) {
	return ApplyRulesToActivityWithOptions(ctx, db, activityID, userID, allRules, occasion, ApplyOptions{})
}

func applyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, ac applyContext) (bool, error) {
	switch Occasion(ac.trigger) {
	case Import, Enriched, Recompute, Backfill, Manual, "on_manual_apply":
	default:
		return false, errors.New("invalid rule execution occasion")
	}
	paused, err := rulesEnginePauseProbe(ctx, db)
	if err != nil {
		return false, fmt.Errorf("probe rules engine pause: %w", err)
	}
	if paused {
		return false, ErrRulesEnginePaused
	}

	actMap, err := db.GetOwnedRuleInput(ctx, userID, activityID)
	if err != nil {
		return false, err
	}
	if actMap == nil {
		return false, database.ErrNotFound
	}
	if len(ac.unavailable) > 0 {
		stored, _ := actMap["rule_unavailable_sources"].([]string)
		actMap["rule_unavailable_sources"] = slices.Concat(stored, ac.unavailable)
	}
	if ac.deferGearTotals {
		// The postprocess owner has already installed the new track. Other
		// invocations cannot use partial inputs before import completion.
		delete(actMap, "rule_pending_import")
	}
	if err := collectRecordingReads(allRules).addTo(ctx, db.Pool, userID, []string{activityID}, map[string]map[string]any{activityID: actMap}); err != nil {
		return false, err
	}
	ac.templateOptions, err = templatePreferences(ctx, db, userID)
	if err != nil {
		return false, err
	}
	return applyLoadedRules(ctx, db, activityID, userID, allRules, actMap, ac)
}

func applyLoadedRules(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, actMap map[string]any, ac applyContext) (bool, error) {
	if len(allRules) > 1 && ac.lookup.tags == nil {
		lookup, err := loadStateLookup(ctx, db.Pool, userID, true)
		if err != nil {
			return false, err
		}
		ac.lookup = lookup
	}
	state := RuleEvalState{lookup: ac.lookup, values: actMap, assigned: map[string]string{}, overrideTagRemovals: ac.overrideTagRemovals}
	var outcomes []CommittedChangeOutcome
	ac.outcomes = &outcomes
	created, _ := actMap["created_at"].(time.Time)
	anyMutated := false
	for _, rule := range allRules {
		if rule.UserID != userID {
			continue
		}
		if !ac.eligible(rule, created) {
			if shouldEvaluateRule(rule, ac.trigger) && (created.IsZero() || rule.CreatedAt.IsZero()) {
				slog.Warn("rule skipped: missing creation time", "rule_id", rule.ID, "activity_id", activityID)
			}
			continue
		}
		decision := rules.Decide(rule, actMap, ac.external())
		if decision.Status != "matched" && decision.Status != "no_match" {
			continue
		}
		ac.stats = ac.totals[rule.ID]
		if ac.stats == nil {
			ac.stats = &ruleStats{}
		}
		matched := decision.Status == "matched"
		if matched {
			ac.stats.matched++
		}
		targetErr, checked := ac.targets[rule.ID]
		if !checked {
			targetErr = database.ValidateRuleTargets(ctx, db.Pool, userID, rule)
		}
		if targetErr != nil {
			if !errors.Is(targetErr, database.ErrRuleReference) {
				return anyMutated, targetErr
			}
			ac.stats.observe([]string{"invalid_reference"}, "invalid_reference", "Rule target is unavailable")
			if ac.totals == nil {
				if err := ac.stats.publish(ctx, db, rule, userID, true); err != nil {
					return anyMutated, err
				}
			}
			continue
		}
		ac.stats.observe([]string{"invalid_reference"}, "", "")
		outcomes = outcomes[:0]
		if matched {
			mutated, err := applyChanges(ctx, db, activityID, userID, rule, decision.Actions, actMap, ac)
			anyMutated = anyMutated || mutated
			if err != nil {
				if ac.totals == nil {
					err = errors.Join(err, ac.stats.publish(ctx, db, rule, userID, false))
				}
				return anyMutated, fmt.Errorf("apply rule %s: %w", rule.ID, err)
			}
		} else if rule.IsSystem && !rule.HasBranches() {
			mutated, err := retractSystemRule(ctx, db, activityID, userID, rule, ac)
			anyMutated = anyMutated || mutated
			if err != nil {
				return anyMutated, err
			}
		}
		if ac.totals == nil {
			if err := ac.stats.publish(ctx, db, rule, userID, true); err != nil {
				return anyMutated, err
			}
		}
		// Action templates read the rule's entry snapshot. Only the next
		// rule may observe the successfully committed writes.
		for _, outcome := range outcomes {
			ApplyOutcomeToRuleState(&state, outcome)
		}
		if matched && rule.StopOnMatch {
			break
		}
	}
	return anyMutated, nil
}

// retractSystemRule undoes a default-seeded system rule on an activity that no
// longer matches. Only the canonical SystemRuleSpec (never the stored,
// user-editable rule.Actions) drives what is retracted, so a system rule can
// never be used to strip arbitrary tags. Tag retraction removes only
// rule/system/enrichment-provenance junctions; manual assignments stay, and
// boolean fields are not reset while the canonical tag is manually assigned.
// Unknown or on-demand system types are not retracted (fail closed).
func retractSystemRule(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule, ac applyContext) (bool, error) {
	if rule.SystemType == nil {
		return false, nil
	}
	spec, ok := SystemRuleSpecByType(*rule.SystemType)
	if !ok {
		return false, nil
	}
	canonicalTagID, err := db.GetSystemTagIDByCode(ctx, userID, spec.TagCode)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("resolve canonical tag: %w", err)
	}
	mutated := false
	if canonicalTagID != "" {
		applied, changed, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, "remove_tag_retract", canonicalTagID, database.RuleChangeOptions{Changes: ac.changes, OverrideManual: ac.overrideManual})
		ac.record(changed, applied.Field, applied.Value)
		mutated = mutated || changed
		if err != nil {
			return mutated, fmt.Errorf("retract system tag: %w", err)
		}
	}
	for _, action := range spec.Actions {
		write, ok := systemRuleRetraction(action)
		if !ok {
			continue
		}
		if canonicalTagID != "" {
			manual, err := db.ActivityHasManualTag(ctx, userID, activityID, canonicalTagID)
			if err != nil {
				return mutated, fmt.Errorf("check tag provenance: %w", err)
			}
			if manual {
				continue
			}
		}
		applied, changed, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, write.Field, write.Value, database.RuleChangeOptions{Changes: ac.changes, OverrideManual: ac.overrideManual})
		ac.record(changed, applied.Field, applied.Value)
		mutated = mutated || changed
		if err != nil {
			return mutated, fmt.Errorf("retract field %s: %w", write.Field, err)
		}
	}
	return mutated, nil
}

// A retraction restores counting regardless of the original direction.
func systemRuleRetraction(action map[string]any) (rules.ActivityChange, bool) {
	if action["action"] == "set_counting" {
		params, _ := action["params"].(map[string]any)
		c, ok := rules.NewCountingChange(params["areas"], true)
		return rules.ActivityChange{Field: "counting", Value: c}, ok
	}
	field, value, ok := systemRuleRetractionField(action)
	if !ok {
		return rules.ActivityChange{}, false
	}
	if c, legacy := rules.LegacyCountingChange(field, false); legacy {
		return rules.ActivityChange{Field: "counting", Value: c}, true
	}
	return rules.ActivityChange{Field: field, Value: value}, true
}

func systemRuleRetractionField(action map[string]any) (string, any, bool) {
	if action["action"] != "set_field" {
		return "", nil, false
	}
	params, _ := action["params"].(map[string]any)
	field, _ := params["field"].(string)
	value, ok := systemRuleRetractionDefault(field)
	return field, value, ok
}

func systemRuleRetractionDefault(field string) (any, bool) {
	if _, ok := rules.AllowedSetFieldBoolColumns[field]; ok {
		return false, true
	}
	return nil, false
}

// EvaluateRule returns the common matcher's decision for a complete rule.
func EvaluateRule(rule model.AutomationRule, actMap map[string]any) bool {
	return rules.Decide(rule, actMap, false).Status == "matched"
}

// applyChanges applies a set of rule actions to an activity, handling
// template resolution, notifications, webhooks, and DB changes.
//
// External actions require a new import, including its initial enrichment.
func applyChanges(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule, ruleActions []rules.Action, actMap map[string]any, ac applyContext) (changed bool, resultErr error) {
	if ac.stats == nil {
		ac.stats = &ruleStats{}
		defer func() { resultErr = errors.Join(resultErr, ac.stats.publish(ctx, db, rule, userID, false)) }()
	}
	externalTriggered := false
	defer func() {
		if changed || externalTriggered {
			ac.stats.applied++
		}
	}()
	var suppressed, applied, skipped int
	defer func() {
		slog.Debug("rule actions", "rule_id", rule.ID, "activity_id", activityID, "matched", true, "suppressed", suppressed, "applied", applied, "skipped", skipped)
	}()
	var templateInput map[string]any
	anyMutated := false
	for _, change := range rules.ActionWrites(ruleActions) {
		if !ac.external() && (change.Field == "webhook" || change.Field == "run_task" || change.Field == "notify") {
			suppressed++
			continue
		}
		val := change.Value
		_, textEdit := val.(rules.TextEdit)
		if (textEdit || change.Field == "notify" || change.Field == "set_name_template") && templateInput == nil {
			templateInput = rules.BuildTemplateContext(rule.TriggerEvent, actMap)
		}
		if textEdit || change.Field == "set_name_template" {
			target, edit := renderTextChange(change, templateInput, ac.templateOptions)
			stored, mutated, err := db.ApplyRuleText(ctx, userID, activityID, change.Field, edit, ac.changes)
			if err != nil {
				return anyMutated, err
			}
			if mutated {
				ac.record(true, target, stored)
				anyMutated = true
				applied++
			} else {
				skipped++
			}
			continue
		}
		if change.Field == "notify" {
			tmpl, _ := val.(string)
			if body := rules.RenderTemplate(tmpl, templateInput, ac.templateOptions); body != "" {
				if err := db.CreateNotificationKeyed(ctx, userID, "rule", rule.Name, body, "notifications.automation.ruleNotification", map[string]any{
					"ruleName": rule.Name,
					"message":  body,
				}); err != nil {
					return anyMutated, fmt.Errorf("notify: %w", err)
				}
				externalTriggered = true
				applied++
			}
			continue
		}
		if change.Field == "webhook" {
			const rejected = "webhook_not_queued"
			if sendWebhookChange(userID, activityID, rule, change) {
				ac.stats.observe([]string{rejected}, "", "")
				externalTriggered = true
				applied++
			} else {
				ac.stats.observe([]string{rejected}, rejected, "Webhook could not be queued")
				skipped++
			}
			continue
		}
		if change.Field == "run_task" {
			started, err := runTaskChange(ctx, db, activityID, userID, rule, change, ac)
			if err != nil {
				return anyMutated, err
			}
			if started {
				externalTriggered = true
				applied++
			} else {
				skipped++
			}
			continue
		}
		if change.Field == "gear_id" {
			gearID, _ := val.(string)
			block, err := db.PrepareRuleGearAssignment(ctx, activityID, userID, gearID)
			if err != nil {
				return anyMutated, fmt.Errorf("validate rule gear: %w", err)
			}
			if block != "" {
				skipped++
				ac.stats.observe(database.GearRuleWarnings, ruleWarningGearReferenceInvalid, fmt.Sprintf("Skipped gear %s: %s", gearID, block.Message()))
				continue
			}
			ac.stats.observe(database.GearRuleWarnings, "", "")
			// Import changes remain pending until the postprocess owner finalizes them.
			if ac.deferGearTotals {
				mutated, err := db.ApplyImportGearChange(ctx, userID, activityID, gearID)
				ac.record(mutated, change.Field, val)
				if mutated && ac.changes != nil {
					ac.changes.Sidecar = true
				}
				anyMutated = anyMutated || mutated
				if err != nil {
					return anyMutated, fmt.Errorf("apply import gear: %w", err)
				}
				applied++
				continue
			}
		}
		write, mutated, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, change.Field, val, database.RuleChangeOptions{
			Changes:             ac.changes,
			OverrideTagRemovals: ac.overrideTagRemovals,
			OverrideManual:      ac.overrideManual,
		})
		ac.record(mutated, write.Field, write.Value)
		anyMutated = anyMutated || mutated
		if err != nil {
			return anyMutated, fmt.Errorf("apply %s: %w", change.Field, err)
		}
		applied++
	}
	return anyMutated, nil
}

// recordingReads is what rules use that takes a look at the recordings. Their
// inputs are loaded without it.
type recordingReads struct {
	tracks []rules.GeofenceTrackSpec
	climbs bool
}

func collectRecordingReads(allRules []model.AutomationRule) recordingReads {
	return recordingReads{tracks: collectTrackGeofences(allRules), climbs: slices.ContainsFunc(allRules, usesClimbs)}
}

// usesClimbs reports whether a condition or a template of the rule can name a
// climb field: climb_count, climb_category_max or has_hc_climb.
func usesClimbs(r model.AutomationRule) bool {
	return slices.ContainsFunc([]json.RawMessage{r.Conditions, r.ConditionGroups, r.Branches, r.Actions},
		func(raw json.RawMessage) bool { return bytes.Contains(raw, []byte("climb")) })
}

// addTo reads with the rights of the application.
func (reads recordingReads) addTo(ctx context.Context, q database.Querier, userID string, ids []string, inputs map[string]map[string]any) error {
	if reads.climbs {
		if err := database.LeaveLiftsOutOfClimbs(ctx, q, userID, inputs); err != nil {
			return err
		}
	}
	return injectTrackSpecs(ctx, q, ids, inputs, reads.tracks)
}

// addToPreview is addTo within a preview transaction, which can have fewer rights.
func (reads recordingReads) addToPreview(ctx context.Context, tx pgx.Tx, ownClimbs OwnClimbs, userID string, ids []string, inputs map[string]map[string]any) error {
	if reads.climbs {
		if err := ownClimbs(ctx, tx, userID, inputs); err != nil {
			return err
		}
	}
	return injectTrackSpecs(ctx, tx, ids, inputs, reads.tracks)
}

// Collect only the effective representation, including inactive simulations.
func collectTrackGeofences(allRules []model.AutomationRule) []rules.GeofenceTrackSpec {
	seen := map[string]bool{}
	var geofences []rules.GeofenceTrackSpec
	for _, r := range allRules {
		for _, c := range rules.ActiveConditions(r) {
			if c.Field != "geofence" {
				continue
			}
			if spec, ok := rules.ParseGeofenceTrackSpec(c.Value); ok && !seen[spec.Key] {
				seen[spec.Key] = true
				geofences = append(geofences, spec)
			}
		}
	}
	return geofences
}

func injectTrackSpecs(ctx context.Context, q database.Querier, activityIDs []string, actMaps map[string]map[string]any, geofences []rules.GeofenceTrackSpec) error {
	for _, gf := range geofences {
		for _, id := range activityIDs {
			delete(actMaps[id], gf.Key)
		}
		results, err := database.TrackGeofenceMatches(ctx, q, activityIDs, gf)
		if err != nil {
			return fmt.Errorf("query track geofence: %w", err)
		}
		for id, hit := range results {
			if input := actMaps[id]; input != nil {
				input[gf.Key] = hit
			}
		}
	}
	return nil
}
