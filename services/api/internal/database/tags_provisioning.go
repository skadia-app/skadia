package database

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// SeedSystemDefaults seeds non-system-registry defaults for a user: weather
// tags, recommended user rules, and the legacy migrate-existing-tags step.
//
// Registry-backed system tags and automation rules live in
// automation.SystemTags / SystemRules and are seeded via
// automation.EnsureSystemArtifacts. The handler that calls SeedSystemDefaults
// must call EnsureSystemArtifacts first.
//
// Why split the call into two: package automation already imports database;
// having database call into automation would create an import cycle.
func (db *DB) SeedSystemDefaults(ctx context.Context, userID string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		// Lock existing activity rows before creating or locking any tags.
		if _, err := tx.Exec(ctx, `SELECT id FROM activities WHERE user_id = $1
			AND cardinality(tags) > 0 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
			return fmt.Errorf("lock tagged activities for seeding: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM tags WHERE user_id = $1 ORDER BY id FOR NO KEY UPDATE`, userID); err != nil {
			return fmt.Errorf("lock existing tags for seeding: %w", err)
		}

		// Weather system tags (category='weather' — distinct from category='system'
		// covered by the central registry; weather tags do not have matching
		// automation rules, they are populated directly by the weather enrichment
		// pipeline).
		weatherTags := []struct{ code, name, color string }{
			{"weather_sunny", "sonnig", "#FCD34D"},
			{"weather_cloudy", "bewölkt", "#9CA3AF"},
			{"weather_rain", "Regen", "#3B82F6"},
			{"weather_snow", "Schnee", "#F3F4F6"},
			{"weather_fog", "Nebel", "#D1D5DB"},
			{"weather_thunderstorm", "Gewitter", "#7C3AED"},
		}
		weatherDesc := "Automatisch erkannt aus Wetterdaten"
		for _, w := range weatherTags {
			if _, _, err := EnsureSystemTagTx(ctx, tx, userID, w.code, w.name, w.color, contrastTextColor(w.color), "weather", weatherDesc); err != nil {
				return fmt.Errorf("seed weather tag %s: %w", w.name, err)
			}
		}

		if err := migrateExistingTagsToTableTx(ctx, tx, userID); err != nil {
			return fmt.Errorf("seed existing tags: %w", err)
		}
		return seedRecommendedRulesTx(ctx, tx, userID)
	})
}

// SeedRecommendedRules creates editable recommendations without replacing existing rules.
func (db *DB) SeedRecommendedRules(ctx context.Context, userID string) {
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		return seedRecommendedRulesTx(ctx, tx, userID)
	})
	if err != nil {
		slog.Warn("seed recommended rules failed", "user_id", userID, "error", err)
	}
}

