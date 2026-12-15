package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// tagSelectCols are the columns returned by tag queries.
const tagSelectCols = `id, user_id, name, color, text_color, category, is_system,
	is_auto, conditions, condition_groups, conditions_logic, description, activity_count, created_at,
	lat, lng, has_automation, cover_file_id`

// scanTag scans a tag row into a model.Tag.
func scanTag(row interface{ Scan(...any) error }) (model.Tag, error) {
	var t model.Tag
	err := row.Scan(
		&t.ID, &t.UserID, &t.Name, &t.Color, &t.TextColor,
		&t.Category, &t.IsSystem, &t.IsAuto, &t.Conditions,
		&t.ConditionGroups, &t.ConditionsLogic,
		&t.Description, &t.ActivityCount, &t.CreatedAt,
		&t.Lat, &t.Lng, &t.HasAutomation, &t.CoverFileID,
	)
	return t, err
}

// ListTags returns all tags for a user, ordered by activity_count DESC, name ASC.
func (db *DB) ListTags(ctx context.Context, userID string) ([]model.Tag, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+tagSelectCols+`
		FROM tags
		WHERE user_id = $1
		ORDER BY activity_count DESC, name ASC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	defer rows.Close()

	var tags []model.Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		tags = append(tags, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	if tags == nil {
		tags = []model.Tag{}
	}

	// Enrich with zone data in a single query.
	zones, err := db.getTagZonesByUserID(ctx, userID)
	if err != nil {
		// Non-fatal: log and continue without zone data
		slog.Warn("list tags: failed to load zones", "error", err)
	} else {
		for i := range tags {
			if z, ok := zones[tags[i].ID]; ok {
				tags[i].Zone = z
			}
		}
	}

	// Append orphan tags: tag names in activities.tags TEXT[] with no tags table entry
	orphanRows, orphanErr := db.Pool.Query(ctx, `
		SELECT unnested.name, COUNT(DISTINCT a.id) AS activity_count
		FROM activities a
		CROSS JOIN LATERAL unnest(a.tags) AS unnested(name)
		WHERE a.user_id = $1
		  AND unnested.name != ''
		  AND NOT EXISTS (
		      SELECT 1 FROM tags t
		      WHERE t.user_id = $1 AND lower(t.name) = lower(unnested.name)
		  )
		GROUP BY unnested.name
		ORDER BY activity_count DESC, unnested.name ASC`,
		userID,
	)
	if orphanErr == nil {
		for orphanRows.Next() {
			var name string
			var count int
			if scanErr := orphanRows.Scan(&name, &count); scanErr == nil {
				tags = append(tags, model.Tag{
					ID:            "",
					UserID:        userID,
					Name:          name,
					Color:         "#9CA3AF",
					TextColor:     "#FFFFFF",
					Category:      "orphan",
					ActivityCount: count,
				})
			}
		}
		orphanRows.Close()
	}

	return tags, nil
}

// GetTagByID returns a single tag by ID, scoped to the given user.
func (db *DB) GetTagByID(ctx context.Context, tagID, userID string) (*model.Tag, error) {
	t, err := scanTag(db.Pool.QueryRow(ctx, `
		SELECT `+tagSelectCols+`
		FROM tags
		WHERE id = $1 AND user_id = $2`, tagID, userID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get tag by id: %w", err)
	}
	return &t, nil
}

func (db *DB) FindTagByNameForAgent(ctx context.Context, userID, name string) (*model.Tag, error) {
	t, err := scanTag(db.Pool.QueryRow(ctx, `
		SELECT `+tagSelectCols+`
		FROM tags
		WHERE user_id = $1 AND lower(name) = lower($2)
		  AND category IN ('custom', 'standort', 'system', 'weather')
		ORDER BY CASE category WHEN 'custom' THEN 0 WHEN 'standort' THEN 1 ELSE 2 END, created_at DESC
		LIMIT 1`, userID, name,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find tag by name for agent: %w", err)
	}
	return &t, nil
}

// GetTagActivityIDs returns the IDs of all activities associated with the given tag.
func (db *DB) GetTagActivityIDs(ctx context.Context, tagID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT activity_id FROM activity_tags WHERE tag_id = $1`, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("get tag activity ids: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tag activity ids: %w", err)
	}
	return ids, nil
}

