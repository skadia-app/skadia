package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var ErrGearDefinitionChanged = errors.New("gear rule changed or no longer eligible")
var ErrRuleReference = errors.New("invalid rule condition reference")

// SetRuleSourcesUnavailable changes only the sources owned by this stage.
// Concurrent stages may finish in either order.
func (db *DB) SetRuleSourcesUnavailable(ctx context.Context, userID, activityID string, unavailable bool, sources ...string) error {
	if len(sources) == 0 {
		return nil
	}
	result, err := db.Pool.Exec(ctx, `UPDATE activities SET rule_unavailable_sources=ARRAY(
 SELECT DISTINCT k FROM unnest(rule_unavailable_sources || $3::text[]) k
 WHERE $4 OR k<>ALL($3::text[]) ORDER BY k)
 WHERE user_id=$1 AND id=$2`, userID, activityID, sources, unavailable)
	if err == nil && result.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// TagAllowedInImportCondition excludes weather tags, which are assigned later.
func TagAllowedInImportCondition(system bool, category, code string) bool {
	return !system || (category != "weather" && !strings.HasPrefix(code, "weather_"))
}

// RuleListWarnings interprets the result of checking a stored rule's targets.
// A legacy manual rule can still be read even though it cannot send anything.
func RuleListWarnings(rule model.AutomationRule, err error) ([]model.RuleDiagnostic, error) {
	if e, ok := errors.AsType[*rules.ValidationError](err); ok {
		return []model.RuleDiagnostic{{Path: e.Path, Code: e.Code}}, nil
	}
	if errors.Is(err, ErrRuleReference) {
		return []model.RuleDiagnostic{{Path: "conditions", Code: "invalid_reference"}}, nil
	}
	if err != nil {
		return nil, err
	}
	if rule.TriggerEvent == "on_manual_apply" {
		if e, ok := errors.AsType[*rules.ValidationError](rules.NormalizeRule(&rule, nil)); ok && e.Code == "action_trigger" {
			return []model.RuleDiagnostic{{Path: e.Path, Code: "external_suppressed"}}, nil
		}
	}
	return nil, nil
}

// ValidateRuleTargets checks the comparison operands before evaluating any
// branch. A missing target must never turn a negative condition into a hit.
// Segments count as long as the activities of the user are matched against
// them, also while the account of the segment is marked as deleted: a rule
// does not run later for what it skipped in the meantime.
func ValidateRuleTargets(ctx context.Context, q Querier, userID string, r model.AutomationRule) error {
	return validateRuleTargets(ctx, q, nil, userID, r)
}

// SegmentCheck reports whether a rule of the user may name the segment, or
// whether a recalculation may replace the efforts of the user there.
type SegmentCheck func(ctx context.Context, userID, segmentID string) (bool, error)

// StoredRuleSegment accepts the segments the activities of the user are matched
// against. That includes hidden ones of deleted accounts, so it does not decide
// what is shown or newly named. q must not have the restricted role.
func StoredRuleSegment(q Querier) SegmentCheck {
	return segmentCheck(q, "SELECT FROM segments s WHERE s.id=$1 AND "+matchableSegmentSQL("s", "$2::uuid"))
}

// NewRuleSegment accepts only the segments the user sees, all of which
// StoredRuleSegment accepts too. q must not have the restricted role.
func NewRuleSegment(q Querier) SegmentCheck {
	return segmentCheck(q, "SELECT FROM segments s WHERE s.id=$1 AND "+visibleSegmentAccessSQL("s", "$2::uuid", "false"))
}

func segmentCheck(q Querier, sql string) SegmentCheck {
	return func(ctx context.Context, userID, segmentID string) (ok bool, err error) {
		err = q.QueryRow(ctx, "SELECT EXISTS("+sql+")", segmentID, userID).Scan(&ok)
		return ok, err
	}
}

// ValidatePreviewRuleTargets is ValidateRuleTargets within RulePreviewTx. The
// restricted role of that transaction cannot read the accounts and grants that
// decide about a segment, so segments answers for it. Without segments, tx must
// have the rights of the application.
func ValidatePreviewRuleTargets(ctx context.Context, tx pgx.Tx, segments SegmentCheck, userID string, r model.AutomationRule) error {
	return validateRuleTargets(ctx, tx, segments, userID, r)
}

func validateRuleTargets(ctx context.Context, q Querier, segments SegmentCheck, userID string, r model.AutomationRule) error {
	if segments == nil {
		segments = StoredRuleSegment(q)
	}
	refs, err := rules.ConditionReferences(r)
	if err != nil {
		return err
	}
	return validateConditionTargets(ctx, q, segments, userID, r, refs)
}

// RestrictedRuleWarnings checks a whole row or none of it. A list reader
// cannot check stored segments. Inspect all reference kinds before doing any
// lookup, even when an earlier target would already yield a warning.
func RestrictedRuleWarnings(ctx context.Context, tx pgx.Tx, userID string, rule model.AutomationRule) ([]model.RuleDiagnostic, bool, error) {
	refs, supported, err := rules.ConditionReferencesForCheck(rule, func(kind string) bool {
		return slices.Contains([]string{"polygon", "gear", "tag", "device"}, kind)
	})
	if !supported {
		return nil, false, nil
	}
	if err == nil {
		err = validateConditionTargets(ctx, tx, nil, userID, rule, refs)
	}
	warnings, err := RuleListWarnings(rule, err)
	return warnings, true, err
}

func validateConditionTargets(ctx context.Context, q Querier, segments SegmentCheck, userID string, r model.AutomationRule, refs []rules.Reference) error {
	for _, ref := range refs {
		if err := validateConditionTarget(ctx, q, segments, userID, r.TriggerEvent, ref); err != nil {
			return err
		}
	}
	return nil
}

func validateConditionTarget(ctx context.Context, q Querier, segments SegmentCheck, userID, trigger string, ref rules.Reference) error {
	invalid := func(code string) error {
		return fmt.Errorf("%w: %w", ErrRuleReference, &rules.ValidationError{Path: ref.Path, Code: code})
	}
	var ok bool
	var err error
	switch ref.Kind {
	case "polygon":
		ok, err = IsValidGeofencePolygon(ctx, q, ref.ID)
		if err != nil {
			return fmt.Errorf("validate rule polygon: %w", err)
		}
		if !ok {
			return invalid("invalid_value")
		}
	case "gear":
		query := "SELECT EXISTS(SELECT FROM gear WHERE id=$1 AND user_id=$2 AND " + workshop.NotConvertedSQL
		if trigger == "on_gear_usage_update" {
			query += " AND NOT is_retired AND status<>'retired'"
		}
		err = q.QueryRow(ctx, query+")", ref.ID, userID).Scan(&ok)
	case "tag":
		var category, systemCode string
		var isSystem bool
		err = q.QueryRow(ctx, "SELECT COALESCE(category,''), COALESCE(system_code,''), is_system FROM tags WHERE id=$1 AND user_id=$2", ref.ID, userID).Scan(&category, &systemCode, &isSystem)
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("invalid_reference")
		}
		if err == nil && trigger == "on_import" && !TagAllowedInImportCondition(isSystem, category, systemCode) {
			return invalid("field_trigger")
		}
		ok = err == nil
	case "device":
		err = q.QueryRow(ctx, "SELECT EXISTS(SELECT FROM devices WHERE id=$1 AND user_id=$2)", ref.ID, userID).Scan(&ok)
	case "segment":
		if segments == nil {
			return errors.New("missing stored segment check")
		}
		ok, err = segments(ctx, userID, ref.ID)
	default:
		return ErrRuleReference
	}
	if err != nil {
		return fmt.Errorf("resolve rule reference: %w", err)
	}
	if !ok {
		return invalid("invalid_reference")
	}
	return nil
}

