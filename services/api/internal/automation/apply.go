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
func sendWebhookChange(userID, activityID string, rule model.AutomationRule, change rules.ActivityChange) {
	webhookURL, ok := change.Value.(string)
	if !ok || strings.TrimSpace(webhookURL) == "" {
		slog.Debug("webhook action without URL skipped", "rule_id", rule.ID)
		return
	}
	payload, err := json.Marshal(map[string]any{
		"activity_id": activityID,
		"rule_id":     rule.ID,
		"rule_name":   rule.Name,
	})
	if err != nil {
		slog.Warn("webhook payload", "rule_id", rule.ID, "error", err)
		return
	}
	defaultWebhookDispatcher.Enqueue(userID, rule.ID, webhookURL, payload)
}

// shouldEvaluateRule checks if a rule should be evaluated for the given trigger event.
func shouldEvaluateRule(rule model.AutomationRule, triggerEvent string) bool {
	if !rule.IsActive {
		return false
	}
	if triggerEvent != "" && rule.TriggerEvent != triggerEvent {
		return false
	}
	if rule.SystemType != nil {
		switch *rule.SystemType {
		case "electric_sync", "virtual_sync", "indoor_sync":
			return false
		}
	}
	return true
}

// applyContext says why rules are applied to an activity.
type applyContext struct {
	// trigger is the trigger event; "" applies every rule.
	trigger string
	// reapply marks a re-evaluation of an existing activity after a
	// correction (a lift confirmed or rejected), not a new import or a
	// completed enrichment: run_task does not fire for it.
	reapply bool
}

// ApplyRulesToActivity evaluates rules against a single activity.
// triggerEvent filters which rules to evaluate: "on_import", "on_enrichment_complete",
// "on_manual_apply", or "" for all (used by the apply rules button).
// Evaluated system rules have retraction semantics:
// - Match + no removal → add tag + set_field
// - No match + tag present → remove tag + invert set_field (bool→false)
// User rules only add, never retract.
func ApplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, triggerEvent string) error {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{trigger: triggerEvent})
}

// ReapplyRulesToActivity evaluates the rules of triggerEvent again on an
// existing activity after a correction, such as a lift confirmed or
// rejected. It behaves like ApplyRulesToActivity, webhooks included, except
// that a run_task action starts no run: the activity is neither new nor
// freshly enriched, and old activities never start runs.
func ReapplyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, triggerEvent string) error {
	return applyRulesToActivity(ctx, db, activityID, userID, allRules, applyContext{trigger: triggerEvent, reapply: true})
}