// ListTagAffectedActivityIDs returns all activity IDs owned by userID that
// reference tagID either through activity_tags or through activities.tags.
func (db *DB) ListTagAffectedActivityIDs(ctx context.Context, userID, tagID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id::text
		FROM activities a
		JOIN tags t ON t.id = $2 AND t.user_id = $1
		WHERE a.user_id = $1
		  AND (t.name = ANY(COALESCE(a.tags, '{}'))
		       OR a.id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $2))
		ORDER BY a.id`,
		userID, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("list tag affected activity ids: %w", err)
	}
	defer rows.Close()
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// CreateTag creates a new tag for a user.
func (db *DB) CreateTag(ctx context.Context, userID, name, color, textColor string, isAuto bool, conditions, conditionGroups []byte, conditionsLogic string, description *string, lat, lng *float64) (*model.Tag, error) {
	return db.CreateTagTx(ctx, db.Pool, userID, name, color, textColor, isAuto, conditions, conditionGroups, conditionsLogic, description, lat, lng)
}

func (db *DB) CreateTagTx(ctx context.Context, q Querier, userID, name, color, textColor string, isAuto bool, conditions, conditionGroups []byte, conditionsLogic string, description *string, lat, lng *float64) (*model.Tag, error) {
	if conditionsLogic == "" {
		conditionsLogic = "and"
	}
	category := "custom"
	if lat != nil && lng != nil {
		category = "standort"
	}
	t, err := scanTag(q.QueryRow(ctx, `
		INSERT INTO tags (user_id, name, color, text_color, is_auto, conditions, condition_groups, conditions_logic, description, lat, lng, category)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING `+tagSelectCols,
		userID, name, color, textColor, isAuto, conditions, conditionGroups, conditionsLogic, description, lat, lng, category,
	))
	if err != nil {
		return nil, fmt.Errorf("create tag: %w", err)
	}
	return &t, nil
}

// UpdateTag updates an existing tag.
// lat and lng are treated as optional nullable fields:
//   - locationPresent=false → lat/lng columns not touched
//   - locationPresent=true, lat/lng=nil → SET lat=NULL, lng=NULL
//   - locationPresent=true, lat/lng=non-nil → SET lat=*lat, lng=*lng
func (db *DB) UpdateTag(ctx context.Context, tagID, userID, name, color, textColor string, isAuto *bool, conditions, conditionGroups *[]byte, conditionsLogic *string, description *string, lat, lng *float64, locationPresent bool) (*model.Tag, error) {
	return db.UpdateTagTx(ctx, db.Pool, tagID, userID, name, color, textColor, isAuto, conditions, conditionGroups, conditionsLogic, description, lat, lng, locationPresent)
}

func (db *DB) UpdateTagTx(ctx context.Context, q Querier, tagID, userID, name, color, textColor string, isAuto *bool, conditions, conditionGroups *[]byte, conditionsLogic *string, description *string, lat, lng *float64, locationPresent bool) (*model.Tag, error) {
	b := newSetBuilder(3)

	if name != "" {
		b.Set("name", name)
	}
	if color != "" {
		b.Set("color", color)
	}
	if textColor != "" {
		b.Set("text_color", textColor)
	}
	if isAuto != nil {
		b.Set("is_auto", *isAuto)
	}
	if conditions != nil {
		b.Set("conditions", *conditions)
	}
	if conditionGroups != nil {
		b.Set("condition_groups", *conditionGroups)
	}
	if conditionsLogic != nil {
		b.Set("conditions_logic", *conditionsLogic)
	}
	if description != nil {
		b.Set("description", *description)
	}
	if locationPresent {
		// lat and lng are either both NULL or both a value — update both together.
		b.Set("lat", lat) // pgx treats nil *float64 as SQL NULL
		b.Set("lng", lng)
		// Auto-set category based on location
		if lat != nil {
			b.Set("category", "standort")
		} else {
			// lat removed → revert standort back to custom (only if it was standort)
			b.SetExpr("category = CASE WHEN category = 'standort' THEN 'custom' ELSE category END")
		}
	}

	args := append([]any{tagID, userID}, b.Args()...)

	if !b.HasSets() {
		t, err := scanTag(q.QueryRow(ctx,
			`SELECT `+tagSelectCols+` FROM tags WHERE id = $1 AND user_id = $2`,
			tagID, userID,
		))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("get tag: %w", err)
		}
		return &t, nil
	}

	query := fmt.Sprintf(`
		UPDATE tags SET %s
		WHERE id = $1 AND user_id = $2
		RETURNING `+tagSelectCols,
		b.Clause(),
	)

	t, err := scanTag(q.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update tag: %w", err)
	}
	return &t, nil
}

// ClearTagCoverFile sets cover_file_id to NULL.
func (db *DB) ClearTagCoverFile(ctx context.Context, tagID, userID string) (*model.Tag, error) {
	t, err := scanTag(db.Pool.QueryRow(ctx,
		`UPDATE tags
		 SET cover_file_id = NULL
		 WHERE id = $1 AND user_id = $2
		 RETURNING `+tagSelectCols,
		tagID, userID,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("clear tag cover file: %w", err)
	}
	return &t, nil
}

// DeleteTag deletes a tag.
func (db *DB) DeleteTag(ctx context.Context, tagID, userID string) error {
	return db.DeleteTagTx(ctx, db.Pool, tagID, userID)
}

func (db *DB) DeleteTagTx(ctx context.Context, q Querier, tagID, userID string) error {
	result, err := q.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	)
	if err != nil {
		return fmt.Errorf("delete tag: %w", err)
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("tag not found")
	}
	return nil
}

type TagDeleteImpact struct {
	ActivityAssignments int  `json:"activity_assignments"`
	HasZone             bool `json:"has_zone"`
	RouteLinks          int  `json:"route_links"`
	RemovalHistory      int  `json:"removal_history"`
}

func (db *DB) GetTagDeleteImpact(ctx context.Context, userID, tagID string) (*TagDeleteImpact, error) {
	var owned bool
	var impact TagDeleteImpact
	err := db.Pool.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM tags WHERE id = $1 AND user_id = $2) AS owned,
			(SELECT COUNT(*)
			 FROM activity_tags at
			 JOIN activities a ON a.id = at.activity_id AND a.user_id = $2
			 WHERE at.tag_id = $1) AS activity_assignments,
			EXISTS (
			 SELECT 1
			 FROM tag_zones tz
			 JOIN tags t ON t.id = tz.tag_id AND t.user_id = $2
			 WHERE tz.tag_id = $1
			) AS has_zone,
			(SELECT COUNT(*)
			 FROM route_tags rt
			 JOIN planned_routes pr ON pr.id = rt.route_id AND pr.user_id = $2
			 WHERE rt.tag_id = $1) AS route_links,
			(SELECT COUNT(*)
			 FROM activity_tag_removals atr
			 JOIN activities a ON a.id = atr.activity_id AND a.user_id = $2
			 WHERE atr.tag_id = $1) AS removal_history`,
		tagID, userID,
	).Scan(&owned, &impact.ActivityAssignments, &impact.HasZone, &impact.RouteLinks, &impact.RemovalHistory)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: %w", err)
	}
	if !owned {
		return nil, ErrNotFound
	}
	return &impact, nil
}