// validateNewRuleSegments checks that the user sees the segments the rule
// names. Those that the stored rule names already are left to
// ValidateRuleTargets, so that a rule can be saved again while the account of
// its segment is marked as deleted.
func validateNewRuleSegments(ctx context.Context, q Querier, userID string, r model.AutomationRule, stored *model.AutomationRule) error {
	refs, err := rules.ConditionReferences(r)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	if stored != nil {
		// A stored rule that cannot be read names nothing.
		storedRefs, _ := rules.ConditionReferences(*stored)
		for _, ref := range storedRefs {
			known[ref.Kind+":"+strings.ToLower(ref.ID)] = true
		}
	}
	sees := NewRuleSegment(q)
	for _, ref := range refs {
		if ref.Kind != "segment" || known[ref.Kind+":"+strings.ToLower(ref.ID)] {
			continue
		}
		visible, err := sees(ctx, userID, ref.ID)
		if err != nil {
			return fmt.Errorf("resolve rule reference: %w", err)
		}
		if !visible {
			return fmt.Errorf("%w: %w", ErrRuleReference, &rules.ValidationError{Path: ref.Path, Code: "invalid_reference"})
		}
	}
	return nil
}

// Canonicalize JSON objects recursively while preserving the order of lists.
func definitionHash(parts ...any) string {
	data, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	var normalized any
	if err = json.Unmarshal(data, &normalized); err != nil {
		return ""
	}
	data, err = json.Marshal(normalized)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func GearDefinitionDigest(r model.AutomationRule) string {
	return definitionHash("gear-v1", r.UserID, r.ID, r.Name, r.Priority, r.StopOnMatch, r.ApplyRetroactive, r.TriggerEvent, r.ConditionsLogic, r.Conditions, r.ConditionGroups, r.Actions, r.Branches)
}

func gearUsageSignature(r model.AutomationRule, branch int) string {
	var hash string
	switch {
	case r.HasBranches():
		hash = definitionHash(r.TriggerEvent, r.Branches, branch)
	case model.HasNonEmptyBranches(r.ConditionGroups):
		hash = definitionHash(r.TriggerEvent, r.ConditionGroups, r.Actions, branch)
	default:
		hash = definitionHash(r.TriggerEvent, r.ConditionsLogic, r.Conditions, r.Actions, branch)
	}
	return "v2:" + hash
}

func (db *DB) SetGearDelivery(ctx context.Context, userID, id string, enabled bool, digest string) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		r, err := scanRule(tx.QueryRow(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID))
		if err != nil {
			return err
		}
		if r == nil {
			return ErrNotFound
		}
		if r.TriggerEvent != "on_gear_usage_update" || r.IsSystem {
			return ErrGearDefinitionChanged
		}
		var value []byte
		if enabled {
			if digest == "" || GearDefinitionDigest(*r) != digest {
				return ErrGearDefinitionChanged
			}
			if err = rules.ValidateRule(*r); err != nil {
				return err
			}
			if err = ValidateRuleTargets(ctx, tx, userID, *r); err != nil {
				return err
			}
			value, err = hex.DecodeString(digest)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE automation_rules SET gear_delivery_digest=$3 WHERE id=$1 AND user_id=$2`, id, userID, value)
		return err
	})
}

type usageTotals struct {
	distance, gain, loss   float64
	moving, elapsed, count int
	active                 bool
}

func (t usageTotals) input(id string) map[string]any {
	return map[string]any{"gear_id": id, "gear_total_distance_m": t.distance, "gear_total_moving_time_s": t.moving, "gear_total_time_s": t.elapsed, "gear_total_elevation_gain_m": t.gain, "gear_total_elevation_loss_m": t.loss, "gear_total_activities": t.count}
}

const usageColumns = `total_distance_m,total_elevation_gain_m,total_elevation_loss_m,total_moving_time_s,total_time_s,total_activities,NOT is_retired AND status<>'retired'`

func readUsage(ctx context.Context, tx pgx.Tx, userID string, ids []string) (map[string]usageTotals, error) {
	rows, err := tx.Query(ctx, `SELECT id::text,`+usageColumns+` FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[]) ORDER BY id FOR UPDATE`, userID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := map[string]usageTotals{}
	for rows.Next() {
		var id string
		var t usageTotals
		if err := rows.Scan(&id, &t.distance, &t.gain, &t.loss, &t.moving, &t.elapsed, &t.count, &t.active); err != nil {
			return nil, err
		}
		totals[id] = t
	}
	return totals, rows.Err()
}

// lockGear locks the union in one order and returns only owned requested IDs,
// not lock-only rows that a later assignment trigger can need.
func lockGear(ctx context.Context, tx pgx.Tx, userID string, ids []string, lockOnly ...string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, COALESCE(id=ANY($2::uuid[]), false) AND `+workshop.NotConvertedSQL+`
		FROM gear WHERE user_id=$1 AND id=ANY($2::uuid[] || $3::uuid[]) ORDER BY id FOR UPDATE`, userID, ids, lockOnly)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owned []string
	for rows.Next() {
		var id string
		var requested bool
		if err := rows.Scan(&id, &requested); err != nil {
			return nil, err
		}
		if requested {
			owned = append(owned, id)
		}
	}
	return owned, rows.Err()
}

