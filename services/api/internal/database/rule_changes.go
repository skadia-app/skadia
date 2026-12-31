package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

// RuleChanges accumulates inputs affected by committed actions for one activity.
// Per-action row locks can see writes that the surrounding snapshots miss.
type RuleChanges struct {
	Totals, Heatmap, BestEfforts, RunningForm, Sidecar, FilePath bool
}

func (c *RuleChanges) record(field string, before, after activityWriteInputs) {
	if c == nil {
		return
	}
	sport := before.totals != after.totals || before.electric != after.electric
	c.Totals = c.Totals || sport
	c.Heatmap = c.Heatmap || before.heatmap != after.heatmap
	c.BestEfforts = c.BestEfforts || sport
	c.RunningForm = c.RunningForm || before.running != after.running
	c.Sidecar = c.Sidecar || c.Heatmap || c.BestEfforts || before.excluded != after.excluded
	c.FilePath = c.FilePath || sport
	switch field {
	case "visibility":
		c.Sidecar = true
	case "add_tag", "remove_tag", "remove_tag_retract", "is_commute":
		c.Sidecar, c.FilePath = true, true
	case "set_name_template":
		// Generated titles affect the path. Only manual titles are saved in metadata.
		c.FilePath = true
	}
}

type RuleChangeOptions struct {
	// OverrideTagRemovals allows a manual run to restore a removed assignment.
	OverrideTagRemovals bool
	// OverrideManual lets the user's own rule run replace values set by hand.
	OverrideManual bool
	Changes        *RuleChanges
}

// ApplyRuleChange applies a single rule change to an activity owned by userID.
// Every write is scoped to (activity id, user_id); tag and gear references are
// resolved inside the activity owner's tenant only.
//
// field "remove_tag_retract" is the system-rule retraction variant of
// remove_tag: it only deletes rule/system/enrichment-provenance junctions and
// leaves manually assigned tags untouched.
//
// A change that alters a check input of the governed totals (the sport
// tuple, the indoor or virtual flag, directly or through a system tag)
// queues a re-check of the activity in the same transaction, as a manual
// activity update does (watchValueCheckInputsTx).
//
// Returns mutated=true only when committed database state actually changed.
func (db *DB) ApplyRuleChange(ctx context.Context, userID, activityID, field string, value any) (bool, error) {
	_, mutated, err := db.ApplyRuleChangeWithOptions(ctx, userID, activityID, field, value, RuleChangeOptions{})
	return mutated, err
}

// ApplyRuleChangeWithOptions also returns the write it applied. Values set by
// hand can leave less than the rule asked for.
func (db *DB) ApplyRuleChangeWithOptions(ctx context.Context, userID, activityID, field string, value any, opts RuleChangeOptions) (rules.ActivityChange, bool, error) {
	write := rules.ActivityChange{Field: field, Value: value}
	switch field {
	case "set_name_template", "prepend_title", "append_title", "set_description":
		edit, ok := value.(rules.TextEdit)
		if title, isTitle := value.(string); isTitle && field == "set_name_template" {
			edit, ok = rules.TextEdit{Text: rules.CleanTitle(title)}, true
		}
		if !ok {
			return write, false, fmt.Errorf("%s requires a resolved text edit", field)
		}
		_, changed, err := db.ApplyRuleText(ctx, userID, activityID, field, edit, opts.Changes)
		return write, changed, err
	case "gear_id":
		gearID, ok := value.(string)
		if !ok {
			return write, false, fmt.Errorf("gear_id rule change: value must be a UUID string, got %T", value)
		}
		changed, err := db.applyRuleGearChange(ctx, userID, activityID, gearID, false)
		if changed && opts.Changes != nil {
			opts.Changes.Sidecar = true
		}
		return write, changed, err
	case "notify":
		// Handled upstream in ApplyRulesToActivity (requires userID).
		// ApplyRuleChange is intentionally not called for this field; this case
		// exists only so the default branch never fires for "notify".
		return write, false, nil
	case "webhook":
		// Handled upstream in ApplyRulesToActivity (requires HTTP call).
		// ApplyRuleChange is intentionally not called for this field; this case
		// exists only so the default branch never fires for "webhook".
		return write, false, nil
	}
	return db.applyRuleActivityWrite(ctx, userID, activityID, write, opts)
}