// GetTagsByActivity returns all tags assigned to an activity via the activity_tags junction table.
func (db *DB) GetTagsByActivity(ctx context.Context, activityID string) ([]model.Tag, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT t.id, t.user_id, t.name, t.color, t.text_color, t.category, t.is_system,
			t.is_auto, t.conditions, t.condition_groups, t.conditions_logic, t.description, t.activity_count, t.created_at,
			t.lat, t.lng, t.has_automation, t.cover_file_id
		FROM tags t
		JOIN activity_tags at ON at.tag_id = t.id
		WHERE at.activity_id = $1
		ORDER BY t.name ASC`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get tags by activity: %w", err)
	}
	defer rows.Close()

	var tags []model.Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		tags = append(tags, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tags by activity: %w", err)
	}
	if tags == nil {
		tags = []model.Tag{}
	}
	return tags, nil
}

// GetTagActivities returns a lightweight list of activities that have the given tag.
func (db *DB) GetTagActivities(ctx context.Context, tagID, userID string) ([]model.TagActivity, error) {
	activityTitleSQL := ActivityDisplayTitleSQL("a")
	rows, err := db.Pool.Query(ctx, `
		SELECT a.id, a.title, NULLIF(`+activityTitleSQL+`, ''), a.title_auto, COALESCE(a.title_is_manual, false), a.started_at, a.sport_type, a.distance_m, a.timezone
		FROM activities a
		JOIN activity_tags at_join ON at_join.activity_id = a.id
		WHERE at_join.tag_id = $1 AND a.user_id = $2
		ORDER BY a.started_at DESC
		LIMIT 50
	`, tagID, userID)
	if err != nil {
		return nil, fmt.Errorf("get tag activities: %w", err)
	}
	defer rows.Close()
	var activities []model.TagActivity
	for rows.Next() {
		var a model.TagActivity
		if err := rows.Scan(&a.ID, &a.Title, &a.DisplayTitle, &a.TitleAuto, &a.TitleIsManual, &a.StartedAt, &a.SportType, &a.DistanceM, &a.Timezone); err != nil {
			return nil, fmt.Errorf("scan tag activity: %w", err)
		}
		activities = append(activities, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get tag activities: %w", err)
	}
	if activities == nil {
		activities = []model.TagActivity{}
	}
	return activities, nil
}

// SeedSystemDefaults seeds non-system-registry defaults for a user: weather
// tags, recommended user rules, and the legacy migrate-existing-tags step.
//
// As of Phase 4b.A.3 the system tags + automation rules (Rundtour, E-Bike,
// Pendeln, Indoor, virtuell, Frost, Nacht and their matching rules) are NO
// LONGER seeded here — they live in automation.SystemTags / SystemRules and
// are seeded via automation.EnsureSystemArtifacts. The handler that calls
// SeedSystemDefaults must call EnsureSystemArtifacts first.
//
// Why split the call into two: package automation already imports database;
// having database call into automation would create an import cycle.
func (db *DB) SeedSystemDefaults(ctx context.Context, userID string) error {
	// Weather system tags (category='weather' — distinct from category='system'
	// covered by the central registry; weather tags do not have matching
	// automation rules, they are populated directly by the weather enrichment
	// pipeline).
	weatherTags := []struct{ name, color string }{
		{"sonnig", "#FCD34D"},
		{"bewölkt", "#9CA3AF"},
		{"Regen", "#3B82F6"},
		{"Schnee", "#F3F4F6"},
		{"Nebel", "#D1D5DB"},
		{"Gewitter", "#7C3AED"},
	}
	weatherDesc := "Automatisch erkannt aus Wetterdaten"
	for _, w := range weatherTags {
		if _, err := db.Pool.Exec(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_system, is_auto, description)
			VALUES ($1, $2, $3, $4, 'weather', true, false, $5)
			ON CONFLICT (user_id, name) DO NOTHING`,
			userID, w.name, w.color, contrastTextColor(w.color), weatherDesc,
		); err != nil {
			return fmt.Errorf("seed weather tag %s: %w", w.name, err)
		}
	}

	// Migrate existing tags from activities.tags TEXT[] to tags table —
	// ensures previously-used free-form tags appear in the Tags overview
	// for users created before the typed tags table existed.
	if err := db.migrateExistingTagsToTable(ctx, userID); err != nil {
		slog.Warn("seed: migrate existing tags failed (non-fatal)", "user_id", userID, "error", err)
	}

	db.SeedRecommendedRules(ctx, userID)

	return nil
}