// RenewRuleGearHandoff reasserts the exact pending identity under the activity
// lock. The same trigger that opens a handoff for a new file renews it for a
// retry while the caller stores the original before PostProcess.
func (db *DB) RenewRuleGearHandoff(ctx context.Context, userID, activityID, hash string) error {
	tag, err := db.Pool.Exec(ctx, `UPDATE activities SET import_pending_hash=$3
		WHERE user_id=$1 AND id=$2 AND import_pending_hash=$3`, userID, activityID, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return nil
}

// BeginRuleGearImport transfers protection to the caller's postprocess lock.
// If a late caller lost its handoff, registerGear collects current gear again.
// The recorded gear is settled in the same transaction. Empty gear IDs are
// ignored, and candidates are left to OfferOpenGear.
func (db *DB) BeginRuleGearImport(ctx context.Context, userID, activityID string, gear RecordedGear) (outcome model.GearOutcome, err error) {
	gear.Items = slices.DeleteFunc(slices.Clone(gear.Items), func(id string) bool { return id == "" })
	gear.Candidates = nil
	err = db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := registerGear(ctx, tx, userID, activityID, gear.Items); err != nil {
			return err
		}
		outcome, err = settleRecordedGearTx(ctx, tx, userID, activityID, gear, linkRecordedGear)
		return err
	})
	return outcome, err
}