func seedRecommendedRulesTx(ctx context.Context, tx pgx.Tx, userID string) error {
	// Seed tags (is_system=false, user-owned)
	seedTags := []struct{ name, color string }{
		{"Ultramarathon", "#7C3AED"},
		{"Marathon", "#D97706"},
		{"Halbmarathon", "#9CA3AF"},
		{"Intervalltraining", "#EA580C"},
		{"Mit Einkehr", "#16A34A"},
		{"Grenzquerung", "#0891B2"},
	}
	tagIDs := map[string]string{}
	for _, t := range seedTags {
		var tagID string
		if _, err := tx.Exec(ctx, `INSERT INTO tags (user_id, name, color)
			VALUES ($1, $2, $3) ON CONFLICT (user_id, name) DO NOTHING`, userID, t.name, t.color); err != nil {
			return fmt.Errorf("seed recommended tag: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM tags WHERE user_id = $1 AND name = $2`, userID, t.name).Scan(&tagID); err != nil {
			return fmt.Errorf("resolve recommended tag: %w", err)
		}
		tagIDs[t.name] = tagID
	}

	// Helper: insert a rule only if no rule with the same user_id + name + is_system=false exists yet.
	createRule := func(name string, priority int, conditions, actions, triggerEvent string) {
		if err := validateAutomationRuleJSON(rules.SportTaxonomyRuleJSON{
			Conditions: json.RawMessage(conditions),
			Actions:    json.RawMessage(actions),
		}); err != nil {
			slog.Warn("recommended rule validation failed", "name", name, "error", err)
			return
		}
		_, _ = tx.Exec(ctx, `
				INSERT INTO automation_rules
					(user_id, name, is_active, priority, conditions, conditions_logic, actions,
					 trigger_event, stop_on_match, apply_retroactively)
				SELECT $1, $2, true, $3, $4::jsonb, 'and', $5::jsonb, $6, false, true
				WHERE NOT EXISTS (
					SELECT 1 FROM automation_rules
					WHERE user_id = $1 AND name = $2 AND is_system = false
				)`,
			userID, name, priority, conditions, actions, triggerEvent)
	}

	// Laufdistanz: ONE rule with ELSE-IF branches (Ultra/Marathon/Halb)
	ultraID, hasUltra := tagIDs["Ultramarathon"]
	maraID, hasMara := tagIDs["Marathon"]
	halbID, hasHalb := tagIDs["Halbmarathon"]
	if hasUltra && hasMara && hasHalb {
		branches := `[` +
			`{"type":"if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":50000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + ultraID + `"}}]},` +
			`{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":42000},{"field":"distance_m","op":"lt","value":50000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + maraID + `"}}]},` +
			`{"type":"else_if","condition_groups":[{"logic":"and","conditions":[{"field":"sport_type","op":"eq","value":"running"},{"field":"distance_m","op":"gte","value":21000}]}],"actions":[{"action":"add_tag","params":{"tag_id":"` + halbID + `"}}]}` +
			`]`
		if err := validateAutomationRuleJSON(rules.SportTaxonomyRuleJSON{
			Conditions: json.RawMessage(`[]`),
			Actions:    json.RawMessage(`[]`),
			Branches:   json.RawMessage(branches),
		}); err != nil {
			slog.Warn("recommended rule validation failed", "name", "Laufdistanz", "error", err)
		} else {
			_, _ = tx.Exec(ctx, `
				INSERT INTO automation_rules
					(user_id, name, is_active, priority, conditions, conditions_logic, actions,
					 branches, trigger_event, stop_on_match, apply_retroactively)
				SELECT $1, 'Laufdistanz', true, 10, '[]'::jsonb, 'and', '[]'::jsonb,
					$2::jsonb, 'on_import', false, true
				WHERE NOT EXISTS (
					SELECT 1 FROM automation_rules
					WHERE user_id = $1 AND name = 'Laufdistanz' AND is_system = false
				)`,
				userID, branches)
		}
	}
	// Intervalltraining: enrichment field has_structured_intervals = true
	if id, ok := tagIDs["Intervalltraining"]; ok {
		createRule("Intervalltraining", 40,
			`[{"field":"has_structured_intervals","op":"eq","value":true}]`,
			`[{"action":"add_tag","params":{"tag_id":"`+id+`"}}]`,
			"on_enrichment_complete")
	}
	// Mit Einkehr: enrichment field has_gastronomy_stop = true
	if id, ok := tagIDs["Mit Einkehr"]; ok {
		createRule("Mit Einkehr", 50,
			`[{"field":"has_gastronomy_stop","op":"eq","value":true}]`,
			`[{"action":"add_tag","params":{"tag_id":"`+id+`"}}]`,
			"on_enrichment_complete")
	}
	// Grenzquerung: border_crossing_count > 0
	if id, ok := tagIDs["Grenzquerung"]; ok {
		createRule("Grenzquerung", 60,
			`[{"field":"border_crossing_count","op":"gt","value":0}]`,
			`[{"action":"add_tag","params":{"tag_id":"`+id+`"}}]`,
			"on_enrichment_complete")
	}
	return RefreshTagAutomationTx(ctx, tx, userID)
}

// The caller holds the user's lifecycle lock and locks activities before tags.
func migrateExistingTagsToTableTx(ctx context.Context, tx pgx.Tx, userID string) error {
	// Collect all unique tag names from activities.tags TEXT[] for this user
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT UNNEST(tags) AS tag_name
		FROM activities
		WHERE user_id = $1 AND tags IS NOT NULL AND array_length(tags, 1) > 0
		ORDER BY tag_name
	`, userID)
	if err != nil {
		return fmt.Errorf("query existing tags: %w", err)
	}
	defer rows.Close()

	var tagNames []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("scan tag name: %w", err)
		}
		if name != "" {
			tagNames = append(tagNames, name)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tag names: %w", err)
	}

	if len(tagNames) == 0 {
		return nil // No tags to migrate
	}

	// Color palette for auto-assigned colors to existing tags
	colorPalette := []struct{ color, text string }{
		{"#f97316", "#ffffff"}, // orange
		{"#3b82f6", "#ffffff"}, // blue
		{"#10b981", "#ffffff"}, // green
		{"#8b5cf6", "#ffffff"}, // purple
		{"#f43f5e", "#ffffff"}, // rose
		{"#06b6d4", "#ffffff"}, // cyan
		{"#eab308", "#1a1a1a"}, // yellow
		{"#6b7280", "#ffffff"}, // gray
	}

	// Insert each tag if it doesn't exist
	for i, tagName := range tagNames {
		// Assign color from palette (cycle if needed)
		color := colorPalette[i%len(colorPalette)].color
		textColor := colorPalette[i%len(colorPalette)].text

		// Only create missing real orphan tags as custom, non-auto tags.
		_, err := tx.Exec(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_auto, created_at)
			VALUES ($1, $2, $3, $4, 'custom', false, NOW())
			ON CONFLICT (user_id, name) DO NOTHING
		`, userID, tagName, color, textColor)
		if err != nil {
			return fmt.Errorf("create legacy tag: %w", err)
		}
	}

	// Repeated provisioning must not revive a removal or turn a stale array
	// entry into a modifier assignment.
	_, err = tx.Exec(ctx, `
		INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		SELECT a.id, t.id, 'migration'
		FROM activities a
		JOIN tags t ON t.user_id = a.user_id AND t.name = ANY(a.tags)
		WHERE a.user_id = $1
		  AND NOT EXISTS (
		    SELECT 1 FROM activity_tag_removals r WHERE r.activity_id = a.id AND r.tag_id = t.id
		  )
		  AND CASE WHEN t.is_system THEN CASE t.system_code
		    WHEN 'is_indoor' THEN a.is_indoor
		    WHEN 'is_virtual' THEN a.is_virtual
		    WHEN 'is_commute' THEN a.is_commute
		    WHEN 'is_electric' THEN a.is_electric AND a.sport_type = 'cycling'
		    ELSE true END ELSE true END
		ORDER BY a.id, t.id
		ON CONFLICT (activity_id, tag_id) DO NOTHING`, userID)
	if err != nil {
		return fmt.Errorf("link legacy tags: %w", err)
	}
	_, err = tx.Exec(ctx, `
		UPDATE tags t SET activity_count = (
			SELECT COUNT(*) FROM activity_tags atg WHERE atg.tag_id = t.id
		) WHERE t.user_id = $1`, userID)
	return err
}