// SeedRecommendedRules creates recommended (user-owned, deletable/editable) rules and tags for a new user.
// All inserts are idempotent: tags via ON CONFLICT DO NOTHING, rules via WHERE NOT EXISTS.
func (db *DB) SeedRecommendedRules(ctx context.Context, userID string) {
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
		err := db.Pool.QueryRow(ctx,
			`INSERT INTO tags (user_id, name, color)
			 VALUES ($1, $2, $3)
			 ON CONFLICT (user_id, name) DO UPDATE SET name = EXCLUDED.name
			 RETURNING id`,
			userID, t.name, t.color,
		).Scan(&tagID)
		if err == nil {
			tagIDs[t.name] = tagID
		}
	}

	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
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
		return nil
	})
	if err != nil {
		slog.Warn("seed recommended rules failed", "user_id", userID, "error", err)
	}
}

// migrateExistingTagsToTable scans all activities.tags TEXT[] and creates missing entries in tags table.
// This ensures all previously-used tag names appear in the Tags overview.
func (db *DB) migrateExistingTagsToTable(ctx context.Context, userID string) error {
	// Collect all unique tag names from activities.tags TEXT[] for this user
	rows, err := db.Pool.Query(ctx, `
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

		// Determine if this is a known auto-tag
		isAuto := false
		category := "custom"
		if tagName == "Nacht" || tagName == "Frost" {
			isAuto = true
		}
		// Rundtour is rule-managed (system rule round_trip), so isAuto stays false
		if tagName == "sonnig" || tagName == "bewölkt" || tagName == "Regen" ||
			tagName == "Schnee" || tagName == "Nebel" || tagName == "Gewitter" {
			isAuto = false // Weather tags are not marked as auto (system flag)
			category = "weather"
		}

		_, err := db.Pool.Exec(ctx, `
			INSERT INTO tags (user_id, name, color, text_color, category, is_auto, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())
			ON CONFLICT (user_id, name) DO NOTHING
		`, userID, tagName, color, textColor, category, isAuto)
		if err != nil {
			slog.Warn("migrate tag to table", "user_id", userID, "tag_name", tagName, "error", err)
			// Continue with other tags instead of failing
		}
	}

	// Step 2: For EACH tag, find all activities with that tag in activities.tags TEXT[]
	// and create activity_tags junction entries.
	for _, tagName := range tagNames {
		// Get the tag ID that was just created/upserted
		var tagID string
		if err := db.Pool.QueryRow(ctx,
			"SELECT id FROM tags WHERE user_id = $1 AND name = $2",
			userID, tagName).Scan(&tagID); err != nil {
			slog.Warn("migrate tags: get tag id failed", "user_id", userID, "tag_name", tagName, "error", err)
			continue // Skip if tag not found
		}

		// Find all activities that have this tag in their tags TEXT[] array
		rows, err := db.Pool.Query(ctx,
			"SELECT id FROM activities WHERE user_id = $1 AND $2 = ANY(tags)",
			userID, tagName)
		if err != nil {
			slog.Warn("migrate tags: query activities failed", "user_id", userID, "tag_name", tagName, "error", err)
			continue
		}

		// For each activity, insert into activity_tags (skip duplicates via ON CONFLICT)
		for rows.Next() {
			var activityID string
			if err := rows.Scan(&activityID); err != nil {
				slog.Warn("migrate tags: scan activity id failed", "user_id", userID, "tag_name", tagName, "error", err)
				continue
			}

			if _, execErr := db.Pool.Exec(ctx,
				"INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'migration') ON CONFLICT DO NOTHING",
				activityID, tagID); execErr != nil {
				slog.Warn("migrate tags: insert activity_tag failed", "activity_id", activityID, "tag_id", tagID, "error", execErr)
				// Continue with other activities
			}
		}
		rows.Close()
	}

	// Step 3: Update activity_count for all migrated tags
	if _, err := db.Pool.Exec(ctx, `
		UPDATE tags
		SET activity_count = (
			SELECT COUNT(DISTINCT activity_id)
			FROM activity_tags
			WHERE tag_id = tags.id
		)
		WHERE user_id = $1 AND category IN ('custom', 'weather')
	`, userID); err != nil {
		slog.Warn("migrate tags: update activity counts failed", "user_id", userID, "error", err)
		// Non-fatal, continue
	}

	return nil
}

// MergeTag merges sourceTagID into targetTagID in a single transaction:
//  1. All activity_tags rows pointing to sourceTagID → replaced by targetTagID (skip
//     if the activity already has targetTagID to avoid duplicate-key violation).
//  2. activities.tags TEXT[] cache: remove source tag name, add target tag name if
//     not already present.
//  3. The source tag is deleted.
//
// Returns the surviving (target) tag on success.
func (db *DB) MergeTag(ctx context.Context, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, recheckUsers, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit merge: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return tag, nil
}

// MergeTagTx is MergeTag in the caller's tx. A merge into a system modifier
// tag (Indoor) sets that flag on the source tag's activities through the
// tags trigger; their re-check is queued in tx and runs once the caller has
// committed (picked up by the lease sweep).
func (db *DB) MergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	tag, _, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	return tag, err
}

// mergeTagTx merges in tx and also returns the users to pass to
// StartQueuedRecompute after the commit.
func mergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*model.Tag, []string, error) {
	// 1. Resolve names of both tags and verify ownership.
	var targetName, sourceName string
	if err := tx.QueryRow(ctx,
		`SELECT name FROM tags WHERE id = $1 AND user_id = $2`,
		targetTagID, userID,
	).Scan(&targetName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("target tag not found")
		}
		return nil, nil, fmt.Errorf("get target tag: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT name FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	).Scan(&sourceName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, fmt.Errorf("source tag not found")
		}
		return nil, nil, fmt.Errorf("get source tag: %w", err)
	}
	if targetTagID == sourceTagID {
		return nil, nil, fmt.Errorf("target and source tag must differ")
	}

	// Block merge if source is a system tag
	var sourceIsSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT is_system FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	).Scan(&sourceIsSystem); err != nil {
		return nil, nil, fmt.Errorf("check source system: %w", err)
	}
	if sourceIsSystem {
		return nil, nil, fmt.Errorf("source_is_system")
	}

	// Block merge if source tag is referenced by an automation rule
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, nil, fmt.Errorf("set automation rule RLS context: %w", err)
	}
	var hasRule bool
	tx.QueryRow(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM automation_rules
			WHERE user_id = $1 AND actions::text LIKE '%' || $2::text || '%'
		)`,
		userID, sourceTagID,
	).Scan(&hasRule) //nolint:errcheck
	if hasRule {
		return nil, nil, fmt.Errorf("source_has_rule")
	}

	// The activities that carry the source tag get the target tag name. A
	// target that is a system modifier tag (Indoor) sets its flag through
	// the tags trigger, so their check inputs are watched (batch re-check).
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM activities
		 WHERE user_id = $1
		   AND ($2 = ANY(COALESCE(tags, '{}'))
		        OR id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $3))`,
		userID, sourceName, sourceTagID)
	if err != nil {
		return nil, nil, fmt.Errorf("merge tags: affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, fmt.Errorf("merge tags: affected activities: %w", err)
	}
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		return mergeTagActivitiesTx(ctx, tx, targetTagID, sourceTagID, targetName, sourceName, userID)
	})
	if err != nil {
		return nil, nil, err
	}

	// 4a. Migrate activity_tag_removals from source to target.
	_, err = tx.Exec(ctx, `
		UPDATE activity_tag_removals SET tag_id = $1
		WHERE tag_id = $2
		  AND activity_id NOT IN (SELECT activity_id FROM activity_tag_removals WHERE tag_id = $1)`,
		targetTagID, sourceTagID)
	if err != nil {
		return nil, nil, fmt.Errorf("migrate removals: %w", err)
	}
	_, err = tx.Exec(ctx,
		`DELETE FROM activity_tag_removals WHERE tag_id = $1`, sourceTagID)
	if err != nil {
		return nil, nil, fmt.Errorf("delete stale removals: %w", err)
	}

	// 4b. Delete the source tag.
	_, err = tx.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("delete source tag: %w", err)
	}

	// 5. Return the surviving target tag (with refreshed activity_count).
	t, err := scanTag(tx.QueryRow(ctx,
		`SELECT `+tagSelectCols+` FROM tags WHERE id = $1`,
		targetTagID,
	))
	if err != nil {
		return nil, nil, fmt.Errorf("get merged tag: %w", err)
	}

	return &t, recheckUsers, nil
}

// mergeTagActivitiesTx moves the source tag's activity links and tag-cache
// entries to the target tag (steps 2 and 3 of MergeTag).
func mergeTagActivitiesTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, targetName, sourceName, userID string) error {
	// 2. Move activity_tags rows: for activities that have source but not target,
	//    update the tag_id. For activities that already have both, just delete the
	//    source row (to avoid a unique constraint violation).
	_, err := tx.Exec(ctx, `
		UPDATE activity_tags
		SET tag_id = $1
		WHERE tag_id = $2
		  AND activity_id NOT IN (
		      SELECT activity_id FROM activity_tags WHERE tag_id = $1
		  )`,
		targetTagID, sourceTagID,
	)
	if err != nil {
		return fmt.Errorf("migrate activity_tags: %w", err)
	}
	// Delete any remaining rows that still reference sourceTagID (those activities
	// already had targetTagID so the UPDATE above skipped them).
	_, err = tx.Exec(ctx,
		`DELETE FROM activity_tags WHERE tag_id = $1`,
		sourceTagID,
	)
	if err != nil {
		return fmt.Errorf("delete orphan activity_tags: %w", err)
	}

	// Update activity_count for targetTagID (it now includes activities from sourceTagID)
	_, err = tx.Exec(ctx,
		`UPDATE tags
		 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
		 WHERE id = $1`,
		targetTagID)
	if err != nil {
		return fmt.Errorf("merge tags: update target count: %w", err)
	}

	// 3. Sync the denormalised activities.tags TEXT[] cache.
	//    Remove sourceName, add targetName (if not already present).
	_, err = tx.Exec(ctx, `
		UPDATE activities
		SET tags = array_append(
		              array_remove(tags, $1::text),
		              $2::text
		          )
		WHERE user_id = $3
		  AND $1 = ANY(tags)
		  AND NOT ($2 = ANY(tags))`,
		sourceName, targetName, userID,
	)
	if err != nil {
		return fmt.Errorf("update activities.tags (add target): %w", err)
	}
	// For activities that already had both names: just remove sourceName.
	_, err = tx.Exec(ctx, `
		UPDATE activities
		SET tags = array_remove(tags, $1::text)
		WHERE user_id = $2
		  AND $1 = ANY(tags)`,
		sourceName, userID,
	)
	if err != nil {
		return fmt.Errorf("update activities.tags (remove source): %w", err)
	}
	return nil
}

// DeleteOrphanTag removes a tag name from all activities.tags TEXT[] for a user.
// Used to clean up orphan tag names that have no corresponding tags table entry.
// Removing a system modifier name (Indoor) clears its flag through the tags
// trigger, so the check inputs of the affected activities are watched and a
// batch re-check is queued in the same transaction.
func (db *DB) DeleteOrphanTag(ctx context.Context, userID, tagName string) (int64, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	rows, err := tx.Query(ctx,
		`SELECT id::text FROM activities WHERE user_id = $1 AND $2 = ANY(tags)`, userID, tagName)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	var removed int64
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		result, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = array_remove(tags, $2)
			WHERE user_id = $1 AND $2 = ANY(tags)`,
			userID, tagName,
		)
		removed = result.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("delete orphan tag: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return removed, nil
}