func registerGear(ctx context.Context, tx pgx.Tx, userID, activityID string, extra []string) error {
	if err := lockWorkshop(ctx, tx, userID); err != nil {
		return err
	}
	var ids []string
	err := tx.QueryRow(ctx, `SELECT (a.rule_pending_gear_ids || ARRAY(
 SELECT gear_id FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2))::text[]
 FROM activities a WHERE a.id=$2 AND a.user_id=$1 FOR UPDATE`, userID, activityID).Scan(&ids)
	if err != nil {
		return err
	}
	for _, id := range extra {
		if id != "" {
			ids = append(ids, id)
		}
	}
	ids, err = lockGear(ctx, tx, userID, ids)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE activities SET rule_gear_handoff_until=NULL, rule_pending_gear_ids=COALESCE($3::uuid[],'{}'),
 rule_unavailable_sources=array_append(array_remove(rule_unavailable_sources,'processing'),'processing') WHERE user_id=$1 AND id=$2`, userID, activityID, ids)
	return err
}

func (db *DB) FinishRuleGearImport(ctx context.Context, userID, activityID string, deliver bool) error {
	return db.finishGearImport(ctx, userID, activityID, deliver, false)
}

// RecoverImportGear settles only a completed import that still needs it.
func (db *DB) RecoverImportGear(ctx context.Context, userID, activityID string) error {
	return db.finishGearImport(ctx, userID, activityID, false, true)
}

func (db *DB) finishGearImport(ctx context.Context, userID, activityID string, deliver, recoverOnly bool) error {
	return db.changeAndRefreshUsage(ctx, userID, activityID, nil, deliver, nil, nil, recoverOnly)
}
func (db *DB) RefreshDirectGearUsage(ctx context.Context, userID string, ids []string) error {
	return db.refreshUsage(ctx, userID, "", ids, true)
}

type queuedGearHook struct{ ruleID, name, id, url string }

// A pending file identifies a retry even after its worker dies. Protect only
// the bounded handoff between import calls and workers still holding a lock.
// Recheck the identity and deadline in the row update after taking the locks.
func clearAbandonedGear(ctx context.Context, tx pgx.Tx, userID, except string, ids []string) ([]string, error) {
	type candidate struct {
		ID         string
		Hash       *string
		Multisport bool
	}
	rows, err := tx.Query(ctx, `SELECT id::text, import_pending_hash, parent_id IS NOT NULL OR COALESCE(sport_type='multisport', false)
		FROM activities WHERE user_id=$1 AND id::text<>$2
		AND (rule_gear_handoff_until IS NULL OR rule_gear_handoff_until <= clock_timestamp())
		AND cardinality(rule_pending_gear_ids)>0 AND rule_pending_gear_ids && $3::uuid[] ORDER BY id`, userID, except, ids)
	if err != nil {
		return nil, err
	}
	acts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, err
	}
	var abandoned []string
	for _, act := range acts {
		var ok bool
		// The recording lock spans the gaps between legs and aggregation.
		if act.Multisport && act.Hash != nil {
			if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(hashtextextended('activity_postprocess:!multisport:' || $1,0))`, userID).Scan(&ok); err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('activity_postprocess:' || $1,0))`, act.ID).Scan(&ok); err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var old []string
		err = tx.QueryRow(ctx, `UPDATE activities SET rule_pending_gear_ids='{}', rule_gear_handoff_until=NULL,
			rule_unavailable_sources=array_remove(rule_unavailable_sources,'processing')
			WHERE id=$1 AND user_id=$2 AND rule_pending_gear_ids && $3::uuid[]
			AND import_pending_hash IS NOT DISTINCT FROM $4::text
			AND (rule_gear_handoff_until IS NULL OR rule_gear_handoff_until <= clock_timestamp())
			RETURNING OLD.rule_pending_gear_ids::text[]`, act.ID, userID, ids, act.Hash).Scan(&old)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		abandoned = append(abandoned, old...)
	}
	return abandoned, nil
}

func (db *DB) refreshUsage(ctx context.Context, userID, activityID string, requested []string, deliver bool) error {
	return db.changeAndRefreshKnownUsage(ctx, userID, activityID, requested, deliver, nil)
}

// An immediate primary assignment and its usage totals must commit together.
// Lock the activity before reading the old primary, then lock both gear rows
// in the same order used by import completion before changing any references.
func (db *DB) changeAndRefreshKnownUsage(ctx context.Context, userID, activityID string, requested []string, deliver bool, assign func(pgx.Tx) (bool, error)) error {
	return db.changeAndRefreshUsage(ctx, userID, activityID, requested, deliver, nil, assign, false)
}

// lockActivitiesForGearChange locks several activities of the user in ID
// order. It returns how many exist and the gear pending on them, which callers
// pass to lockGear.
func lockActivitiesForGearChange(ctx context.Context, tx pgx.Tx, userID string, activityIDs []string) (count int, pending []string, err error) {
	rows, err := tx.Query(ctx, `SELECT rule_pending_gear_ids::text[] FROM activities
		WHERE user_id=$1 AND id=ANY($2::uuid[]) ORDER BY id FOR UPDATE`, userID, activityIDs)
	if err != nil {
		return 0, nil, fmt.Errorf("lock activities for gear change: %w", err)
	}
	perActivity, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	if err != nil {
		return 0, nil, fmt.Errorf("lock activities for gear change: %w", err)
	}
	return len(perActivity), slices.Concat(perActivity...), nil
}

func lockActivityForGearChange(ctx context.Context, tx pgx.Tx, userID, activityID string, ids []string, resolve func(pgx.Tx) ([]string, error)) (refresh, pending []string, err error) {
	if err := tx.QueryRow(ctx, `SELECT rule_pending_gear_ids::text[] FROM activities WHERE user_id=$1 AND id=$2 FOR UPDATE`, userID, activityID).Scan(&pending); err != nil {
		return nil, nil, err
	}
	var current string
	err = tx.QueryRow(ctx, `SELECT gear_id::text FROM activity_gear_assignments
				WHERE user_id=$1 AND activity_id=$2 AND role_key='primary' FOR UPDATE`, userID, activityID).Scan(&current)
	if err == nil {
		ids = append(ids, current)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, err
	}
	if resolve != nil {
		extra, err := resolve(tx)
		if err != nil {
			return nil, nil, err
		}
		ids = append(ids, extra...)
	}
	return ids, pending, nil
}

// lockImportActivityGear reads the assignments after locking the activity.
// A false result stops the refresh, with an error or because recovery is unnecessary.
func lockImportActivityGear(ctx context.Context, tx pgx.Tx, userID, activityID string, recoverOnly bool) ([]string, bool, error) {
	// The activity serializes assignment changes. Read the gear in a
	// fresh snapshot after waiting for its lock.
	var unsettled bool
	err := tx.QueryRow(ctx, `SELECT `+unsettledImportGearSQL("a")+` FROM activities a WHERE a.id=$2 AND a.user_id=$1 FOR UPDATE`, userID, activityID).Scan(&unsettled)
	if recoverOnly && (errors.Is(err, pgx.ErrNoRows) || err == nil && !unsettled) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var ids []string
	if err := tx.QueryRow(ctx, `SELECT (a.rule_pending_gear_ids || ARRAY(SELECT gear_id FROM activity_gear_assignments WHERE user_id=$1 AND activity_id=$2))::text[]
 FROM activities a WHERE a.id=$2 AND a.user_id=$1`, userID, activityID).Scan(&ids); err != nil {
		return nil, false, err
	}
	return ids, true, nil
}

// Resolve assignment-dependent gear IDs under the activity lock before
// acquiring the sorted gear locks. An earlier read can miss concurrent adds.
func (db *DB) changeAndRefreshUsage(ctx context.Context, userID, activityID string, requested []string, deliver bool, resolve func(pgx.Tx) ([]string, error), assign func(pgx.Tx) (bool, error), recoverOnly bool) error {
	var hooks []queuedGearHook
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		ids := slices.DeleteFunc(slices.Clone(requested), func(id string) bool { return id == "" })
		var pendingIDs []string
		if assign != nil {
			if err := lockWorkshop(ctx, tx, userID); err != nil {
				return err
			}
			var err error
			ids, pendingIDs, err = lockActivityForGearChange(ctx, tx, userID, activityID, ids, resolve)
			if err != nil {
				return err
			}
		} else if activityID != "" {
			var finish bool
			var err error
			ids, finish, err = lockImportActivityGear(ctx, tx, userID, activityID, recoverOnly)
			if !finish {
				return err
			}
		}
		if len(ids) == 0 && activityID == "" {
			return nil
		}
		abandoned, err := clearAbandonedGear(ctx, tx, userID, activityID, ids)
		if err != nil {
			return err
		}
		// During import the assignment trigger also locks the activity's
		// pending gear. Include it in the first sorted lock set to avoid
		// taking a lower-ID lock after a higher one. Do not expand refresh
		// or abandonment to pending-only gear.
		ids, err = lockGear(ctx, tx, userID, append(ids, abandoned...), pendingIDs...)
		if err != nil {
			return err
		}
		if assign != nil {
			if changed, err := assign(tx); err != nil || (!changed && len(abandoned) == 0) {
				return err
			}
		} else if activityID != "" {
			if _, err = tx.Exec(ctx, `UPDATE activities SET rule_pending_gear_ids='{}',rule_gear_handoff_until=NULL,rule_unavailable_sources=array_remove(rule_unavailable_sources,'processing') WHERE user_id=$1 AND id=$2`, userID, activityID); err != nil {
				return err
			}
		}
		var before map[string]usageTotals
		if deliver {
			if before, err = readUsage(ctx, tx, userID, ids); err != nil {
				return err
			}
		}
		if err := db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, tx, ids...); err != nil || !deliver {
			return err
		}
		changed, err := readUsage(ctx, tx, userID, ids)
		if err != nil {
			return err
		}
		maps.DeleteFunc(changed, func(id string, after usageTotals) bool {
			return !before[id].active || before[id] == after || slices.Contains(abandoned, id)
		})
		if len(changed) == 0 {
			return nil
		}
		var running bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(330339,1)`).Scan(&running); err != nil {
			return err
		}
		if !running {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT `+ruleSelectCols+` FROM automation_rules WHERE user_id=$1 AND is_active AND trigger_event='on_gear_usage_update' AND gear_delivery_digest IS NOT NULL ORDER BY priority,name,id FOR UPDATE`, userID)
		if err != nil {
			return err
		}
		candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*model.AutomationRule, error) { return scanRule(row) })
		if err != nil {
			return err
		}
		stopped := map[string]bool{}
		for _, r := range candidates {
			if !r.DeliveryEnabled || rules.ValidateRule(*r) != nil {
				continue
			}
			if err := ValidateRuleTargets(ctx, tx, userID, *r); err != nil {
				if errors.Is(err, ErrRuleReference) {
					continue
				}
				return err
			}
			count, claimed := 0, 0
			for _, id := range ids {
				totals, ok := changed[id]
				if !ok || stopped[id] {
					continue
				}
				d := rules.Decide(*r, totals.input(id), true)
				if d.Status == "skipped" || d.Status == "invalid" {
					continue
				}
				if d.Status != "matched" {
					continue
				}
				count++
				stopped[id] = r.StopOnMatch
				signature := gearUsageSignature(*r, d.BranchIndex)
				var previous string
				err := tx.QueryRow(ctx, `SELECT last_signature FROM gear_rule_action_state WHERE rule_id=$1 AND gear_id=$2 AND user_id=$3 FOR UPDATE`, r.ID, id, userID).Scan(&previous)
				exists := err == nil
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				res, err := tx.Exec(ctx, `INSERT INTO gear_rule_action_state(user_id,rule_id,gear_id,last_signature) VALUES($1,$2,$3,$4)
 ON CONFLICT(rule_id,gear_id) DO UPDATE SET last_matched_at=now(),last_signature=excluded.last_signature
 WHERE gear_rule_action_state.user_id=$1 AND gear_rule_action_state.last_signature IS DISTINCT FROM excluded.last_signature`, userID, r.ID, id, signature)
				if err != nil {
					return err
				}
				if res.RowsAffected() == 0 || (exists && !strings.HasPrefix(previous, "v2:")) {
					continue
				}
				claimed++
				for _, change := range rules.Apply(d.Actions) {
					value, _ := change.Value.(string)
					switch change.Field {
					case "notify":
						if err := NotifyUserKeyed(ctx, tx, userID, "rule", r.Name, value, "notifications.automation.ruleNotification", map[string]any{"ruleName": r.Name, "message": value}); err != nil {
							return err
						}
					case "webhook":
						hooks = append(hooks, queuedGearHook{r.ID, r.Name, id, value})
					default:
						return errors.New("unsupported gear action")
					}
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE automation_rules SET times_applied=times_applied+$3,last_evaluated_at=now(),last_matched_count=$4 WHERE user_id=$1 AND id=$2`, userID, r.ID, claimed, count); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, h := range hooks {
		if db.GearWebhook == nil || !db.GearWebhook(userID, h.ruleID, h.name, h.id, h.url) {
			slog.Warn("gear webhook queue unavailable", "rule_id", h.ruleID)
		}
	}
	return nil
}