// contrastTextColor returns a readable text color (#1a1a1a or #ffffff) for a given
// hex background color using the YIQ luminance formula, matching the frontend logic.
func contrastTextColor(hex string) string {
	if len(hex) != 7 || hex[0] != '#' {
		return "#ffffff"
	}
	r, errR := strconv.ParseInt(hex[1:3], 16, 32)
	g, errG := strconv.ParseInt(hex[3:5], 16, 32)
	b, errB := strconv.ParseInt(hex[5:7], 16, 32)
	if errR != nil || errG != nil || errB != nil {
		return "#ffffff"
	}
	luminance := (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)) / 255
	if luminance > 0.5 {
		return "#1a1a1a"
	}
	return "#ffffff"
}

// RenameSystemRule renames an automation rule owned by the given user IFF it is
// a system rule (is_system = true). User-created rules that happen to share the
// old name are intentionally left untouched.
//
// This helper exists specifically to prevent a repeat of the bug found in
// migrations 000298 and 000299, both of which did
//
//	UPDATE automation_rules SET name = '<new>' WHERE name = '<old>';
//
// without any is_system filter. If a user had manually created a rule named
// "Intervall-Training" (or "Intervalltraining" in the mirror direction), the
// bulk UPDATE silently overwrote the user's own rule name — irrecoverable once
// applied.
//
// All future code paths (including migrations launched via `DO $$ ... $$`
// blocks OR orchestrated by Go) MUST either call this helper or otherwise
// ensure `is_system = true` is part of their WHERE clause. Global renames of
// rule names without that filter are never safe, because nothing prevents a
// user from picking the same name we ship.
//
// Returns the number of rows affected (which can only be 0 when no matching
// system rule exists for this user, or 1 when one does — the (user_id,
// system_type) uniqueness constraint for system rules guarantees at most one
// match, but we do not rely on that invariant here).
func (db *DB) RenameSystemRule(ctx context.Context, userID, oldName, newName string) (int64, error) {
	if oldName == "" || newName == "" {
		return 0, fmt.Errorf("RenameSystemRule: empty name")
	}
	if oldName == newName {
		return 0, nil
	}
	var rowsAffected int64
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE automation_rules
			   SET name = $3, version = version + 1, updated_at = NOW()
			 WHERE user_id = $1
			   AND name = $2
			   AND is_system = true`,
			userID, oldName, newName,
		)
		if err != nil {
			return err
		}
		rowsAffected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("RenameSystemRule: %w", err)
	}
	return rowsAffected, nil
}