func (db *DB) applyRuleActivityWrite(ctx context.Context, userID, activityID string, write rules.ActivityChange, opts RuleChangeOptions) (rules.ActivityChange, bool, error) {
	field := write.Field
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return write, false, fmt.Errorf("%s rule change: begin: %w", field, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Level 1: acquire per-user tag/automation lifecycle lock FIRST before any
	// activity or tag row locks so concurrent rule writes, tag renames/deletes/
	// merges, and activity edits follow one unified lock hierarchy.
	if err := LockUserTagAutomationLifecycleTx(ctx, tx, userID); err != nil {
		return write, false, fmt.Errorf("%s rule change: %w", field, err)
	}
	// Level 2: lock target activity row BEFORE watchValueCheckInputsTx reads its
	// snapshot and before any tag row locks are acquired.
	origins, err := lockRuleValueOriginsTx(ctx, tx, userID, activityID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return write, false, fmt.Errorf("%s rule change: lock activity: %w", field, err)
	}
	write, allowed := origins.admit(write, opts.OverrideManual)
	if !allowed {
		return write, false, nil
	}
	var mutated bool
	var before, after activityWriteInputs
	recheckUsers, err := watchValueCheckInputsTx(ctx, tx, activityID, userID, func() error {
		var applyErr error
		mutated, applyErr = applyRuleActivityChangeTx(ctx, tx, userID, activityID, write, origins.protected(opts), opts)
		return applyErr
	}, func(b, a activityWriteInputs) { before, after = b, a })
	if err != nil {
		return write, false, err
	}
	if mutated {
		if err := origins.releaseChangedTx(ctx, tx, userID, activityID, opts.OverrideManual); err != nil {
			return write, false, fmt.Errorf("%s rule change: %w", field, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return write, false, fmt.Errorf("%s rule change: commit: %w", field, err)
	}
	if mutated {
		opts.Changes.record(field, before, after)
	}
	db.StartCountingRefresh(ctx, userID)
	db.StartQueuedRecompute(ctx, recheckUsers...)
	return write, mutated, nil
}

// applyRuleActivityChangeTx writes a rule change other than gear_id to the
// user's activity in tx and reports whether any row actually changed. A
// modifier tag stays as it is when protected lists its flag.
func applyRuleActivityChangeTx(ctx context.Context, tx pgx.Tx, userID, activityID string, write rules.ActivityChange, protected []string, opts RuleChangeOptions) (bool, error) {
	field, value := write.Field, write.Value
	switch field {
	case "add_tag":
		tagID, ok := value.(string)
		if !ok {
			return false, fmt.Errorf("add_tag value must be a tag_id string")
		}
		return applyRuleAddTagTx(ctx, tx, userID, activityID, tagID, protected, opts.OverrideTagRemovals)
	case "remove_tag", "remove_tag_retract":
		tagID, ok := value.(string)
		if !ok {
			return false, fmt.Errorf("%s value must be a tag_id string", field)
		}
		return applyRuleRemoveTagTx(ctx, tx, userID, activityID, tagID, protected, field == "remove_tag_retract")
	case "visibility":
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET visibility = $1 WHERE id = $2 AND user_id = $3 AND visibility IS DISTINCT FROM $1`,
			value, activityID, userID)
		return ct.RowsAffected() > 0, err
	case "sport_type", "sport_tuple":
		return applyRuleSportChangeTx(ctx, tx, userID, activityID, field, value)
	case "sub_type":
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET sub_type = $1 WHERE id = $2 AND user_id = $3 AND sub_type IS DISTINCT FROM $1`,
			value, activityID, userID)
		return ct.RowsAffected() > 0, err
	case "intensity":
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET intensity = $1 WHERE id = $2 AND user_id = $3 AND intensity IS DISTINCT FROM $1`,
			value, activityID, userID)
		return ct.RowsAffected() > 0, err
	case "counting":
		c, ok := value.(rules.CountingChange)
		fields := c.Fields()
		if !ok || len(fields) == 0 {
			return false, errors.New("counting requires a nonempty counting change")
		}
		sets, changed := ruleCountingClauses(fields)
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET `+sets+`
			 WHERE id = $2 AND user_id = $3 AND (`+changed+`)`,
			fields[0].Value, activityID, userID)
		return ct.RowsAffected() > 0, err
	case "is_indoor", "is_electric", "is_virtual", "is_commute", "is_round_trip", "hide_map":
		if _, allowed := rules.AllowedSetFieldBoolColumns[field]; !allowed {
			return false, fmt.Errorf("%s rule change: column is not writable by rules", field)
		}
		b, ok := value.(bool)
		if !ok {
			return false, fmt.Errorf("%s rule change: value must be a bool, got %T", field, value)
		}
		if field == "is_virtual" && b {
			ct, err := tx.Exec(ctx,
				`UPDATE activities SET is_virtual = true, exclude_from_heatmap = true
				 WHERE id = $1 AND user_id = $2
				   AND (is_virtual IS DISTINCT FROM true OR exclude_from_heatmap IS DISTINCT FROM true)`,
				activityID, userID)
			return ct.RowsAffected() > 0, err
		}
		col := pgx.Identifier{field}.Sanitize()
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET `+col+` = $1 WHERE id = $2 AND user_id = $3 AND `+col+` IS DISTINCT FROM $1`,
			b, activityID, userID)
		return ct.RowsAffected() > 0, err
	default:
		return false, fmt.Errorf("unknown field: %s", field)
	}
}

func ruleCountingClauses(fields []rules.ActivityChange) (string, string) {
	// All selected areas share one value. Protect virtual recordings
	// within the heatmap expression, leaving the other areas writable.
	var sets, changed []string
	for _, change := range fields {
		col := pgx.Identifier{change.Field}.Sanitize()
		expr := "$1::boolean"
		if change.Field == "exclude_from_heatmap" {
			expr = "($1::boolean OR COALESCE(is_virtual, false))"
		}
		sets = append(sets, col+" = "+expr)
		changed = append(changed, col+" IS DISTINCT FROM "+expr)
	}
	return strings.Join(sets, ", "), strings.Join(changed, " OR ")
}

func applyRuleSportChangeTx(ctx context.Context, tx pgx.Tx, userID, activityID, field string, value any) (bool, error) {
	if field == "sport_type" {
		rawSportType, ok := value.(string)
		if !ok {
			return false, fmt.Errorf("sport_type value must be a string")
		}
		tuple, _, err := sport.NormalizeSelectableSportTuple(rawSportType, "")
		if err != nil {
			return false, err
		}
		// Guard: don't override manually set sport types
		isManual, found, err := ruleSportTypeIsManual(ctx, tx, userID, activityID)
		if err != nil || !found || isManual {
			return false, err
		}
		ct, err := tx.Exec(ctx,
			`UPDATE activities SET sport_type = $1, sub_type = NULL WHERE id = $2 AND user_id = $3 AND (sport_type IS DISTINCT FROM $1 OR sub_type IS NOT NULL)`,
			tuple.SportType, activityID, userID)
		return ct.RowsAffected() > 0, err
	}
	tuple, ok := value.(rules.SportTupleChange)
	if !ok {
		return false, fmt.Errorf("sport_tuple value must be a SportTupleChange")
	}
	isManual, found, err := ruleSportTypeIsManual(ctx, tx, userID, activityID)
	if err != nil || !found || isManual {
		return false, err
	}
	normalized, _, err := sport.NormalizeSelectableSportTuple(tuple.SportType, tuple.SubType)
	if err != nil {
		return false, err
	}
	ct, err := tx.Exec(ctx,
		`UPDATE activities SET sport_type = $1, sub_type = NULLIF($2, '') WHERE id = $3 AND user_id = $4 AND (sport_type IS DISTINCT FROM $1 OR sub_type IS DISTINCT FROM NULLIF($2, ''))`,
		normalized.SportType, normalized.SubType, activityID, userID)
	return ct.RowsAffected() > 0, err
}

// RuleSportTypeProtected applies to the sport at the time of the write.
// A preceding action may have turned the activity into a multisport parent.
func RuleSportTypeProtected(manual bool, sportType string, hasParent bool) bool {
	return manual || (sportType == "multisport" && !hasParent)
}

// ruleSportTypeIsManual checks the current row. A missing or unowned activity
// returns found=false.
func ruleSportTypeIsManual(ctx context.Context, tx pgx.Tx, userID, activityID string) (isManual, found bool, err error) {
	var sportType string
	var hasParent bool
	err = tx.QueryRow(ctx,
		`SELECT COALESCE(sport_type_is_manual, false), COALESCE(sport_type, ''), parent_id IS NOT NULL
		 FROM activities WHERE id = $1 AND user_id = $2`,
		activityID, userID,
	).Scan(&isManual, &sportType, &hasParent)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("resolve sport_type_is_manual: %w", err)
	}
	return RuleSportTypeProtected(isManual, sportType, hasParent), true, nil
}

type lockedRuleTagContext struct {
	tagName    string
	isSystem   bool
	systemCode string
	sportType  string
	isVirtual  bool
}

// lockRuleActivityAndTagTx acquires locks in global activities -> tags order (including all modifier tags)
// before reading the live activity modifier context, tag name, and system
// metadata so concurrent tag renames or activity edits cannot leave stale
// names in activities.tags or violate modifier invariants.
func lockRuleActivityAndTagTx(ctx context.Context, tx pgx.Tx, userID, activityID, tagID string) (lockedRuleTagContext, bool, error) {
	var rc lockedRuleTagContext
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(sport_type, ''), COALESCE(is_virtual, false)
		 FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`,
		activityID, userID,
	).Scan(&rc.sportType, &rc.isVirtual); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedRuleTagContext{}, false, nil
		}
		return lockedRuleTagContext{}, false, fmt.Errorf("lock activity: %w", err)
	}
	var err error
	rc.tagName, rc.isSystem, rc.systemCode, _, err = lockTagWithModifiersTx(ctx, tx, tagID, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedRuleTagContext{}, false, nil
		}
		return lockedRuleTagContext{}, false, fmt.Errorf("lock tag: %w", err)
	}
	return rc, true, nil
}