func setDeliveryStatus(r *model.AutomationRule, digest []byte) {
	r.DeliveryEnabled = r.TriggerEvent == "on_gear_usage_update" && len(digest) == sha256.Size && hex.EncodeToString(digest) == GearDefinitionDigest(*r)
}

// normalizeForWrite validates the merged rule with the owner's coded system
// tag system_codes (is_system AND non-empty system_code only; no name fallback).
// stored is the rule that r replaces, or nil.
func normalizeForWrite(ctx context.Context, q Querier, userID string, r, stored *model.AutomationRule) error {
	tagKeys, err := RuleTagCodes(ctx, q, userID)
	if err != nil {
		return err
	}
	if err = rules.NormalizeRule(r, tagKeys); err != nil {
		return err
	}
	if err = ValidateRuleTargets(ctx, q, userID, *r); err != nil {
		return err
	}
	return validateNewRuleSegments(ctx, q, userID, *r, stored)
}

// RuleTagCodes reads the owner's system tags in the caller's snapshot.
func RuleTagCodes(ctx context.Context, q Querier, userID string) (map[string]string, error) {
	rows, err := q.Query(ctx, `SELECT lower(id::text), system_code FROM tags WHERE user_id=$1 AND is_system AND system_code IS NOT NULL AND system_code <> ''`, userID)
	if err != nil {
		return nil, err
	}
	tagKeys := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			rows.Close()
			return nil, err
		}
		tagKeys[id] = key
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return tagKeys, nil
}
