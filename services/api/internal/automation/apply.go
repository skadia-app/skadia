package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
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
	// OverrideTagRemovals is honored only for explicit manual runs.
	OverrideTagRemovals bool
	Changes             *database.RuleChanges
}

type applyContext struct {
	lookup              StateLookup
	outcomes            *[]CommittedChangeOutcome
	totals              map[string]*ruleStats
	targets             map[string]error
	stats               *ruleStats
	overrideTagRemovals bool
	changes             *database.RuleChanges
	trigger             string
	reapply             bool
	importing           bool
}

func (ac applyContext) record(mutated bool, field string, value any) {
	if mutated && ac.outcomes != nil {
		*ac.outcomes = append(*ac.outcomes, CommittedChangeOutcome{field, value})
	}
}

func (ac applyContext) external() bool { return !ac.reapply && runTaskFires(ac.trigger) }

func (ac applyContext) eligible(rule model.AutomationRule, created time.Time) bool {
	if !shouldEvaluateRule(rule, ac.trigger) {
		return false
	}
	if Occasion(ac.trigger) == Manual || ac.trigger == "on_manual_apply" || rule.IsSystem || rule.ApplyRetroactive {
		return true
	}
	return !created.IsZero() && !rule.CreatedAt.IsZero() && !created.Before(rule.CreatedAt)
}

// ApplyRulesToActivity runs a new import phase or an explicit maintenance/manual invocation.
// Returns changed=true whenever at least one committed rule action or
// retraction mutated the activity, including when a later action fails.
func ApplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion) (bool, error) {
	return ApplyRulesToActivityWithOptions(ctx, db, activityID, userID, allRules, occasion, ApplyOptions{})
}

// ApplyRulesToActivityWithOptions can collect committed changes for reconciliation.
func ApplyRulesToActivityWithOptions(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion, opts ApplyOptions) (bool, error) {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{
		trigger:             string(occasion),
		importing:           occasion == Import || occasion == Enriched,
		changes:             opts.Changes,
		overrideTagRemovals: occasion == Manual && opts.OverrideTagRemovals,
	})
}

// ReprocessImport uses pending gear totals but suppresses external actions.
func ReprocessImport(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion) (bool, error) {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{trigger: string(occasion), reapply: true, importing: true})
}

// ReapplyRulesToActivity handles corrections, replacements and resumed imports without external effects.
func ReapplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, occasion Occasion) (bool, error) {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{trigger: string(occasion), reapply: true})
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
	if ac.importing {
		// The postprocess owner has already installed the new track. Other
		// invocations cannot use partial inputs before import completion.
		delete(actMap, "rule_pending_import")
	}
	injectTrackGeofenceResults(ctx, db, activityID, actMap, allRules)
	return applyLoadedRules(ctx, db, activityID, userID, allRules, actMap, ac)
}

func applyLoadedRules(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, actMap map[string]any, ac applyContext) (bool, error) {
	if len(allRules) > 1 && ac.lookup.tags == nil {
		lookup, err := loadStateLookup(ctx, db.Pool, userID)
		if err != nil {
			return false, err
		}
		ac.lookup = lookup
	}
	state := RuleEvalState{values: actMap, assigned: map[string]string{}, overrideTagRemovals: ac.overrideTagRemovals}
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
			ApplyOutcomeToRuleState(&state, outcome, ac.lookup)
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
		changed, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, "remove_tag_retract", canonicalTagID, database.RuleChangeOptions{Changes: ac.changes})
		ac.record(changed, "remove_tag_retract", canonicalTagID)
		mutated = mutated || changed
		if err != nil {
			return mutated, fmt.Errorf("retract system tag: %w", err)
		}
	}
	for _, action := range spec.Actions {
		if action["action"] != "set_field" {
			continue
		}
		params, _ := action["params"].(map[string]any)
		field, _ := params["field"].(string)
		defVal, ok := systemRuleRetractionDefault(field)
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
		changed, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, field, defVal, database.RuleChangeOptions{Changes: ac.changes})
		ac.record(changed, field, defVal)
		mutated = mutated || changed
		if err != nil {
			return mutated, fmt.Errorf("retract field %s: %w", field, err)
		}
	}
	return mutated, nil
}

