package database

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

// tagSelectColsAliased returns the canonical column list for scanning model.Tag
// with an optional table alias (e.g. "" or "t"). Keep in sync with scanTag.
func tagSelectColsAliased(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	return p + `id, ` + p + `user_id, ` + p + `name, ` + p + `color, ` + p + `text_color, ` + p + `category, ` + p + `is_system, ` + p + `system_code, ` +
		p + `is_auto, ` + p + `conditions, ` + p + `condition_groups, ` + p + `conditions_logic, ` + p + `description, ` + p + `activity_count, ` + p + `created_at, ` +
		p + `lat, ` + p + `lng, ` + p + `has_automation, ` + p + `cover_file_id`
}

// tagSelectCols are the unaliased columns returned by tag queries.
var tagSelectCols = tagSelectColsAliased("")

// scanTag scans a tag row into a model.Tag.
func scanTag(row interface{ Scan(...any) error }) (model.Tag, error) {
	var t model.Tag
	err := row.Scan(
		&t.ID, &t.UserID, &t.Name, &t.Color, &t.TextColor,
		&t.Category, &t.IsSystem, &t.SystemCode, &t.IsAuto, &t.Conditions,
		&t.ConditionGroups, &t.ConditionsLogic,
		&t.Description, &t.ActivityCount, &t.CreatedAt,
		&t.Lat, &t.Lng, &t.HasAutomation, &t.CoverFileID,
	)
	return t, err
}