// applyRuleAddTagTx links a tag to the user's activity in tx and reports
// whether either the junction table or the denormalized tags array changed.
func applyRuleAddTagTx(ctx context.Context, tx pgx.Tx, userID, activityID, tagID string, protected []string, overrideRemovals bool) (bool, error) {
	// Note: adding eligible system modifier tags via this path triggers
	// sync_system_flags_and_tags which keeps boolean flags and tags in sync.
	rc, found, err := lockRuleActivityAndTagTx(ctx, tx, userID, activityID, tagID)
	if err != nil {
		return false, fmt.Errorf("add_tag: resolve tag: %w", err)
	}
	if !found {
		slog.Warn("add_tag: tag not found for activity owner, skipping", "tag_id", tagID, "activity_id", activityID)
		return false, nil
	}
	if rc.isSystem && slices.Contains(protected, rc.systemCode) {
		return false, nil
	}
	// Enforce modifier eligibility before mutating activity_tags, activities.tags,
	// or activity_tag_removals (e.g. is_electric is valid for cycling only).
	if allowed, _ := tags.ModifierTagActionAllowed("add_tag", rc.isSystem, rc.systemCode, tags.ModifierActivityState{
		SportType: rc.sportType,
		IsVirtual: rc.isVirtual,
	}); !allowed {
		return false, nil
	}
	// Respect activity_tag_removals for all tags (system and custom/auto tags)
	// unless an explicit manual run opted into override_tag_removals.
	if !overrideRemovals {
		var removed bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2)`,
			activityID, tagID,
		).Scan(&removed); err != nil {
			return false, fmt.Errorf("add_tag: check tag removals: %w", err)
		}
		if removed {
			return false, nil // User explicitly removed this tag — skip
		}
	}
	insCT, err := tx.Exec(ctx,
		`INSERT INTO activity_tags (activity_id, tag_id, assigned_by)
		 VALUES ($1, $2, 'rule') ON CONFLICT (activity_id, tag_id) DO NOTHING`,
		activityID, tagID)
	if err != nil {
		return false, fmt.Errorf("add_tag: insert junction: %w", err)
	}
	updCT, err := tx.Exec(ctx,
		`UPDATE activities SET tags = array_append(tags, $1)
		 WHERE id = $2 AND user_id = $3 AND NOT ($1 = ANY(COALESCE(tags, '{}')))`,
		rc.tagName, activityID, userID)
	if err != nil {
		return false, fmt.Errorf("add_tag: update tag cache: %w", err)
	}
	mutated := insCT.RowsAffected() > 0 || updCT.RowsAffected() > 0
	// Clear removal history only after a valid assignment actually succeeds;
	// never consume an override on a no-op or rejected modifier assignment.
	if overrideRemovals && mutated {
		if _, err := tx.Exec(ctx,
			`DELETE FROM activity_tag_removals WHERE activity_id = $1 AND tag_id = $2`,
			activityID, tagID); err != nil {
			return false, fmt.Errorf("add_tag: clear tag removal override: %w", err)
		}
	}
	return mutated, nil
}

// applyRuleRemoveTagTx removes a tag from a user's activity in tx. With retract set
// only rule/system/enrichment-provenance junctions are deleted, and the tag
// cache is only touched when a junction was actually removed.
func applyRuleRemoveTagTx(ctx context.Context, tx pgx.Tx, userID, activityID, tagID string, protected []string, retract bool) (bool, error) {
	rc, found, err := lockRuleActivityAndTagTx(ctx, tx, userID, activityID, tagID)
	if err != nil {
		return false, fmt.Errorf("remove_tag: resolve tag: %w", err)
	}
	if !found {
		return false, nil
	}
	action := "remove_tag"
	if retract {
		action = "remove_tag_retract"
	}
	if rc.isSystem && slices.Contains(protected, rc.systemCode) {
		return false, nil
	}
	// Enforce modifier eligibility before mutating activity_tags (e.g. the
	// is_virtual system tag cannot be removed from virtual activities).
	if allowed, _ := tags.ModifierTagActionAllowed(action, rc.isSystem, rc.systemCode, tags.ModifierActivityState{
		SportType: rc.sportType,
		IsVirtual: rc.isVirtual,
	}); !allowed {
		return false, nil
	}
	deleteSQL := `DELETE FROM activity_tags WHERE activity_id = $1 AND tag_id = $2`
	if retract {
		deleteSQL += ` AND assigned_by IN ('rule', 'system', 'enrichment')`
	}
	ct, err := tx.Exec(ctx, deleteSQL, activityID, tagID)
	if err != nil {
		return false, fmt.Errorf("remove_tag: delete junction: %w", err)
	}
	if retract && ct.RowsAffected() == 0 {
		return false, nil
	}
	updCT, err := tx.Exec(ctx,
		`UPDATE activities SET tags = array_remove(tags, $1)
		 WHERE id = $2 AND user_id = $3 AND $1 = ANY(COALESCE(tags, '{}'))`,
		rc.tagName, activityID, userID)
	if err != nil {
		return false, fmt.Errorf("remove_tag: update tag cache: %w", err)
	}
	return ct.RowsAffected() > 0 || updCT.RowsAffected() > 0, nil
}

// ActivityHasManualTag reports whether tagID is manually assigned to the
// user's activity (assigned_by = 'manual').
func (db *DB) ActivityHasManualTag(ctx context.Context, userID, activityID, tagID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM activity_tags at
			JOIN activities a ON a.id = at.activity_id
			WHERE at.activity_id = $1 AND at.tag_id = $2 AND a.user_id = $3
			  AND at.assigned_by = 'manual'
		)`, activityID, tagID, userID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check manual activity tag: %w", err)
	}
	return exists, nil
}