// GetTagIDsByNamesAndCategory returns a map of tag names to tag IDs
// for tags matching the given user, category, and names (case-insensitive).
func (db *DB) GetTagIDsByNamesAndCategory(ctx context.Context, userID, category string, names []string) (map[string]string, error) {
	if len(names) == 0 {
		return make(map[string]string), nil
	}

	rows, err := db.Pool.Query(ctx,
		`SELECT id, name FROM tags WHERE user_id = $1 AND category = $2 AND name ILIKE ANY($3)`,
		userID, category, names)
	if err != nil {
		return nil, fmt.Errorf("query tags: %w", err)
	}
	defer rows.Close()

	result := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		result[name] = id
	}
	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return result, nil
}

// AssignActivitiesToTag links multiple activities to a tag (manual assignment).
// Activity IDs not owned by userID are silently dropped before any write.
//
// For registry-backed system modifier tags (Indoor / Pendeln / virtuell /
// cycling-only E-Bike) the function flips the corresponding modifier column
// inside WithSystemModifierTagSyncSuspended and lets the resync function
// repair activities.tags, the activity_tags junction, removal records, and
// activity_count atomically. For E-Bike specifically, non-cycling activities
// are filtered out so is_electric is never set on a running/walking row.
//
// For all other tags the function inserts activity_tags rows and updates the
// activities.tags TEXT[] cache as before.
//
// Returns the list of activity IDs the operation actually accepted (after
// user-scope and sport filtering). The caller MUST scope post-write side
// effects (RecordTagRemoval clears, file-path refresh, async backfill) to
// these IDs only.
func (db *DB) AssignActivitiesToTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	tagName, isSystem, err := db.resolveOwnedTagForSync(ctx, tagID, userID)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: resolve tag: %w", err)
	}

	owned, sportByID, err := db.ownedActivityIDsWithSport(ctx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: filter owned: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	if sync, ok := matchSystemModifierTagSync(tagName); ok && isSystem {
		accepted := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(accepted) == 0 {
			return nil, nil
		}
		if err := db.applyModifierFlagToActivities(ctx, userID, accepted, ModifierKey(sync.ModifierKey), true); err != nil {
			return nil, fmt.Errorf("assign activities to tag: system modifier path: %w", err)
		}
		return accepted, nil
	}

	// A plain tag can still carry a reserved modifier name (a user tag
	// created before the system tag was seeded); the tag trigger then
	// derives the modifier flag from the name, so the writes run under the
	// check-input watch.
	err = db.inPlainTagTx(ctx, func(tx pgx.Tx) ([]string, error) {
		return watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				if err := linkActivityTagExec(ctx, tx, actID, tagID, "manual"); err != nil {
					return fmt.Errorf("assign activities to tag: link %s: %w", actID, err)
				}
				// Keep denormalized TEXT[] cache in sync.
				// COALESCE guards against NULL tags array: NOT ($2 = ANY(NULL)) → NULL → FALSE, skips update.
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
					 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("assign activities to tag: update cache %s: %w", actID, err)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return owned, nil
}

// inPlainTagTx runs write in one transaction and, after the commit, starts
// the recompute job for the users write returns (the users whose queued
// value re-checks the transaction left).
func (db *DB) inPlainTagTx(ctx context.Context, write func(tx pgx.Tx) ([]string, error)) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("plain tag change: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	recheckUsers, err := write(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("plain tag change: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// UnassignActivitiesFromTag removes multiple activities from a tag.
// Activity IDs not owned by userID are silently dropped before any write.
//
// For registry-backed system modifier tags the function clears the modifier
// column inside WithSystemModifierTagSyncSuspended and lets resync repair
// the denormalized state. For all other tags the function deletes the
// junction rows, syncs the TEXT[] cache, and recomputes activity_count.
//
// Returns the list of activity IDs the operation actually accepted.
func (db *DB) UnassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}
	tagName, isSystem, err := db.resolveOwnedTagForSync(ctx, tagID, userID)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: resolve tag: %w", err)
	}

	owned, sportByID, err := db.ownedActivityIDsWithSport(ctx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: filter owned: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	if sync, ok := matchSystemModifierTagSync(tagName); ok && isSystem {
		// Apply the same OnlySportType filter on unassign as on assign so that
		// returning IDs from this function is semantically consistent: only IDs
		// where the modifier flag had (or could have had) an effect are included
		// in accepted. For unrestricted modifiers (Indoor, Pendeln, virtuell)
		// onlySportType is "" and filterActivitiesForModifierAssign returns owned
		// unchanged.
		accepted := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(accepted) == 0 {
			return nil, nil
		}
		if err := db.applyModifierFlagToActivities(ctx, userID, accepted, ModifierKey(sync.ModifierKey), false); err != nil {
			return nil, fmt.Errorf("unassign activities from tag: system modifier path: %w", err)
		}
		return accepted, nil
	}

	// Plain tags with a reserved modifier name: see AssignActivitiesToTag.
	err = db.inPlainTagTx(ctx, func(tx pgx.Tx) ([]string, error) {
		return watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				if _, err := tx.Exec(ctx,
					`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`,
					actID, tagID); err != nil {
					return fmt.Errorf("unassign activities from tag: delete %s: %w", actID, err)
				}
				// Keep denormalized TEXT[] cache in sync.
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_remove(tags, $2)
					 WHERE id = $1 AND user_id = $3`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("unassign activities from tag: update cache %s: %w", actID, err)
				}
			}

			// Update activity_count from junction table.
			if _, err := tx.Exec(ctx,
				`UPDATE tags
				 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
				 WHERE id = $1`,
				tagID); err != nil {
				return fmt.Errorf("unassign activities from tag: update count: %w", err)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return owned, nil
}

// AssignActivityToTagTx adds a plain (non-system) tag to the user's
// activity or removes it, in tx. A plain tag can carry a reserved modifier
// name (see AssignActivitiesToTag): the writes run under the check-input
// watch, and the users to pass to StartQueuedRecompute after the commit are
// returned.
func (db *DB) AssignActivityToTagTx(ctx context.Context, tx pgx.Tx, tagID, userID, activityID, mode string) ([]string, error) {
	var tagName string
	var isSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("agent tag activity: resolve tag: %w", err)
	}
	if isSystem {
		return nil, fmt.Errorf("SYSTEM_TAG_NOT_SUPPORTED")
	}
	var owned bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM activities WHERE id = $1 AND user_id = $2)`,
		activityID, userID,
	).Scan(&owned); err != nil {
		return nil, fmt.Errorf("agent tag activity: verify activity: %w", err)
	}
	if !owned {
		return nil, ErrActivityNotFound
	}
	if mode != "add" && mode != "remove" {
		return nil, fmt.Errorf("INVALID_MODE")
	}
	return watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
		if mode == "add" {
			if err := linkActivityTagExec(ctx, tx, activityID, tagID, "agent_tool"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
				 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
				activityID, tagName, userID); err != nil {
				return fmt.Errorf("agent tag activity: update cache: %w", err)
			}
			return nil
		}
		if _, err := tx.Exec(ctx,
			`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`,
			activityID, tagID); err != nil {
			return fmt.Errorf("agent tag activity: delete: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET tags = array_remove(tags, $2)
			 WHERE id = $1 AND user_id = $3`,
			activityID, tagName, userID); err != nil {
			return fmt.Errorf("agent tag activity: update cache: %w", err)
		}
		if _, err := tx.Exec(ctx,
			`UPDATE tags
			 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
			 WHERE id = $1`,
			tagID); err != nil {
			return fmt.Errorf("agent tag activity: update count: %w", err)
		}
		return nil
	})
}

// resolveOwnedTagForSync looks up the tag by id+user. The user-scope WHERE
// clause guarantees a same-name tag owned by another user is invisible: the
// caller's "Indoor" stays a regular custom tag for them and never gets
// treated as the current user's system sync tag.
func (db *DB) resolveOwnedTagForSync(ctx context.Context, tagID, userID string) (name string, isSystem bool, err error) {
	err = db.Pool.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&name, &isSystem)
	return
}

// ownedActivityIDsWithSport returns the subset of activityIDs that belong to
// userID, plus a side map of activity_id → sport_type for the cycling-only
// E-Bike filter. Order follows the input (modulo dropped IDs) so test
// fixtures and operator commands stay deterministic.
func (db *DB) ownedActivityIDsWithSport(ctx context.Context, userID string, activityIDs []string) ([]string, map[string]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := db.Pool.Query(ctx,
		`SELECT id::text, sport_type
		 FROM activities
		 WHERE user_id = $1 AND id = ANY($2)`,
		userID, activityIDs,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query owned activities: %w", err)
	}
	defer rows.Close()

	sportByID := make(map[string]string, len(activityIDs))
	for rows.Next() {
		var id, sport string
		if err := rows.Scan(&id, &sport); err != nil {
			return nil, nil, fmt.Errorf("scan owned activity: %w", err)
		}
		sportByID[id] = sport
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate owned activities: %w", err)
	}

	owned := make([]string, 0, len(sportByID))
	seen := make(map[string]struct{}, len(sportByID))
	for _, id := range activityIDs {
		if _, ok := sportByID[id]; !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		owned = append(owned, id)
	}
	return owned, sportByID, nil
}

// matchSystemModifierTagSync returns the registry entry whose SystemTagName
// equals tagName (case-sensitive — the registry intentionally pins exact
// strings like "E-Bike" / "virtuell"). The boolean is false when no entry
// matches.
func matchSystemModifierTagSync(tagName string) (systemModifierTagSync, bool) {
	if tagName == "" {
		return systemModifierTagSync{}, false
	}
	for _, sync := range systemModifierTagSyncs() {
		if sync.SystemTagName == tagName {
			return sync, true
		}
	}
	return systemModifierTagSync{}, false
}

// filterActivitiesForModifierAssign drops activities whose sport_type does
// not match an OnlySportType-restricted modifier (currently cycling-only
// E-Bike). For unrestricted modifiers (Indoor / Pendeln / virtuell) this
// returns owned unchanged.
func filterActivitiesForModifierAssign(owned []string, sportByID map[string]string, onlySportType string) []string {
	if onlySportType == "" {
		return owned
	}
	out := make([]string, 0, len(owned))
	for _, id := range owned {
		if sportByID[id] == onlySportType {
			out = append(out, id)
		}
	}
	return out
}

// ModifierKey identifies one of the four registry-backed system modifier
// columns on activities. Using a typed constant prevents string-typo bugs
// at the API surface.
type ModifierKey string

const (
	ModifierIndoor   ModifierKey = "is_indoor"
	ModifierCommute  ModifierKey = "is_commute"
	ModifierVirtual  ModifierKey = "is_virtual"
	ModifierElectric ModifierKey = "is_electric"
)

// Column returns the activities-table column name for this modifier key.
// The constant value is the column name verbatim. The indirection localizes
// the validation (which keys are recognized) to one place; it does NOT
// decouple the constant value from the column name.
func (k ModifierKey) Column() (string, bool) {
	switch k {
	case ModifierIndoor, ModifierCommute, ModifierVirtual, ModifierElectric:
		return string(k), true
	}
	return "", false
}

// applyModifierFlagToActivities flips a modifier column to value on the
// given (already-owned, already-sport-filtered) activity IDs and lets the
// resync function repair the denormalised tag surfaces. The whole
// modifier-flag-write + resync block runs in one transaction; either both
// succeed or neither does.
//
// The column name is derived from the registry, not hardcoded, so a future
// fifth modifier with tag_sync gets covered automatically once the
// systemModifierTagSyncDatabaseCoverage table is updated.
//
// The indoor and virtual flags are check inputs of the governed totals: the
// activities whose flag changed get a batch re-check queued in the same
// transaction (watchValueCheckInputsOfTx).
func (db *DB) applyModifierFlagToActivities(ctx context.Context, userID string, activityIDs []string, key ModifierKey, value bool) error {
	column, ok := key.Column()
	if !ok {
		return fmt.Errorf("apply modifier flag: unknown modifier key %q", key)
	}
	var recheckUsers []string
	err := db.WithSystemModifierTagSyncSuspended(ctx, "bulk_modifier_assign", activityIDs, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recheckUsers, err = watchValueCheckInputsOfTx(ctx, tx, userID, activityIDs, true, func() error {
			// SQL identifier comes from the registry, not user input — fmt.Sprintf
			// is safe here. validEnrichmentCols already covers these column names
			// for the enrichment path; the registry is the parallel allowlist.
			query := fmt.Sprintf(`UPDATE activities SET %s = $1 WHERE id = ANY($2::uuid[])`, column)
			if _, err := tx.Exec(ctx, query, value, activityIDs); err != nil {
				return fmt.Errorf("update modifier column %s: %w", column, err)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return err
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// LinkActivityTag links a tag to an activity with the given assignment type.
// If the link already exists, it's silently ignored (ON CONFLICT DO NOTHING).
// Also updates the tag's activity_count denormalized field.
func (db *DB) LinkActivityTag(ctx context.Context, activityID, tagID, assignedBy string) error {
	return linkActivityTagExec(ctx, db.Pool, activityID, tagID, assignedBy)
}

// linkActivityTagExec runs the LinkActivityTag SQL against any pgx querier
// (pool or tx). The tx-aware path is used by Stage1 inside the
// WithSystemModifierTagSyncSuspended helper so the link insert, the count
// refresh, and the modifier-tag resync all roll back together on failure.
func linkActivityTagExec(ctx context.Context, q systemModifierTagSyncQuerier, activityID, tagID, assignedBy string) error {
	// Insert link with ON CONFLICT DO NOTHING
	if _, err := q.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, $3)
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID, assignedBy); err != nil {
		return fmt.Errorf("link activity tag: %w", err)
	}

	// Update activity_count from junction table
	if _, err := q.Exec(ctx,
		`UPDATE tags
		 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
		 WHERE id = $1`,
		tagID); err != nil {
		return fmt.Errorf("link activity tag: update count: %w", err)
	}
	return nil
}

// RecordTagRemoval records that a user explicitly removed a system tag from an activity.
// This prevents enrichment from re-adding the tag later.
func (db *DB) RecordTagRemoval(ctx context.Context, activityID, tagID string) error {
	_, err := db.Pool.Exec(ctx,
		`INSERT INTO activity_tag_removals (activity_id, tag_id)
		 VALUES ($1, $2)
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID)
	return err
}

// ClearTagRemoval deletes a removal record, allowing enrichment to re-add the tag.
// Called when a user manually re-assigns a system tag to an activity.
func (db *DB) ClearTagRemoval(ctx context.Context, activityID, tagID string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
		activityID, tagID)
	return err
}

// IsTagRemovalRecorded checks whether a user has explicitly removed a system tag from an activity.
func (db *DB) IsTagRemovalRecorded(ctx context.Context, activityID, tagID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
		activityID, tagID).Scan(&exists)
	return exists, err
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

// GetSystemTagID returns the tag ID for a system tag by name.
func (db *DB) GetSystemTagID(ctx context.Context, userID, name string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx, `
		SELECT id FROM tags WHERE user_id = $1 AND name = $2 AND is_system = true`,
		userID, name).Scan(&id)
	return id, err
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
// applied. The review bumped this to regression case.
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
		tag, err := tx.Exec(ctx, `
			UPDATE automation_rules
			   SET name = $3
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