// ListSelectableTags returns only persisted tags from the tags table for userID
// (ordered by activity_count DESC, name ASC, enriched with tag zones) and never
// exposes synthetic empty-ID orphan rows.
func (db *DB) ListSelectableTags(ctx context.Context, userID string) ([]model.Tag, error) {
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
		if t.ID == "" {
			continue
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

	return tags, nil
}

// ListTags returns all tags for a user, ordered by activity_count DESC, name ASC,
// followed by synthetic orphan entries (category="orphan", id="") for unresolved
// legacy tag names in activities.tags so the tags management view can clean them up.
func (db *DB) ListTags(ctx context.Context, userID string) ([]model.Tag, error) {
	tags, err := db.ListSelectableTags(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Append orphan tags: tag names in activities.tags TEXT[] with no matching tags table entry.
	orphanRows, orphanErr := db.Pool.Query(ctx, `
		SELECT unnested.name, COUNT(DISTINCT a.id) AS activity_count
		FROM activities a
		CROSS JOIN LATERAL unnest(a.tags) AS unnested(name)
		WHERE a.user_id = $1
		  AND unnested.name != ''
		  AND NOT EXISTS (
		      SELECT 1 FROM tags t
		      WHERE t.user_id = $1 AND t.name = unnested.name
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
	rows, err := db.Pool.Query(ctx, `
		SELECT `+tagSelectCols+`
		FROM tags
		WHERE user_id = $1 AND lower(name) = lower($2)
		  AND category IN ('custom', 'standort', 'system', 'weather')
		ORDER BY (name = $2) DESC
		LIMIT 2`, userID, name)
	if err != nil {
		return nil, fmt.Errorf("find tag by name for agent: %w", err)
	}
	defer rows.Close()
	var found *model.Tag
	for rows.Next() {
		t, err := scanTag(rows)
		if err != nil {
			return nil, err
		}
		if t.Name == name {
			return &t, nil
		}
		if found != nil {
			return nil, fmt.Errorf("ambiguous tag name: use the exact spelling")
		}
		found = &t
	}
	return found, rows.Err()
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

// CreateTag creates a new tag for a user inside a lifecycle-serialized transaction.
func (db *DB) CreateTag(ctx context.Context, userID, name, color, textColor string, isAuto bool, conditions, conditionGroups []byte, conditionsLogic string, description *string, lat, lng *float64) (*model.Tag, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create tag: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, err := db.CreateTagTx(ctx, tx, userID, name, color, textColor, isAuto, conditions, conditionGroups, conditionsLogic, description, lat, lng)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create tag: commit: %w", err)
	}
	return tag, nil
}

func (db *DB) CreateTagTx(ctx context.Context, q Querier, userID, name, color, textColor string, isAuto bool, conditions, conditionGroups []byte, conditionsLogic string, description *string, lat, lng *float64) (*model.Tag, error) {
	if tx, ok := q.(pgx.Tx); ok {
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return nil, fmt.Errorf("create tag: %w", err)
		}
	}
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
		if isUniqueViolation(err, "") {
			return nil, ErrTagNameConflict
		}
		return nil, fmt.Errorf("create tag: %w", err)
	}
	return &t, nil
}

// UpdateTag updates an existing tag inside a transaction serialized by the
// per-user tag/automation lifecycle lock and deadlock-free lock ordering
// (activities before tags).
// lat and lng are treated as optional nullable fields:
//   - locationPresent=false → lat/lng columns not touched
//   - locationPresent=true, lat/lng=nil → SET lat=NULL, lng=NULL
//   - locationPresent=true, lat/lng=non-nil → SET lat=*lat, lng=*lng
func (db *DB) UpdateTag(ctx context.Context, tagID, userID, name, color, textColor string, isAuto *bool, conditions, conditionGroups *[]byte, conditionsLogic *string, description *string, lat, lng *float64, locationPresent bool) (*model.Tag, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("update tag: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	tag, err := db.UpdateTagTx(ctx, tx, tagID, userID, name, color, textColor, isAuto, conditions, conditionGroups, conditionsLogic, description, lat, lng, locationPresent)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("update tag: commit: %w", err)
	}
	return tag, nil
}

// UpdateTagTx updates an existing tag inside the caller's transaction.
// Enforces system-tag presentation-only edits (only color, text_color, and
// description may change on system tags) and deadlock-free lock ordering when
// renaming custom tags.
func (db *DB) UpdateTagTx(ctx context.Context, tx pgx.Tx, tagID, userID, name, color, textColor string, isAuto *bool, conditions, conditionGroups *[]byte, conditionsLogic *string, description *string, lat, lng *float64, locationPresent bool) (*model.Tag, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("update tag: %w", err)
	}

	var existingName string
	var existingIsSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&existingName, &existingIsSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("update tag: load existing: %w", err)
	}

	trimmedName := strings.TrimSpace(name)
	renaming := trimmedName != "" && trimmedName != existingName
	if existingIsSystem {
		if renaming {
			return nil, ErrSystemTagNameImmutable
		}
		if locationPresent || isAuto != nil || conditions != nil || conditionGroups != nil || conditionsLogic != nil {
			return nil, ErrSystemTagFieldImmutable
		}
	}

	if renaming {
		// Lock only this user's affected activities in deterministic PK order
		// BEFORE locking the tag row so lock order stays strictly
		// lifecycle -> activities -> tags without taking a table-wide lock on
		// activities that would block other users.
		if _, err := tx.Exec(ctx, `
			SELECT id FROM activities
			WHERE user_id = $1
			  AND ($2 = ANY(COALESCE(tags, '{}'))
			       OR id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $3))
			ORDER BY id
			FOR NO KEY UPDATE`,
			userID, existingName, tagID,
		); err != nil {
			return nil, fmt.Errorf("update tag: lock affected activities: %w", err)
		}
	}

	// Lock the tag row itself after any affected activities.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, tagID, userID); err != nil {
		return nil, fmt.Errorf("update tag: lock tag: %w", err)
	}

	b := newSetBuilder(3)

	// Only include name in the UPDATE SET list when actually renaming so
	// non-rename edits never fire BEFORE/AFTER UPDATE OF name triggers.
	if renaming && !existingIsSystem {
		b.Set("name", trimmedName)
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
		if bytes.Equal(bytes.TrimSpace(*conditions), []byte("null")) {
			b.Set("conditions", nil)
		} else {
			b.Set("conditions", *conditions)
		}
	}
	if conditionGroups != nil {
		if bytes.Equal(bytes.TrimSpace(*conditionGroups), []byte("null")) {
			b.Set("condition_groups", nil)
		} else {
			b.Set("condition_groups", *conditionGroups)
		}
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
		t, err := scanTag(tx.QueryRow(ctx,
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

	var prevUserLocked string
	if renaming {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('skadia.tag_rename_user_locked', true), '')`).Scan(&prevUserLocked); err != nil {
			return nil, fmt.Errorf("update tag: read user rename lock gate: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_user_locked', 'true', true)`); err != nil {
			return nil, fmt.Errorf("update tag: set user rename lock gate: %w", err)
		}
	}

	query := fmt.Sprintf(`
		UPDATE tags SET %s
		WHERE id = $1 AND user_id = $2
		RETURNING `+tagSelectCols,
		b.Clause(),
	)

	t, err := scanTag(tx.QueryRow(ctx, query, args...))
	if renaming {
		_, restoreErr := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_user_locked', $1, true)`, prevUserLocked)
		if err == nil && restoreErr != nil {
			return nil, fmt.Errorf("update tag: restore user rename lock gate: %w", restoreErr)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		if isUniqueViolation(err, "") {
			return nil, ErrTagNameConflict
		}
		return nil, fmt.Errorf("update tag: %w", err)
	}

	if renaming {
		if err := rewriteTagNameInAutomationRulesTx(ctx, tx, userID, existingName, trimmedName); err != nil {
			return nil, fmt.Errorf("update tag: %w", err)
		}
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

// DeleteTag deletes a custom tag in a transaction, stamps any referencing
// automation rules with an invalid_reference warning, and cleans activities.tags.
func (db *DB) DeleteTag(ctx context.Context, tagID, userID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete tag: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	recheckUsers, err := deleteTagTx(ctx, tx, tagID, userID)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete tag: commit: %w", err)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return nil
}

// DeleteTagTx deletes a custom tag inside the caller's transaction.
func (db *DB) DeleteTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string) error {
	_, err := deleteTagTx(ctx, tx, tagID, userID)
	return err
}

func deleteTagTx(ctx context.Context, tx pgx.Tx, tagID, userID string) ([]string, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("delete tag: %w", err)
	}

	var tagName string
	var isSystem bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("delete tag: load tag: %w", err)
	}
	if isSystem {
		return nil, ErrSystemTagProtected
	}

	// Deadlock-free lock order: lock affected activities in deterministic PK order BEFORE tags.
	rows, err := tx.Query(ctx, `
		SELECT id::text FROM activities
		WHERE user_id = $1
		  AND ($2 = ANY(COALESCE(tags, '{}'))
		       OR id IN (SELECT activity_id FROM activity_tags WHERE tag_id = $3))
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID, tagName, tagID,
	)
	if err != nil {
		return nil, fmt.Errorf("delete tag: lock affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("delete tag: collect affected activities: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 AND user_id = $2 FOR UPDATE`, tagID, userID); err != nil {
		return nil, fmt.Errorf("delete tag: lock tag: %w", err)
	}

	// Mark referencing automation rules (both UUID and exact legacy name refs)
	// so they never become silently broken.
	ruleRefs, err := listTagAutomationRuleRefsWithNameTx(ctx, tx, userID, tagID, tagName)
	if err != nil {
		return nil, fmt.Errorf("delete tag: list rule refs: %w", err)
	}
	if len(ruleRefs) > 0 {
		ruleIDs := make([]string, len(ruleRefs))
		for i, r := range ruleRefs {
			ruleIDs[i] = r.ID
		}
		if _, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET last_warning_at = NOW(),
			    last_warning_code = 'invalid_reference',
			    last_warning_message = 'Referenced tag was deleted'
			WHERE id = ANY($1::uuid[])
			  AND user_id = $2
			  AND COALESCE(last_warning_code, '') IN ('', 'invalid_reference')`,
			ruleIDs, userID,
		); err != nil {
			return nil, fmt.Errorf("delete tag: mark referencing rules: %w", err)
		}
	}

	result, err := tx.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("delete tag: %w", err)
	}
	if result.RowsAffected() == 0 {
		return nil, ErrNotFound
	}

	// Clean denormalized activities.tags cache inside watchValueCheckInputsOfTx
	// with skadia.tag_rename_in_progress saved and restored safely.
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		if len(affected) == 0 {
			return nil
		}
		var prevRename string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('skadia.tag_rename_in_progress', true), '')`).Scan(&prevRename); err != nil {
			return fmt.Errorf("delete tag: read rename gate: %w", err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_in_progress', 'true', true)`); err != nil {
			return fmt.Errorf("delete tag: set rename gate: %w", err)
		}
		_, execErr := tx.Exec(ctx,
			`UPDATE activities SET tags = array_remove(tags, $1) WHERE user_id = $2 AND $1 = ANY(tags)`,
			tagName, userID,
		)
		_, restoreErr := tx.Exec(ctx, `SELECT set_config('skadia.tag_rename_in_progress', $1, true)`, prevRename)
		if execErr != nil {
			return fmt.Errorf("delete tag: clean activities.tags: %w", execErr)
		}
		if restoreErr != nil {
			return fmt.Errorf("delete tag: restore rename gate: %w", restoreErr)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return recheckUsers, nil
}

type TagDeleteImpact struct {
	ActivityAssignments int  `json:"activity_assignments"`
	HasZone             bool `json:"has_zone"`
	RouteLinks          int  `json:"route_links"`
	RemovalHistory      int  `json:"removal_history"`
	AutomationRuleRefs  int  `json:"automation_rule_refs"`
}

func (db *DB) GetTagDeleteImpact(ctx context.Context, userID, tagID string) (*TagDeleteImpact, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var owned bool
	var tagName string
	var impact TagDeleteImpact
	err = tx.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM tags WHERE id = $1 AND user_id = $2) AS owned,
			COALESCE((SELECT name FROM tags WHERE id = $1 AND user_id = $2), '') AS tag_name,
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
	).Scan(&owned, &tagName, &impact.ActivityAssignments, &impact.HasZone, &impact.RouteLinks, &impact.RemovalHistory)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: %w", err)
	}
	if !owned {
		return nil, ErrNotFound
	}
	refs, err := listTagAutomationRuleRefsWithNameTx(ctx, tx, userID, tagID, tagName)
	if err != nil {
		return nil, fmt.Errorf("get tag delete impact: rule refs: %w", err)
	}
	impact.AutomationRuleRefs = len(refs)
	return &impact, nil
}

