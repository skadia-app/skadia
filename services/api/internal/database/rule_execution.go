package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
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

// ValidateRuleTargets checks the comparison operands before evaluating any
// branch. A missing target must never turn a negative condition into a hit.
func ValidateRuleTargets(ctx context.Context, q Querier, userID string, r model.AutomationRule) error {
	refs, err := rules.ConditionReferences(r)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		var query string
		switch ref.Kind {
		case "gear":
			query = "SELECT EXISTS(SELECT FROM gear WHERE id=$1 AND user_id=$2"
			if r.TriggerEvent == "on_gear_usage_update" {
				query += " AND NOT is_retired AND status<>'retired'"
			}
			query += ")"
		case "import_tag":
			var weather bool
			if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT FROM tags WHERE name=$1 AND user_id=$2 AND is_system AND category='weather')", ref.ID, userID).Scan(&weather); err != nil {
				return err
			}
			if weather {
				return fmt.Errorf("%w: %w", ErrRuleReference, &rules.ValidationError{Path: ref.Path, Code: "field_trigger"})
			}
			continue
		case "device":
			query = "SELECT EXISTS(SELECT FROM devices WHERE id=$1 AND user_id=$2)"
		case "segment":
			query = "SELECT EXISTS(SELECT FROM segments s WHERE s.id=$1 AND " + visibleSegmentAccessSQL("s", "$2::uuid", "false") + ")"
		default:
			return ErrRuleReference
		}
		var ok bool
		if err := q.QueryRow(ctx, query, ref.ID, userID).Scan(&ok); err != nil {
			return fmt.Errorf("resolve rule reference: %w", err)
		}
		if !ok {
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

func setDeliveryStatus(r *model.AutomationRule, digest []byte) {
	r.DeliveryEnabled = r.TriggerEvent == "on_gear_usage_update" && len(digest) == sha256.Size && hex.EncodeToString(digest) == GearDefinitionDigest(*r)
}

// normalizeForWrite validates the merged rule with the owner's actual tag
// names. Only the leading representation is executed, but all are checked.
func normalizeForWrite(ctx context.Context, q Querier, userID string, r *model.AutomationRule) error {
	rows, err := q.Query(ctx, `SELECT id::text,name FROM tags WHERE user_id=$1 AND is_system`, userID)
	if err != nil {
		return err
	}
	tags := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		tags[id] = name
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = rules.NormalizeRule(r, tags); err != nil {
		return err
	}
	return ValidateRuleTargets(ctx, q, userID, *r)
}

func ruleCheckRequired(u *model.AutomationRuleUpdate) bool {
	return u.Conditions != nil || u.ConditionGroups != nil || u.ConditionsLogic != nil || u.Actions != nil || u.Branches != nil || u.TriggerEvent != nil || u.Priority != nil || u.StopOnMatch != nil || u.ApplyRetroactive != nil || u.IsActive != nil && *u.IsActive
}