func systemRuleRetractionDefault(field string) (any, bool) {
	switch field {
	case "is_round_trip",
		"is_indoor",
		"is_electric",
		"is_virtual",
		"is_commute",
		"exclude_from_stats",
		"exclude_from_heatmap",
		"hide_map":
		return false, true
	default:
		return nil, false
	}
}

// EvaluateRule returns the common matcher's decision for a complete rule.
func EvaluateRule(rule model.AutomationRule, actMap map[string]any) bool {
	return rules.Decide(rule, actMap, false).Status == "matched"
}

var reToken = regexp.MustCompile(`\{([^}]+)\}`)

// resolveNameTemplate substitutes {token} and {token|fallback} placeholders in
// tmpl with values from the activity map. Supported tokens:
//
//   - Legacy aliases: {city} → start_city, {sport} → sport_type
//   - Computed:       {distance_km}, {weekday}, {elevation_gain}, {duration}
//   - Direct fields:  {start_city}, {start_state}, {start_country}, …
//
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
	for _, change := range rules.Apply(ruleActions) {
		if !ac.external() && (change.Field == "webhook" || change.Field == "run_task" || change.Field == "notify") {
			suppressed++
			continue
		}
		val := change.Value
		if (change.Field == "notify" || change.Field == "set_name_template") && templateInput == nil {
			templateInput = rules.TemplateInput(rule.TriggerEvent, actMap)
		}
		if change.Field == "set_name_template" {
			if tmpl, ok := val.(string); ok {
				val = resolveNameTemplate(tmpl, templateInput)
			}
		}
		if change.Field == "notify" {
			if tmpl, ok := val.(string); ok && tmpl != "" {
				body := resolveNameTemplate(tmpl, templateInput)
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
			valid, reason, err := db.ValidateRuleGearAssignment(ctx, activityID, userID, gearID)
			if err != nil {
				return anyMutated, fmt.Errorf("validate rule gear: %w", err)
			}
			if !valid {
				skipped++
				ac.stats.observe(database.GearRuleWarnings, ruleWarningGearReferenceInvalid, fmt.Sprintf("Skipped gear %s: %s", gearID, reason))
				continue
			}
			ac.stats.observe(database.GearRuleWarnings, "", "")
			// Import changes remain pending until the postprocess owner finalizes them.
			if ac.importing {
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
		mutated, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, change.Field, val, database.RuleChangeOptions{
			Changes:             ac.changes,
			OverrideTagRemovals: ac.overrideTagRemovals,
		})
		ac.record(mutated, change.Field, val)
		anyMutated = anyMutated || mutated
		if err != nil {
			return anyMutated, fmt.Errorf("apply %s: %w", change.Field, err)
		}
		applied++
	}
	return anyMutated, nil
}

// InjectTrackGeofenceResults pre-computes track intersection results for geofence
// conditions with check:"track" and injects them into the activity map.
func InjectTrackGeofenceResults(ctx context.Context, db *database.DB, activityID string, actMap map[string]any, allRules []model.AutomationRule) {
	injectTrackGeofenceResults(ctx, db, activityID, actMap, allRules)
}

// InjectTrackGeofenceResultsBatch pre-computes track intersection results for all
// activities at once, issuing one DB query per geofence instead of one per activity.
// actMaps maps activityID → activity map; results are injected in-place.
func InjectTrackGeofenceResultsBatch(ctx context.Context, db *database.DB, activityIDs []string, actMaps map[string]map[string]any, allRules []model.AutomationRule) {
	injectTrackGeofenceResultsBatch(ctx, db, nil, activityIDs, actMaps, allRules)
}

func InjectTrackGeofenceResultsBatchTx(ctx context.Context, db *database.DB, tx pgx.Tx, activityIDs []string, actMaps map[string]map[string]any, allRules []model.AutomationRule) {
	injectTrackGeofenceResultsBatch(ctx, db, tx, activityIDs, actMaps, allRules)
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

func injectTrackGeofenceResultsBatch(ctx context.Context, db *database.DB, tx pgx.Tx, activityIDs []string, actMaps map[string]map[string]any, allRules []model.AutomationRule) {
	injectTrackSpecs(ctx, db, tx, activityIDs, actMaps, collectTrackGeofences(allRules))
}

func injectTrackSpecs(ctx context.Context, db *database.DB, tx pgx.Tx, activityIDs []string, actMaps map[string]map[string]any, geofences []rules.GeofenceTrackSpec) {
	for _, gf := range geofences {
		for _, id := range activityIDs {
			delete(actMaps[id], gf.Key)
		}
		results, err := trackMatches(ctx, db, tx, activityIDs, gf)
		if err != nil {
			slog.Warn("batch track geofence query failed", "key", gf.Key, "error", err)
			continue
		}
		for id, hit := range results {
			if input := actMaps[id]; input != nil {
				input[gf.Key] = hit
			}
		}
	}
}

func trackMatches(ctx context.Context, db *database.DB, tx pgx.Tx, ids []string, gf rules.GeofenceTrackSpec) (map[string]bool, error) {
	if tx == nil {
		switch {
		case gf.Dwell && gf.Polygon != "":
			return db.BatchDwellInPolygon(ctx, ids, gf.Polygon, gf.MinDwellS)
		case gf.Dwell:
			return db.BatchDwellInCircle(ctx, ids, gf.Lat, gf.Lon, gf.RadiusM, gf.MinDwellS)
		case gf.Polygon != "":
			return db.BatchTrackIntersectsPolygon(ctx, ids, gf.Polygon)
		default:
			return db.BatchTrackIntersectsCircle(ctx, ids, gf.Lat, gf.Lon, gf.RadiusM)
		}
	}
	// Keep the surrounding preview usable if a single track query fails.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer sp.Rollback(ctx)
	var results map[string]bool
	switch {
	case gf.Dwell && gf.Polygon != "":
		results, err = db.BatchDwellInPolygonTx(ctx, sp, ids, gf.Polygon, gf.MinDwellS)
	case gf.Dwell:
		results, err = db.BatchDwellInCircleTx(ctx, sp, ids, gf.Lat, gf.Lon, gf.RadiusM, gf.MinDwellS)
	case gf.Polygon != "":
		results, err = db.BatchTrackIntersectsPolygonTx(ctx, sp, ids, gf.Polygon)
	default:
		results, err = db.BatchTrackIntersectsCircleTx(ctx, sp, ids, gf.Lat, gf.Lon, gf.RadiusM)
	}
	if err != nil {
		return nil, err
	}
	return results, sp.Commit(ctx)
}

func injectTrackGeofenceResults(ctx context.Context, db *database.DB, activityID string, actMap map[string]any, allRules []model.AutomationRule) {
	injectTrackSpecs(ctx, db, nil, []string{activityID}, map[string]map[string]any{activityID: actMap}, collectTrackGeofences(allRules))
}

// If a field is missing or nil and no fallback is provided, the token is
// replaced with an empty string.
func resolveNameTemplate(tmpl string, actMap map[string]any) string {
	// Token aliases for backwards compatibility
	aliases := map[string]string{
		"city":  "start_city",
		"sport": "sport_type",
	}

	return reToken.ReplaceAllStringFunc(tmpl, func(match string) string {
		inner := match[1 : len(match)-1] // strip { and }
		field, fallback, hasFallback := strings.Cut(inner, "|")
		field = strings.TrimSpace(field)

		// Apply alias
		if alias, ok := aliases[field]; ok {
			field = alias
		}

		// Special computed tokens
		switch field {
		case "distance_km":
			if d, ok := actMap["distance_m"]; ok && d != nil {
				return fmt.Sprintf("%d km", int(math.Round(rules.ToFloat(d)/1000)))
			}
		case "weekday":
			if t, ok := actMap["started_at"].(time.Time); ok {
				days := []string{"Sonntag", "Montag", "Dienstag", "Mittwoch", "Donnerstag", "Freitag", "Samstag"}
				return days[t.Weekday()]
			}
		case "elevation_gain":
			if v, ok := actMap["elevation_gain_m"]; ok && v != nil {
				return fmt.Sprintf("%.0f", rules.ToFloat(v))
			}
		case "duration":
			if v, ok := actMap["moving_time_s"]; ok && v != nil {
				s := int(rules.ToFloat(v))
				if s >= 3600 {
					return fmt.Sprintf("%dh%02dm", s/3600, (s%3600)/60)
				}
				return fmt.Sprintf("%dm", s/60)
			}
		case "country":
			field = "start_country"
		}

		// Direct field lookup
		if val, ok := actMap[field]; ok && val != nil {
			return fmt.Sprintf("%v", val)
		}

		// Fallback or empty string
		if hasFallback {
			return fallback
		}
		return ""
	})
}