// GetTagsByActivity returns all tags assigned to an activity via the activity_tags junction table.
func (db *DB) GetTagsByActivity(ctx context.Context, activityID string) ([]model.Tag, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+tagSelectColsAliased("t")+`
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

// MergeTag merges sourceTagID into targetTagID in a single transaction.
// Returns the surviving (target) tag on success.
func (db *DB) MergeTag(ctx context.Context, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	res, err := db.MergeTagWithResult(ctx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	return res.Tag, nil
}

// MergeTagWithResult merges sourceTagID into targetTagID in a single
// transaction and returns the surviving tag plus the complete pre-merge
// activity snapshots for unbounded post-commit side-effect reconciliation.
func (db *DB) MergeTagWithResult(ctx context.Context, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	res, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit merge: %w", err)
	}
	db.StartQueuedRecompute(ctx, res.RecheckUsers...)
	return res, nil
}

// MergeTagTx is MergeTag in the caller's tx.
func (db *DB) MergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*model.Tag, error) {
	res, err := mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
	if err != nil {
		return nil, err
	}
	return res.Tag, nil
}

// MergeTagTxWithResult merges sourceTagID into targetTagID inside tx and
// returns the surviving tag plus the complete affected activity IDs, locked
// pre-merge snapshots, and queued-recheck users for post-commit reconciliation.
func (db *DB) MergeTagTxWithResult(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	return mergeTagTx(ctx, tx, targetTagID, sourceTagID, userID)
}

// loadAndLockTagSnapshotsTx captures pre-write activity state under the same
// row locks as the mutation. A merge selects by source tag, bulk edits by ID.
func loadAndLockTagSnapshotsTx(ctx context.Context, tx pgx.Tx, userID, sourceName, sourceTagID string, ids []string) ([]string, map[string]*model.Activity, error) {
	rows, err := tx.Query(ctx, `
		SELECT
			a.id::text,
			a.user_id::text,
			COALESCE(a.sport_type, ''),
			a.sub_type,
			COALESCE(a.is_indoor, false),
			COALESCE(a.is_virtual, false),
			COALESCE(a.is_electric, false),
			COALESCE(a.is_commute, false),
			COALESCE(a.has_gps, false),
			COALESCE(a.is_group_secondary, false),
			COALESCE(a.exclude_from_heatmap, false),
			COALESCE(a.exclude_from_stats, false),
			COALESCE(a.exclude_lift_subtraction, false),
			a.title,
			COALESCE(a.title_is_manual, false),
			a.description,
			COALESCE(a.tags, '{}'),
			(SELECT aga.gear_id::text
			 FROM activity_gear_assignments aga
			 WHERE aga.activity_id = a.id AND aga.user_id = a.user_id AND aga.role_key = 'primary'
			 LIMIT 1),
			COALESCE(a.visibility, ''),
			a.workout_feel,
			a.workout_rpe,
			COALESCE(a.is_manual_entry, false),
			a.source,
			a.location_lat,
			a.location_lng,
			a.distance_m,
			a.elevation_gain_m,
			a.parent_id::text,
			a.file_id::text
		FROM activities a
		WHERE a.user_id = $1
		  AND (a.id = ANY($4::uuid[]) OR ($4::uuid[] IS NULL AND (
		      $2 = ANY(COALESCE(a.tags, '{}'))
		      OR a.id IN (SELECT activity_id FROM activity_tags WHERE tag_id = NULLIF($3, '')::uuid)
		  )))
		ORDER BY a.id
		FOR NO KEY UPDATE`,
		userID, sourceName, sourceTagID, ids,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("merge tags: affected activities: %w", err)
	}
	defer rows.Close()

	var affected []string
	snapshots := make(map[string]*model.Activity)
	for rows.Next() {
		var a model.Activity
		if err := rows.Scan(
			&a.ID,
			&a.UserID,
			&a.SportType,
			&a.SubType,
			&a.IsIndoor,
			&a.IsVirtual,
			&a.IsElectric,
			&a.IsCommute,
			&a.HasGPS,
			&a.IsGroupSecondary,
			&a.ExcludeFromHeatmap,
			&a.ExcludeFromStats,
			&a.ExcludeLiftSubtraction,
			&a.Title,
			&a.TitleIsManual,
			&a.Description,
			&a.Tags,
			&a.GearID,
			&a.Visibility,
			&a.WorkoutFeel,
			&a.WorkoutRpe,
			&a.IsManualEntry,
			&a.Source,
			&a.LocationLat,
			&a.LocationLng,
			&a.DistanceM,
			&a.ElevationGainM,
			&a.ParentID,
			&a.FileID,
		); err != nil {
			return nil, nil, fmt.Errorf("merge tags: scan affected activity: %w", err)
		}
		affected = append(affected, a.ID)
		snap := a
		snapshots[a.ID] = &snap
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("merge tags: iterate affected activities: %w", err)
	}
	return affected, snapshots, nil
}

// mergeTagTx merges sourceTagID into targetTagID inside tx, returning the
// surviving tag, complete locked pre-merge activity snapshots, and recheck users.
func mergeTagTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, userID string) (*MergeTagResult, error) {
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("merge tags: %w", err)
	}
	if targetTagID == sourceTagID {
		return nil, fmt.Errorf("target and source tag must differ")
	}

	// 1. Resolve metadata of both tags and verify ownership.
	var targetName, targetCategory, sourceName string
	var targetIsSystem, sourceIsSystem bool
	var targetSystemCode *string
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, category, system_code FROM tags WHERE id = $1 AND user_id = $2`,
		targetTagID, userID,
	).Scan(&targetName, &targetIsSystem, &targetCategory, &targetSystemCode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("target tag not found")
		}
		return nil, fmt.Errorf("get target tag: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	).Scan(&sourceName, &sourceIsSystem); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("source tag not found")
		}
		return nil, fmt.Errorf("get source tag: %w", err)
	}

	// Block merge if source is a system tag.
	if sourceIsSystem {
		return nil, &TagMergeConflictError{Reason: "source_is_system"}
	}

	// 2. Lock ALL affected activities in deterministic PK order BEFORE locking
	//    tags or rewriting rules, capturing complete pre-merge snapshots.
	affected, beforeSnapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, sourceName, sourceTagID, nil)
	if err != nil {
		return nil, err
	}

	// Lock the complete set of user tags in deterministic PK order BEFORE
	// rewriting rules, modifying junctions, resyncing modifiers, or refreshing
	// has_automation so no subset-before-superset lock inversion can occur.
	if _, err := tx.Exec(ctx,
		`SELECT 1 FROM tags WHERE user_id = $1 ORDER BY id FOR UPDATE`,
		userID,
	); err != nil {
		return nil, fmt.Errorf("merge tags: lock tags: %w", err)
	}

	// 3. Rewrite and validate referencing automation rules atomically.
	_, rewrittenRules, conflicts, err := planMergeTagRulesTx(ctx, tx, userID, sourceTagID, sourceName, targetTagID, targetName, targetIsSystem, targetCategory, true)
	if err != nil {
		return nil, fmt.Errorf("merge tags: plan rules: %w", err)
	}
	if len(conflicts) > 0 {
		return nil, &TagMergeConflictError{
			Reason:           "rule_conflict",
			ConflictingRules: conflicts,
		}
	}
	for _, rw := range rewrittenRules {
		r := rw.rule
		if _, err := tx.Exec(ctx, `
			UPDATE automation_rules
			SET conditions = $1,
			    condition_groups = $2,
			    actions = $3,
			    branches = $4
			WHERE id = $5 AND user_id = $6`,
			r.Conditions, r.ConditionGroups, r.Actions, r.Branches, r.ID, userID,
		); err != nil {
			return nil, fmt.Errorf("merge tags: rewrite rule %s: %w", r.ID, err)
		}
	}

	targetCode := ""
	if targetIsSystem && targetSystemCode != nil {
		targetCode = *targetSystemCode
	}
	targetIsModifier := IsSystemModifierCode(targetCode)

	// 4. Move activity links and denormalized tag cache under check-input watch.
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, affected, true, func() error {
		return mergeTagActivitiesTx(ctx, tx, targetTagID, sourceTagID, targetName, sourceName, targetCode, userID, affected)
	})
	if err != nil {
		return nil, err
	}

	// 5a. Reconcile activity_tag_removals atomically with active-assignment precedence:
	//     an active target assignment always wins over removal history (no simultaneous
	//     assigned + removed state for either source->target or target->source conflict).
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_tag_removals atr
		WHERE atr.tag_id = $1
		  AND EXISTS (
		      SELECT 1 FROM activity_tags atg
		      WHERE atg.activity_id = atr.activity_id AND atg.tag_id = $1
		  )`,
		targetTagID,
	); err != nil {
		return nil, fmt.Errorf("clear conflicting target removals: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tag_removals (activity_id, tag_id, removed_at)
		SELECT atr.activity_id, $1, atr.removed_at
		FROM activity_tag_removals atr
		JOIN activities a ON a.id = atr.activity_id AND a.user_id = $3
		WHERE atr.tag_id = $2
		  AND NOT EXISTS (
		      SELECT 1 FROM activity_tags atg
		      WHERE atg.activity_id = atr.activity_id AND atg.tag_id = $1
		  )
		ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		targetTagID, sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("migrate removals: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM activity_tag_removals WHERE tag_id = $1`, sourceTagID,
	); err != nil {
		return nil, fmt.Errorf("delete stale removals: %w", err)
	}

	// 5b. Migrate route_tags before deleting source tag.
	if _, err := tx.Exec(ctx, `
		INSERT INTO route_tags (route_id, tag_id)
		SELECT rt.route_id, $1
		FROM route_tags rt
		JOIN planned_routes pr ON pr.id = rt.route_id AND pr.user_id = $3
		WHERE rt.tag_id = $2
		ON CONFLICT (route_id, tag_id) DO NOTHING`,
		targetTagID, sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("migrate route_tags: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM route_tags WHERE tag_id = $1`, sourceTagID); err != nil {
		return nil, fmt.Errorf("delete source route_tags: %w", err)
	}

	// 5c. Migrate tag_zones if target has none (preserve target zone if it already exists).
	if _, err := tx.Exec(ctx, `
		UPDATE tag_zones
		SET tag_id = $1, updated_at = NOW()
		WHERE tag_id = $2
		  AND NOT EXISTS (SELECT 1 FROM tag_zones WHERE tag_id = $1)`,
		targetTagID, sourceTagID,
	); err != nil {
		return nil, fmt.Errorf("migrate tag_zones: %w", err)
	}

	// 5d. Delete the source tag.
	if _, err := tx.Exec(ctx,
		`DELETE FROM tags WHERE id = $1 AND user_id = $2`,
		sourceTagID, userID,
	); err != nil {
		return nil, fmt.Errorf("delete source tag: %w", err)
	}

	// 5e. Recompute has_automation so targetTag reflects any rewritten rules immediately.
	if err := RefreshTagAutomationTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("merge tags: refresh automation state: %w", err)
	}

	// 6. Return the surviving target tag (with refreshed activity_count and has_automation).
	t, err := scanTag(tx.QueryRow(ctx,
		`SELECT `+tagSelectCols+` FROM tags WHERE id = $1`,
		targetTagID,
	))
	if err != nil {
		return nil, fmt.Errorf("get merged tag: %w", err)
	}

	return &MergeTagResult{
		Tag:              &t,
		AffectedIDs:      affected,
		BeforeSnapshots:  beforeSnapshots,
		TargetIsModifier: targetIsModifier,
		RecheckUsers:     recheckUsers,
	}, nil
}