func applyRulesToActivity(ctx context.Context, db *database.DB, activityID, userID string, allRules []model.AutomationRule, ac applyContext) error {
	triggerEvent := ac.trigger
	paused, err := rulesEnginePauseProbe(ctx, db)
	if err != nil {
		return fmt.Errorf("probe rules engine pause: %w", err)
	}
	if paused {
		return ErrRulesEnginePaused
	}

	actMap, err := db.GetActivityAsMap(ctx, activityID)
	if err != nil || actMap == nil {
		return err
	}

	// Pre-compute track geofence results for this single activity
	injectTrackGeofenceResults(ctx, db, activityID, actMap, allRules)

	// NOTE: No transaction wrapping individual ApplyRuleChange calls.
	// ApplyRuleChange still writes directly, while rule counter/evaluation
	// updates use user-scoped DB helpers so automation_rules FORCE RLS applies.
	// Inconsistency risk is low: each ApplyRuleChange is idempotent
	// (ON CONFLICT DO NOTHING for add_tag, simple UPDATE for fields).
	// A future refactor could introduce a querier interface.
	ruleMatchCounts := map[string]int{}
	ruleEvaluatedIDs := map[string]bool{}
	for _, rule := range allRules {
		if !shouldEvaluateRule(rule, triggerEvent) {
			continue
		}
		// apply_retroactively filter: on_import only evaluates new activities
		// unless the rule is retroactive or a system rule.
		// "created_at" = Upload-Zeitpunkt (nicht started_at, weil started_at bei Garmin-Sync in der Vergangenheit sein kann).
		// "" (manual apply) skips this check entirely.
		if triggerEvent == "on_import" && !rule.ApplyRetroactive && !rule.IsSystem {
			if actCreatedAt, ok := actMap["created_at"].(time.Time); ok {
				if actCreatedAt.Before(rule.CreatedAt) {
					continue
				}
			}
		}

		var actions []rules.Action
		if err := json.Unmarshal(rule.Actions, &actions); err != nil {
			continue
		}

		ruleEvaluatedIDs[rule.ID] = true

		// === Branches-rules: evaluate each branch independently ===
		if rule.HasBranches() {
			branches := rules.ParseBranches(rule.Branches)
			if branches == nil {
				slog.Warn("malformed branches JSON", "rule_id", rule.ID)
			} else if len(branches) > 0 {
				anyBranchMatched := false
				for i, br := range branches {
					branchMatched := false
					if br.Type == "else" {
						if i > 0 { // ELSE only valid after at least one IF/ELSE_IF
							branchMatched = true
						} else {
							continue // skip lone ELSE at position 0
						}
					} else if len(br.ConditionGroups) > 0 {
						branchMatched = rules.EvaluateGroups(br.ConditionGroups, actMap)
					}
					if branchMatched {
						anyBranchMatched = true
						var branchActions []rules.Action
						if err2 := json.Unmarshal(br.Actions, &branchActions); err2 == nil {
							applyChanges(ctx, db, activityID, userID, rule, branchActions, actMap, ac)
						}
						break // first matching branch wins
					}
				}
				if anyBranchMatched {
					if err := db.IncrementRuleApplied(ctx, rule.ID, userID); err != nil {
						slog.Warn("increment rule applied", "rule_id", rule.ID, "error", err)
					}
					ruleMatchCounts[rule.ID]++
					if rule.StopOnMatch {
						break
					}
				} else if rule.IsSystem {
					// Retraction for branches-rules is not implemented; warn so it doesn't silently do nothing.
					slog.Warn("system rule with branches did not match — retraction for branches not implemented", "rule_id", rule.ID)
				}
			}
			continue // branches-rule handled, skip flat evaluation
		}

		// === Flat-condition rules ===
		matched := EvaluateRule(rule, actMap)

		if matched {
			applyChanges(ctx, db, activityID, userID, rule, actions, actMap, ac)
			if err := db.IncrementRuleApplied(ctx, rule.ID, userID); err != nil {
				slog.Warn("increment rule applied", "rule_id", rule.ID, "error", err)
			}
			ruleMatchCounts[rule.ID]++
			if rule.StopOnMatch {
				break
			}
		} else if rule.IsSystem {
			// Retraction: system rules reset their canonical tag/fields when
			// conditions no longer match.
			retractSystemRule(ctx, db, activityID, userID, rule)
		}
		// User rules: no match → do nothing (no retraction)
	}

	// Update last_evaluated_at and last_matched_count for each matched rule.
	for ruleID, matchCount := range ruleMatchCounts {
		count := matchCount
		if err := db.SetRuleEvaluation(ctx, ruleID, userID, &count); err != nil {
			slog.Warn("update rule evaluation", "rule_id", ruleID, "error", err)
		}
	}
	// Update last_evaluated_at for evaluated-but-unmatched rules.
	for ruleID := range ruleEvaluatedIDs {
		if _, alreadyUpdated := ruleMatchCounts[ruleID]; alreadyUpdated {
			continue
		}
		if err := db.SetRuleEvaluation(ctx, ruleID, userID, nil); err != nil {
			slog.Warn("update rule evaluation", "rule_id", ruleID, "error", err)
		}
	}

	return nil
}

// retractSystemRule undoes a default-seeded system rule on an activity that no
// longer matches. Only the canonical SystemRuleSpec (never the stored,
// user-editable rule.Actions) drives what is retracted, so a system rule can
// never be used to strip arbitrary tags. Tag retraction removes only
// rule/system/enrichment-provenance junctions; manual assignments stay, and
// boolean fields are not reset while the canonical tag is manually assigned.
// Unknown or on-demand system types are not retracted (fail closed).
func retractSystemRule(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule) {
	if rule.SystemType == nil {
		return
	}
	spec, ok := SystemRuleSpecByType(*rule.SystemType)
	if !ok {
		return
	}
	canonicalTagID, err := db.GetSystemTagID(ctx, userID, spec.TagName)
	if err != nil {
		slog.Warn("system rule retraction: canonical tag not found", "rule_id", rule.ID, "tag", spec.TagName, "error", err)
		canonicalTagID = ""
	}
	if canonicalTagID != "" {
		if err := db.ApplyRuleChange(ctx, userID, activityID, "remove_tag_retract", canonicalTagID); err != nil {
			slog.Warn("system rule retraction: remove tag", "activity_id", activityID, "rule_id", rule.ID, "error", err)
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
				slog.Warn("system rule retraction: check manual tag", "activity_id", activityID, "rule_id", rule.ID, "error", err)
				continue
			}
			if manual {
				continue
			}
		}
		if err := db.ApplyRuleChange(ctx, userID, activityID, field, defVal); err != nil {
			slog.Warn("system rule retraction: reset field", "activity_id", activityID, "rule_id", rule.ID, "field", field, "error", err)
		}
	}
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

