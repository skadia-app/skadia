package database

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// tagSelectColsAliased returns the canonical column list for scanning model.Tag
// with an optional table alias (e.g. "" or "t"). Keep in sync with scanTag.
func tagSelectColsAliased(alias string) string {
	p := ""
	if alias != "" {
		p = alias + "."
	}
	return p + `id, ` + p + `user_id, ` + p + `name, ` + p + `color, ` + p + `text_color, ` + p + `category, ` + p + `is_system, ` + p + `system_code, ` +
		p + `is_auto, ` + p + `conditions, ` + p + `condition_groups, ` + p + `conditions_logic, ` + p + `description, ` + p + `created_at, ` +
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
		&t.Description, &t.CreatedAt,
		&t.Lat, &t.Lng, &t.HasAutomation, &t.CoverFileID,
	)
	return t, err
}

// ListTags returns all tags for a user, ordered by activity count DESC, name ASC,
// followed by synthetic orphan entries (category="orphan", id="") for unresolved
// legacy tag names in activities.tags so the tags management view can clean them up.
func (db *DB) ListTags(ctx context.Context, userID string) ([]model.CountedTag, error) {
	// Tag names in activities.tags TEXT[] with no matching tags table entry.
	rows, err := db.Pool.Query(ctx, `
		SELECT DISTINCT unnested.name
		FROM activities a
		CROSS JOIN LATERAL unnest(a.tags) AS unnested(name)
		WHERE a.user_id = $1
		  AND unnested.name != ''
		  AND NOT EXISTS (
		      SELECT 1 FROM tags t
		      WHERE t.user_id = $1 AND t.name = unnested.name
		  )
		ORDER BY unnested.name`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list orphan tags: %w", err)
	}
	orphans, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list orphan tags: %w", err)
	}
	return db.listTags(ctx, userID, orphans)
}

// listTags returns the tags of the user, then one entry per orphan name.
func (db *DB) listTags(ctx context.Context, userID string, orphans []string) ([]model.CountedTag, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+tagSelectCols+` FROM tags WHERE user_id = $1 ORDER BY name, id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Tag, error) { return scanTag(row) })
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	byID, byName, err := tagActivityCounts(ctx, db.Pool, userID, nil, orphans)
	if err != nil {
		return nil, err
	}

	// Zones are optional: log and continue without them.
	zones, err := db.getTagZonesByUserID(ctx, userID)
	if err != nil {
		slog.Warn("list tags: failed to load zones", "error", err)
	}
	tags := make([]model.CountedTag, 0, len(stored)+len(orphans))
	for _, tag := range stored {
		tag.Zone = zones[tag.ID]
		tags = append(tags, model.CountedTag{Tag: tag, ActivityCount: byID[tag.ID]})
	}
	for _, name := range orphans {
		tags = append(tags, model.CountedTag{
			UserID:        userID,
			Name:          name,
			Color:         "#9CA3AF",
			TextColor:     "#FFFFFF",
			Category:      "orphan",
			ActivityCount: byName[name],
		})
	}
	// Stable: the database has put the names in order, so that two lists of the
	// same tags are equal.
	mostUsedFirst := func(a, b model.CountedTag) int { return cmp.Compare(b.ActivityCount, a.ActivityCount) }
	slices.SortStableFunc(tags[:len(stored)], mostUsedFirst)
	slices.SortStableFunc(tags[len(stored):], mostUsedFirst)
	return tags, nil
}

// WithActivityCounts adds the number of activities to tags of the user. That
// reads all recordings of the account, so call it after a write has been
// committed, not while its locks are held.
func (db *DB) WithActivityCounts(ctx context.Context, userID string, tags []model.Tag) ([]model.CountedTag, error) {
	counted := make([]model.CountedTag, len(tags))
	if len(tags) == 0 {
		return counted, nil
	}
	ids := make([]string, len(tags))
	for i, tag := range tags {
		ids[i] = tag.ID
	}
	byID, _, err := tagActivityCounts(ctx, db.Pool, userID, ids, nil)
	if err != nil {
		return nil, err
	}
	for i, tag := range tags {
		counted[i] = model.CountedTag{Tag: tag, ActivityCount: byID[tag.ID]}
	}
	return counted, nil
}

// tagActivityCounts returns how many activities of the user have the tags with
// these ids, or all tags if there are none, and how many have these names in
// activities.tags. Both are missing if there is no activity.
func tagActivityCounts(ctx context.Context, q Querier, userID string, ids, names []string) (byID, byName map[string]int, err error) {
	args := []any{userID}
	tags := ""
	if len(ids) > 0 {
		args = append(args, ids)
		tags = "SELECT unnest($2::uuid[])"
	}
	query := `WITH ` + contributionsSQL(CountingTotals, "$1") + `
		SELECT tag_id::text, '' AS name, activity_count FROM (` + tagCountsOfContributionsSQL(tags) + `) tagged`
	if len(names) > 0 {
		args = append(args, names)
		query += `
		UNION ALL
		SELECT '', name, activity_count FROM (` + tagNameCountsOfContributionsSQL("$1", "$"+strconv.Itoa(len(args))) + `) named`
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("count activities of tags: %w", err)
	}
	byID, byName = map[string]int{}, map[string]int{}
	var id, name string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&id, &name, &count}, func() error {
		if id != "" {
			byID[id] = count
		} else {
			byName[name] = count
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("count activities of tags: %w", err)
	}
	return byID, byName, nil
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

// FindTagByNameForAgent uses the same snapshot as the activity selection.
func FindTagByNameForAgent(ctx context.Context, q Querier, userID, name string) (*model.Tag, error) {
	rows, err := q.Query(ctx, `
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
			return nil, ErrAmbiguousTagName
		}
		found = &t
	}
	return found, rows.Err()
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

// $1 is the tag and $2 the owner. Count recordings, including each linked
// member of a group, without consulting the denormalized name list.
const directTagAssignmentsSQL = `(
	SELECT COUNT(*) FROM activity_tags at
	JOIN activities a ON a.id = at.activity_id AND a.user_id = $2
	WHERE at.tag_id = $1)`

// TagUpdateTarget reads only the information needed for a proposed change.
// During a write the caller holds the lifecycle lock. Do not lock the tag
// here: UpdateTagTx must lock affected activities first for a rename.
func TagUpdateTarget(ctx context.Context, q Querier, tagID, userID string, location bool) (name string, assignments int, err error) {
	var system bool
	err = q.QueryRow(ctx, `SELECT name, is_system, CASE WHEN $3 THEN `+directTagAssignmentsSQL+` ELSE 0 END
		FROM tags WHERE id = $1 AND user_id = $2`, tagID, userID, location).Scan(&name, &system, &assignments)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrNotFound
	}
	if err != nil {
		return "", 0, fmt.Errorf("read tag update target: %w", err)
	}
	if location && system {
		return "", 0, ErrSystemTagFieldImmutable
	}
	return name, assignments, nil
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
		if err := dbaccount.SetLocal(ctx, tx, "skadia.tag_rename_user_locked", "true"); err != nil {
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
		restoreErr := dbaccount.SetLocal(ctx, tx, "skadia.tag_rename_user_locked", prevUserLocked)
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

// GetSystemTagID returns the tag ID for a system tag by name.
func (db *DB) GetSystemTagID(ctx context.Context, userID, name string) (string, error) {
	var id string
	err := db.Pool.QueryRow(ctx, `
		SELECT id FROM tags WHERE user_id = $1 AND name = $2 AND is_system = true`,
		userID, name).Scan(&id)
	return id, err
}