// mergeTagActivitiesTx moves the source tag's activity links and tag-cache
// entries to the target tag. When the target is a system modifier tag, respects
// modifier constraints (such as cycling-only E-Bike) and finishes with
// skadia_resync_system_modifier_tags on all affected activities. For ordinary
// targets, derives both activity_tags and activities.tags canonically for every
// affected activity (repairing both array-only and junction-only drift).
func mergeTagActivitiesTx(ctx context.Context, tx pgx.Tx, targetTagID, sourceTagID, targetName, sourceName, targetSystemCode, userID string, affected []string) error {
	if sync, isModifier := tags.SystemTagSyncByModifierKey(targetSystemCode); isModifier {
		// Remove source tag from activities.tags and activity_tags for all affected rows.
		if _, err := tx.Exec(ctx,
			`DELETE FROM activity_tags WHERE tag_id = $1`,
			sourceTagID,
		); err != nil {
			return fmt.Errorf("delete source activity_tags: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = array_remove(tags, $1::text)
			WHERE user_id = $2 AND $1 = ANY(tags)`,
			sourceName, userID,
		); err != nil {
			return fmt.Errorf("remove source tag from activities.tags: %w", err)
		}
		if len(affected) > 0 {
			col, ok := ModifierKey(sync.ModifierKey).Column()
			if !ok {
				return fmt.Errorf("unknown modifier column %q", sync.ModifierKey)
			}
			// Apply modifier flag only to eligible activities (e.g. cycling-only for E-Bike).
			if sync.OnlySportType != "" {
				if _, err := tx.Exec(ctx,
					fmt.Sprintf(`UPDATE activities SET %s = true WHERE id = ANY($1::uuid[]) AND user_id = $2 AND sport_type = $3`, col),
					affected, userID, sync.OnlySportType,
				); err != nil {
					return fmt.Errorf("merge tags: set modifier %s: %w", col, err)
				}
			} else {
				if _, err := tx.Exec(ctx,
					fmt.Sprintf(`UPDATE activities SET %s = true WHERE id = ANY($1::uuid[]) AND user_id = $2`, col),
					affected, userID,
				); err != nil {
					return fmt.Errorf("merge tags: set modifier %s: %w", col, err)
				}
			}
			if _, err := tx.Exec(ctx, `SELECT * FROM skadia_resync_system_modifier_tags($1::uuid[])`, affected); err != nil {
				return fmt.Errorf("merge tags: resync modifier tags: %w", err)
			}
		}
		return nil
	}

	// Non-modifier target tag:
	// 1. Move existing source activity_tags rows where target is not yet linked.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_tags
		SET tag_id = $1
		WHERE tag_id = $2
		  AND activity_id NOT IN (
		      SELECT activity_id FROM activity_tags WHERE tag_id = $1
		  )`,
		targetTagID, sourceTagID,
	); err != nil {
		return fmt.Errorf("migrate activity_tags: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM activity_tags WHERE tag_id = $1`,
		sourceTagID,
	); err != nil {
		return fmt.Errorf("delete orphan activity_tags: %w", err)
	}

	// 2. Materialize target junction for any affected activity that only had
	//    sourceName in activities.tags (repairs legacy array-only drift).
	if len(affected) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
			SELECT a.id, $1, 'manual'
			FROM activities a
			WHERE a.id = ANY($2::uuid[]) AND a.user_id = $3
			ON CONFLICT (activity_id, tag_id) DO NOTHING`,
			targetTagID, affected, userID,
		); err != nil {
			return fmt.Errorf("materialize merged activity_tags: %w", err)
		}

		// 3. Canonically synchronize activities.tags for ALL affected activities
		//    (removing sourceName and ensuring targetName is present, repairing
		//    both array-only and junction-only drift).
		if _, err := tx.Exec(ctx, `
			UPDATE activities
			SET tags = CASE
				WHEN $2 = ANY(array_remove(COALESCE(tags, '{}'), $1::text))
					THEN array_remove(COALESCE(tags, '{}'), $1::text)
				ELSE array_append(array_remove(COALESCE(tags, '{}'), $1::text), $2::text)
			END
			WHERE id = ANY($3::uuid[]) AND user_id = $4`,
			sourceName, targetName, affected, userID,
		); err != nil {
			return fmt.Errorf("update activities.tags canonically: %w", err)
		}
	}
	return nil
}

// DeleteOrphanTag removes a tag name from all activities.tags TEXT[] for a user.
// Used to clean up orphan tag names that have no corresponding tags table entry.
// Refuse a stale cleanup request once the name belongs to a real tag.
func (db *DB) DeleteOrphanTag(ctx context.Context, userID, tagName string) (int64, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return 0, fmt.Errorf("delete orphan tag: %w", err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tags WHERE user_id = $1 AND name = $2)`, userID, tagName).Scan(&exists); err != nil {
		return 0, fmt.Errorf("check orphan tag: %w", err)
	}
	if exists {
		return 0, ErrTagNameConflict
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text FROM activities WHERE user_id = $1 AND $2 = ANY(tags) ORDER BY id FOR NO KEY UPDATE`, userID, tagName)
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	affected, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("delete orphan tag: affected activities: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM tags
		WHERE user_id = $1
		  AND is_system IS TRUE
		  AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
		ORDER BY id
		FOR NO KEY UPDATE`, userID); err != nil {
		return 0, fmt.Errorf("delete orphan tag: lock modifier tags: %w", err)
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

// ChangeTagAssignmentsWithSnapshots returns the accepted IDs and, for modifier
// writes, the locked before images needed to reconcile derived activity data.
func (db *DB) ChangeTagAssignmentsWithSnapshots(ctx context.Context, tagID, userID string, ids []string, assign bool) ([]string, map[string]*model.Activity, error) {
	before := make(map[string]*model.Activity)
	change := db.unassignActivitiesFromTag
	if assign {
		change = db.assignActivitiesToTag
	}
	accepted, err := change(ctx, tagID, userID, ids, before)
	return accepted, before, err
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
	return db.assignActivitiesToTag(ctx, tagID, userID, activityIDs, nil)
}

func (db *DB) assignActivitiesToTag(ctx context.Context, tagID, userID string, activityIDs []string, before map[string]*model.Activity) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	m := db.syncMetrics
	if m == nil {
		m = defaultSyncMetrics()
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Level 1: per-user tag/automation lifecycle lock MUST be acquired first.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("assign activities to tag: %w", err)
	}

	// Unlocked tag metadata lookup (safe under lifecycle lock; preserves Level 2 -> Level 3 order).
	var tagName, systemCode string
	var isSystem, hasAutomation bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, COALESCE(system_code, ''), has_automation FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem, &systemCode, &hasAutomation); err != nil {
		return nil, fmt.Errorf("assign activities to tag: resolve tag: %w", err)
	}

	// Level 2: lock owned activities in deterministic PK order and read live sport_type under lock.
	owned, sportByID, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("assign activities to tag: lock activities: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	var (
		accepted     []string
		recheckUsers []string
		resyncRes    *modifierResyncCounts
		gateStart    time.Time
	)

	if sync, ok := tags.SystemTagSyncByModifierKey(systemCode); ok && isSystem {
		// Recheck sport_type eligibility INSIDE the locked transaction so concurrent
		// sport changes can never receive an ineligible modifier flag.
		eligible := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(eligible) == 0 {
			return nil, nil
		}
		if before != nil {
			_, snapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, "", "", eligible)
			if err != nil {
				return nil, fmt.Errorf("snapshot modifier activities: %w", err)
			}
			maps.Copy(before, snapshots)
		}
		gateStart = time.Now()
		accepted, recheckUsers, resyncRes, err = db.applyModifierFlagToActivities(
			ctx, tx, userID, eligible, ModifierKey(sync.ModifierKey), sync.OnlySportType, true,
		)
		if err != nil {
			return nil, fmt.Errorf("assign activities to tag: system modifier path: %w", err)
		}
	} else {
		// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
		tagName, _, _, _, err = lockTagWithModifiersTx(ctx, tx, tagID, userID)
		if err != nil {
			return nil, fmt.Errorf("assign activities to tag: lock tag: %w", err)
		}
		accepted = owned
		recheckUsers, err = watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				if err := linkActivityTagNoCountExec(ctx, tx, actID, tagID, "manual"); err != nil {
					return fmt.Errorf("assign activities to tag: link %s: %w", actID, err)
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
					actID, tagID); err != nil {
					return fmt.Errorf("assign activities to tag: clear removal %s: %w", actID, err)
				}
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
					 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("assign activities to tag: update cache %s: %w", actID, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("assign activities to tag: commit: %w", err)
	}
	if resyncRes != nil {
		if !gateStart.IsZero() {
			m.skipGateActiveSeconds.Observe(time.Since(gateStart).Seconds())
		}
		m.recordResyncMetrics("bulk_modifier_assign", len(accepted),
			resyncRes.junctionsInserted, resyncRes.junctionsDeleted, resyncRes.tagsPromoted, resyncRes.removalsDropped, resyncRes.systemTagsSeeded)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return accepted, nil
}

// shouldRecordTagRemoval reports whether removing a tag assignment must record
// an activity_tag_removals row to prevent automatic re-attachment.
func shouldRecordTagRemoval(isSystem, hasAutomation bool, assignedBy string) bool {
	if isSystem || hasAutomation {
		return true
	}
	switch assignedBy {
	case "rule", "system", "enrichment", "auto", "migration":
		return true
	}
	return false
}

func (db *DB) UnassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string) ([]string, error) {
	return db.unassignActivitiesFromTag(ctx, tagID, userID, activityIDs, nil)
}

func (db *DB) unassignActivitiesFromTag(ctx context.Context, tagID, userID string, activityIDs []string, before map[string]*model.Activity) ([]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil
	}

	m := db.syncMetrics
	if m == nil {
		m = defaultSyncMetrics()
	}

	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Level 1: per-user tag/automation lifecycle lock MUST be acquired first.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: %w", err)
	}

	// Unlocked tag metadata lookup (safe under lifecycle lock; preserves Level 2 -> Level 3 order).
	var tagName, systemCode string
	var isSystem, hasAutomation bool
	if err := tx.QueryRow(ctx,
		`SELECT name, is_system, COALESCE(system_code, ''), has_automation FROM tags WHERE id = $1 AND user_id = $2`,
		tagID, userID,
	).Scan(&tagName, &isSystem, &systemCode, &hasAutomation); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: resolve tag: %w", err)
	}

	// Level 2: lock owned activities in deterministic PK order and read live sport_type under lock.
	owned, sportByID, err := ownedActivityIDsWithSportLockedTx(ctx, tx, userID, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("unassign activities from tag: lock activities: %w", err)
	}
	if len(owned) == 0 {
		return nil, nil
	}

	var (
		accepted     []string
		recheckUsers []string
		resyncRes    *modifierResyncCounts
		gateStart    time.Time
	)

	if sync, ok := tags.SystemTagSyncByModifierKey(systemCode); ok && isSystem {
		// Recheck sport_type eligibility INSIDE the locked transaction.
		eligible := filterActivitiesForModifierAssign(owned, sportByID, sync.OnlySportType)
		if len(eligible) == 0 {
			return nil, nil
		}
		if before != nil {
			_, snapshots, err := loadAndLockTagSnapshotsTx(ctx, tx, userID, "", "", eligible)
			if err != nil {
				return nil, fmt.Errorf("snapshot modifier activities: %w", err)
			}
			maps.Copy(before, snapshots)
		}
		gateStart = time.Now()
		accepted, recheckUsers, resyncRes, err = db.applyModifierFlagToActivities(
			ctx, tx, userID, eligible, ModifierKey(sync.ModifierKey), sync.OnlySportType, false,
		)
		if err != nil {
			return nil, fmt.Errorf("unassign activities from tag: system modifier path: %w", err)
		}
	} else {
		// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
		var liveIsSystem, liveHasAutomation bool
		tagName, liveIsSystem, _, liveHasAutomation, err = lockTagWithModifiersTx(ctx, tx, tagID, userID)
		if err != nil {
			return nil, fmt.Errorf("unassign activities from tag: lock tag: %w", err)
		}
		accepted = owned
		recheckUsers, err = watchValueCheckInputsOfTx(ctx, tx, userID, owned, true, func() error {
			for _, actID := range owned {
				var assignedBy string
				delErr := tx.QueryRow(ctx,
					`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
					actID, tagID,
				).Scan(&assignedBy)
				if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
					return fmt.Errorf("unassign activities from tag: delete %s: %w", actID, delErr)
				}
				if delErr == nil && shouldRecordTagRemoval(liveIsSystem, liveHasAutomation, assignedBy) {
					if _, err := tx.Exec(ctx,
						`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
						actID, tagID); err != nil {
						return fmt.Errorf("unassign activities from tag: record removal %s: %w", actID, err)
					}
				}
				if _, err := tx.Exec(ctx,
					`UPDATE activities SET tags = array_remove(tags, $2)
					 WHERE id = $1 AND user_id = $3 AND $2 = ANY(COALESCE(tags, '{}'))`,
					actID, tagName, userID); err != nil {
					return fmt.Errorf("unassign activities from tag: update cache %s: %w", actID, err)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("unassign activities from tag: commit: %w", err)
	}
	if resyncRes != nil {
		if !gateStart.IsZero() {
			m.skipGateActiveSeconds.Observe(time.Since(gateStart).Seconds())
		}
		m.recordResyncMetrics("bulk_modifier_assign", len(accepted),
			resyncRes.junctionsInserted, resyncRes.junctionsDeleted, resyncRes.tagsPromoted, resyncRes.removalsDropped, resyncRes.systemTagsSeeded)
	}
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return accepted, nil
}

// AssignActivityToTagTx adds a plain (non-system) tag to the user's activity
// or removes it, in tx. Acquires locks in global lifecycle -> activities -> tags
// (complete set including all 4 modifier system tags) order before reading live
// tag name and automation metadata, and maintains activity_tag_removals atomically.
func (db *DB) AssignActivityToTagTx(ctx context.Context, tx pgx.Tx, tagID, userID, activityID, mode string) ([]string, error) {
	if mode != "add" && mode != "remove" {
		return nil, fmt.Errorf("INVALID_MODE")
	}
	// Level 1: per-user tag/automation lifecycle lock FIRST.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("agent tag activity: %w", err)
	}
	// Level 2: lock activity BEFORE tags.
	var actExists bool
	if err := tx.QueryRow(ctx,
		`SELECT true FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		activityID, userID,
	).Scan(&actExists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrActivityNotFound
		}
		return nil, fmt.Errorf("agent tag activity: lock activity: %w", err)
	}
	// Level 3: lock target tag UNION all 4 modifier system tags in one sorted query.
	tagName, isSystem, _, hasAutomation, err := lockTagWithModifiersTx(ctx, tx, tagID, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("agent tag activity: lock tag: %w", err)
	}
	if isSystem {
		return nil, fmt.Errorf("SYSTEM_TAG_NOT_SUPPORTED")
	}
	return watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
		if mode == "add" {
			if err := linkActivityTagNoCountExec(ctx, tx, activityID, tagID, "agent_tool"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
				activityID, tagID); err != nil {
				return fmt.Errorf("agent tag activity: clear removal: %w", err)
			}
			if _, err := tx.Exec(ctx,
				`UPDATE activities SET tags = array_append(COALESCE(tags, '{}'), $2)
				 WHERE id = $1 AND user_id = $3 AND NOT ($2 = ANY(COALESCE(tags, '{}')))`,
				activityID, tagName, userID); err != nil {
				return fmt.Errorf("agent tag activity: update cache: %w", err)
			}
			return nil
		}
		var assignedBy string
		delErr := tx.QueryRow(ctx,
			`DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2 RETURNING assigned_by`,
			activityID, tagID,
		).Scan(&assignedBy)
		if delErr != nil && !errors.Is(delErr, pgx.ErrNoRows) {
			return fmt.Errorf("agent tag activity: delete: %w", delErr)
		}
		if delErr == nil && shouldRecordTagRemoval(isSystem, hasAutomation, assignedBy) {
			if _, err := tx.Exec(ctx,
				`INSERT INTO activity_tag_removals (activity_id, tag_id) VALUES ($1, $2) ON CONFLICT (activity_id, tag_id) DO NOTHING`,
				activityID, tagID); err != nil {
				return fmt.Errorf("agent tag activity: record removal: %w", err)
			}
		}
		if _, err := tx.Exec(ctx,
			`UPDATE activities SET tags = array_remove(tags, $2)
			 WHERE id = $1 AND user_id = $3 AND $2 = ANY(COALESCE(tags, '{}'))`,
			activityID, tagName, userID); err != nil {
			return fmt.Errorf("agent tag activity: update cache: %w", err)
		}
		return nil
	})
}

// lockTagWithModifiersTx locks tagID together with all 4 registry-backed system
// modifier tags for userID in ONE deterministic PK-ordered query
// (ORDER BY id FOR NO KEY UPDATE) so no transaction can ever lock a subset of
// tags before a trigger or resync locks the modifier superset.
func lockTagWithModifiersTx(ctx context.Context, tx pgx.Tx, tagID, userID string) (name string, isSystem bool, systemCode string, hasAutomation bool, err error) {
	rows, err := tx.Query(ctx, `
		SELECT id::text, name, is_system, COALESCE(system_code, ''), has_automation
		FROM tags
		WHERE user_id = $1
		  AND (
		      id = $2
		      OR (is_system IS TRUE AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric'))
		  )
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID, tagID,
	)
	if err != nil {
		return "", false, "", false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var id, n, code string
		var sys, hasAuto bool
		if scanErr := rows.Scan(&id, &n, &sys, &code, &hasAuto); scanErr != nil {
			return "", false, "", false, scanErr
		}
		if strings.EqualFold(id, tagID) {
			name, isSystem, systemCode, hasAutomation = n, sys, code, hasAuto
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, "", false, err
	}
	if !found {
		return "", false, "", false, pgx.ErrNoRows
	}
	return name, isSystem, systemCode, hasAutomation, nil
}

// ownedActivityIDsWithSportLockedTx locks the owned subset of activityIDs in
// deterministic PK order FOR NO KEY UPDATE inside tx and preserves input order.
func ownedActivityIDsWithSportLockedTx(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) ([]string, map[string]string, error) {
	if len(activityIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT id::text, sport_type
		 FROM activities
		 WHERE user_id = $1 AND id = ANY($2)
		 ORDER BY id
		 FOR NO KEY UPDATE`,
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

type modifierResyncCounts struct {
	junctionsInserted int
	junctionsDeleted  int
	tagsPromoted      int
	removalsDropped   int
	systemTagsSeeded  int
}

// applyModifierFlagToActivities flips a modifier column to value on the
// locked, owned, sport-filtered activity IDs inside tx (with ownership and
// sport_type enforced in the UPDATE predicate as well), then runs
// skadia_resync_system_modifier_tags on ONLY the actually matched activity IDs.
//
// Callers must already hold LockUserTagAutomationLifecycleTx(userID) and
// FOR NO KEY UPDATE locks on activityIDs in deterministic PK order.
func (db *DB) applyModifierFlagToActivities(
	ctx context.Context,
	tx pgx.Tx,
	userID string,
	activityIDs []string,
	key ModifierKey,
	onlySportType string,
	value bool,
) ([]string, []string, *modifierResyncCounts, error) {
	column, ok := key.Column()
	if !ok {
		return nil, nil, nil, fmt.Errorf("apply modifier flag: unknown modifier key %q", key)
	}

	// Level 3: lock all 4 modifier system tags in deterministic PK order BEFORE
	// setting the skip gate and running resync.
	if _, err := tx.Exec(ctx, `
		SELECT 1 FROM tags
		WHERE user_id = $1
		  AND is_system IS TRUE
		  AND system_code IN ('is_indoor', 'is_commute', 'is_virtual', 'is_electric')
		ORDER BY id
		FOR NO KEY UPDATE`,
		userID,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("lock modifier tags: %w", err)
	}

	if _, err := tx.Exec(ctx, `SET LOCAL skadia.skip_system_modifier_tag_sync = 'true'`); err != nil {
		return nil, nil, nil, fmt.Errorf("set skip flag: %w", err)
	}

	matchedSet := make(map[string]struct{}, len(activityIDs))
	recheckUsers, err := watchValueCheckInputsOfTx(ctx, tx, userID, activityIDs, true, func() error {
		var (
			rows pgx.Rows
			qErr error
		)
		if onlySportType != "" {
			query := fmt.Sprintf(
				`UPDATE activities SET %s = $1 WHERE id = ANY($2::uuid[]) AND user_id = $3 AND sport_type = $4 RETURNING id::text`,
				column,
			)
			rows, qErr = tx.Query(ctx, query, value, activityIDs, userID, onlySportType)
		} else {
			query := fmt.Sprintf(
				`UPDATE activities SET %s = $1 WHERE id = ANY($2::uuid[]) AND user_id = $3 RETURNING id::text`,
				column,
			)
			rows, qErr = tx.Query(ctx, query, value, activityIDs, userID)
		}
		if qErr != nil {
			return fmt.Errorf("update modifier column %s: %w", column, qErr)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				return fmt.Errorf("scan updated activity %s: %w", column, scanErr)
			}
			matchedSet[id] = struct{}{}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, nil, nil, err
	}

	accepted := make([]string, 0, len(matchedSet))
	for _, id := range activityIDs {
		if _, ok := matchedSet[id]; ok {
			accepted = append(accepted, id)
		}
	}
	if len(accepted) == 0 {
		return nil, recheckUsers, nil, nil
	}

	var counts modifierResyncCounts
	if err := tx.QueryRow(ctx,
		`SELECT junctions_inserted, junctions_deleted, tags_promoted, removals_dropped, system_tags_seeded
		 FROM skadia_resync_system_modifier_tags($1::uuid[])`,
		accepted,
	).Scan(
		&counts.junctionsInserted,
		&counts.junctionsDeleted,
		&counts.tagsPromoted,
		&counts.removalsDropped,
		&counts.systemTagsSeeded,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("resync: %w", err)
	}
	return accepted, recheckUsers, &counts, nil
}

// recomputeTagActivityCountTx locks the target tag row FOR NO KEY UPDATE in a
// separate statement before recounting activity_count from activity_tags so
// READ COMMITTED always evaluates the subquery under a fresh post-lock snapshot
// without deadlocking against FK FOR KEY SHARE locks on activity_tags.
func recomputeTagActivityCountTx(ctx context.Context, tx pgx.Tx, tagID string) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM tags WHERE id = $1 FOR NO KEY UPDATE`, tagID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`UPDATE tags
		 SET activity_count = (SELECT COUNT(DISTINCT activity_id) FROM activity_tags WHERE tag_id = $1)
		 WHERE id = $1`,
		tagID)
	return err
}

// LinkActivityTag links a tag to an activity with the given assignment type.
// If the link already exists, it's silently ignored (ON CONFLICT DO NOTHING).
// tags.activity_count is maintained by trg_activity_tags_after_insert.
func (db *DB) LinkActivityTag(ctx context.Context, activityID, tagID, assignedBy string) error {
	return linkActivityTagNoCountExec(ctx, db.Pool, activityID, tagID, assignedBy)
}

func linkActivityTagNoCountExec(ctx context.Context, q systemModifierTagSyncQuerier, activityID, tagID, assignedBy string) error {
	if _, err := q.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, $3)
		 ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID, assignedBy); err != nil {
		return fmt.Errorf("link activity tag: %w", err)
	}
	return nil
}

// linkActivityTagExec runs the LinkActivityTag SQL inside tx with an explicit
// pre-locked activity_count recount. Used by LinkActivityTagTx inside suspended
// modifier-sync transactions where trg_activity_tags_after_insert is skipped.
func linkActivityTagExec(ctx context.Context, tx pgx.Tx, activityID, tagID, assignedBy string) error {
	if err := linkActivityTagNoCountExec(ctx, tx, activityID, tagID, assignedBy); err != nil {
		return err
	}
	if err := recomputeTagActivityCountTx(ctx, tx, tagID); err != nil {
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
		if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
			return err
		}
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