// EvaluateRule checks whether a rule's conditions match the given activity map.
// EvaluateRule checks whether a rule matches the given activity.
// For branches-rules, returns true if ANY branch matches.
// For flat-condition rules, evaluates conditions normally.
func EvaluateRule(rule model.AutomationRule, actMap map[string]any) bool {
	// Branches-rules: check if any branch matches
	if rule.HasBranches() {
		branches := rules.ParseBranches(rule.Branches)
		if len(branches) > 0 {
			for i, br := range branches {
				if br.Type == "else" {
					if i > 0 { // ELSE only valid after at least one IF/ELSE_IF
						return true
					}
					continue // skip lone ELSE at position 0
				}
				if len(br.ConditionGroups) > 0 && rules.EvaluateGroups(br.ConditionGroups, actMap) {
					return true
				}
			}
			return false
		}
	}
	// Flat conditions. Empty arrays (`[]`) are treated as no-match (false) —
	// this is the safe default so a User-Preview or Bulk-Apply on a rule with
	// no conditions does NOT accidentally match every activity (which would be
	// destructive for actions like add_tag / set_field).
	if len(rule.ConditionGroups) > 0 && string(rule.ConditionGroups) != "null" {
		var groups []rules.ConditionGroup
		if err := json.Unmarshal(rule.ConditionGroups, &groups); err == nil {
			if len(groups) == 0 {
				return false
			}
			return rules.EvaluateGroups(groups, actMap)
		}
	}
	if len(rule.Conditions) > 0 && string(rule.Conditions) != "null" {
		var conditions []rules.Condition
		if err := json.Unmarshal(rule.Conditions, &conditions); err == nil {
			if len(conditions) == 0 {
				return false
			}
			return rules.Evaluate(conditions, actMap)
		}
	}
	return false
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
// Webhooks only fire for import/enrichment triggers; bulk or manual apply
// (triggerEvent "" or "on_manual_apply") never fans out webhook deliveries.
// run_task fires only for on_import and on_enrichment_complete and never
// for a re-evaluation (runTaskChange). Each action sets and clears only the
// rule warnings of its own family.
func applyChanges(ctx context.Context, db *database.DB, activityID, userID string, rule model.AutomationRule, ruleActions []rules.Action, actMap map[string]any, ac applyContext) {
	triggerEvent := ac.trigger
	for _, change := range rules.Apply(ruleActions) {
		val := change.Value
		if change.Field == "set_name_template" {
			if tmpl, ok := val.(string); ok {
				val = resolveNameTemplate(tmpl, actMap)
			}
		}
		if change.Field == "notify" {
			if tmpl, ok := val.(string); ok && tmpl != "" {
				body := resolveNameTemplate(tmpl, actMap)
				if err := db.CreateNotificationKeyed(ctx, userID, "rule", rule.Name, body, "notifications.automation.ruleNotification", map[string]any{
					"ruleName": rule.Name,
					"message":  body,
				}); err != nil {
					slog.Warn("rule notify", "activity_id", activityID, "rule_id", rule.ID, "error", err)
				}
			}
			continue
		}
		if change.Field == "webhook" {
			if triggerEvent == "" || triggerEvent == "on_manual_apply" {
				slog.Debug("webhook skipped for bulk/manual apply", "rule_id", rule.ID, "trigger_event", triggerEvent)
				continue
			}
			sendWebhookChange(userID, activityID, rule, change)
			continue
		}
		if change.Field == "run_task" {
			runTaskChange(ctx, db, activityID, userID, rule, change, ac)
			continue
		}
		if change.Field == "gear_id" {
			gearID, _ := val.(string)
			valid, reason, err := db.ValidateRuleGearAssignment(ctx, activityID, userID, gearID)
			if err != nil {
				slog.Warn("validate rule gear action", "activity_id", activityID, "rule_id", rule.ID, "gear_id", gearID, "error", err)
				continue
			}
			if !valid {
				warnSkippedGearAction(ctx, db, rule, userID, gearID, reason)
				continue
			}
			if err := db.ClearRuleWarningCode(ctx, rule.ID, userID, database.GearRuleWarnings...); err != nil {
				slog.Warn("clear rule warning", "rule_id", rule.ID, "error", err)
			}
		}
		if err := db.ApplyRuleChange(ctx, userID, activityID, change.Field, val); err != nil {
			slog.Warn("apply rule change", "activity_id", activityID, "rule_id", rule.ID, "field", change.Field, "error", err)
		}
	}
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

// collectTrackGeofences returns the distinct track/dwell geofence conditions
// of all active rules (top-level condition groups and branches). Geometry is
// parsed with rules.ParseGeofenceTrackSpec, the same parser the engine uses,
// so the injected keys match what evaluation reads. Conditions with missing
// or invalid geometry are skipped; the engine never matches them.
func collectTrackGeofences(allRules []model.AutomationRule) []rules.GeofenceTrackSpec {
	seen := map[string]bool{}
	var geofences []rules.GeofenceTrackSpec

	scanGroups := func(raw json.RawMessage) {
		if len(raw) == 0 || string(raw) == "null" {
			return
		}
		rawStr := string(raw)
		if !strings.Contains(rawStr, `"track"`) && !strings.Contains(rawStr, `"dwell"`) {
			return
		}
		var groups []rules.ConditionGroup
		if err := json.Unmarshal(raw, &groups); err != nil {
			return
		}
		for _, g := range groups {
			for _, c := range g.Conditions {
				if c.Field != "geofence" {
					continue
				}
				spec, ok := rules.ParseGeofenceTrackSpec(c.Value)
				if !ok || seen[spec.Key] {
					continue
				}
				seen[spec.Key] = true
				geofences = append(geofences, spec)
			}
		}
	}

	for _, rule := range allRules {
		if !rule.IsActive {
			continue
		}
		scanGroups(rule.ConditionGroups)

		if rule.HasBranches() {
			type branch struct {
				ConditionGroups json.RawMessage `json:"condition_groups"`
			}
			var branches []branch
			if err := json.Unmarshal(rule.Branches, &branches); err == nil {
				for _, b := range branches {
					scanGroups(b.ConditionGroups)
				}
			}
		}
	}
	return geofences
}

func injectTrackGeofenceResultsBatch(ctx context.Context, db *database.DB, tx pgx.Tx, activityIDs []string, actMaps map[string]map[string]any, allRules []model.AutomationRule) {
	geofences := collectTrackGeofences(allRules)
	if len(geofences) == 0 {
		return
	}

	for _, gf := range geofences {
		var results map[string]bool
		var err error
		if tx != nil {
			sp, spErr := tx.Begin(ctx)
			if spErr != nil {
				slog.Warn("batch track geofence savepoint failed", "key", gf.Key, "error", spErr)
				continue
			}
			if gf.Dwell {
				results, err = db.BatchDwellInCircleTx(ctx, sp, activityIDs, gf.Lat, gf.Lon, gf.RadiusM, gf.MinDwellS)
			} else if gf.Polygon != "" {
				results, err = db.BatchTrackIntersectsPolygonTx(ctx, sp, activityIDs, gf.Polygon)
			} else {
				results, err = db.BatchTrackIntersectsCircleTx(ctx, sp, activityIDs, gf.Lat, gf.Lon, gf.RadiusM)
			}
			if err != nil {
				_ = sp.Rollback(ctx)
				slog.Warn("batch track geofence query failed", "key", gf.Key, "error", err)
				continue
			}
			_ = sp.Commit(ctx)
		} else {
			if gf.Dwell {
				results, err = db.BatchDwellInCircle(ctx, activityIDs, gf.Lat, gf.Lon, gf.RadiusM, gf.MinDwellS)
			} else if gf.Polygon != "" {
				results, err = db.BatchTrackIntersectsPolygon(ctx, activityIDs, gf.Polygon)
			} else {
				results, err = db.BatchTrackIntersectsCircle(ctx, activityIDs, gf.Lat, gf.Lon, gf.RadiusM)
			}
			if err != nil {
				slog.Warn("batch track geofence query failed", "key", gf.Key, "error", err)
				continue
			}
		}
		for actID, hit := range results {
			if actMap, ok := actMaps[actID]; ok {
				actMap[gf.Key] = hit
			}
		}
	}
}

// injectTrackGeofenceResults pre-computes track intersection results for geofence
// conditions with check:"track" or check:"dwell" and injects them into the activity map.
func injectTrackGeofenceResults(ctx context.Context, db *database.DB, activityID string, actMap map[string]any, allRules []model.AutomationRule) {
	geofences := collectTrackGeofences(allRules)
	if len(geofences) == 0 {
		return
	}

	ids := []string{activityID}
	for _, gf := range geofences {
		var result map[string]bool
		var err error
		if gf.Dwell {
			result, err = db.BatchDwellInCircle(ctx, ids, gf.Lat, gf.Lon, gf.RadiusM, gf.MinDwellS)
		} else if gf.Polygon != "" {
			result, err = db.BatchTrackIntersectsPolygon(ctx, ids, gf.Polygon)
		} else {
			result, err = db.BatchTrackIntersectsCircle(ctx, ids, gf.Lat, gf.Lon, gf.RadiusM)
		}
		if err != nil {
			slog.Warn("track geofence query failed", "key", gf.Key, "error", err)
			continue
		}
		actMap[gf.Key] = result[activityID]
	}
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
