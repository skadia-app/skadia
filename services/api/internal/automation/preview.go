package automation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

type RulePreviewMatch struct {
	ActivityID  string          `json:"activity_id"`
	BranchIndex *int            `json:"branch_index,omitempty"`
	Actions     json.RawMessage `json:"actions"`
}

// PreviewRuleMatches returns which of the activities the rule matches. If db has
// only the restricted role, segments answers for the segments the rule names.
func PreviewRuleMatches(ctx context.Context, db *database.DB, segments database.SegmentCheck, userID string, rule model.AutomationRule, activityIDs []string) ([]RulePreviewMatch, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	if rule.TriggerEvent == "on_gear_usage_update" || rule.UserID != userID {
		return nil, database.ErrNotFound
	}
	matches := []RulePreviewMatch{}
	err := db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
		if err := database.ValidatePreviewRuleTargets(ctx, tx, segments, userID, rule); err != nil {
			return err
		}
		if len(activityIDs) > PreviewLimit {
			activityIDs = activityIDs[:PreviewLimit]
		}
		return WalkRulePreview(ctx, tx, userID, rule, activityIDs, true, db.PreviewOwnClimbs, func(id string, input map[string]any, d rules.Decision) error {
			if input == nil {
				return nil
			}
			if d.Status != "matched" {
				return nil
			}
			data, err := json.Marshal(PreviewActions(d, len(d.Actions)))
			if err != nil {
				return err
			}
			matches = append(matches, RulePreviewMatch{ActivityID: id, BranchIndex: branchIndex(d), Actions: data})
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

// PreviewActions exposes action kinds and suppression without raw parameters.
func PreviewActions(d rules.Decision, limit int) []map[string]any {
	actions := make([]map[string]any, min(limit, len(d.Actions)))
	for i := range actions {
		actions[i] = map[string]any{"action": d.Actions[i].Action, "suppressed": d.Suppressed[i] != ""}
	}
	return actions
}

func branchIndex(d rules.Decision) *int {
	if d.BranchIndex < 0 {
		return nil
	}
	return &d.BranchIndex
}

// WalkRulePreview visits each requested ID in order, preserving duplicates.
// A missing row is reported without a decision so callers that selected the
// IDs in this snapshot can reject an inconsistent read.
func WalkRulePreview(ctx context.Context, tx pgx.Tx, userID string, rule model.AutomationRule, activityIDs []string, includeGear bool, ownClimbs OwnClimbs, visit func(string, map[string]any, rules.Decision) error) error {
	if rule.TriggerEvent == "on_gear_usage_update" || rule.UserID != userID || userID == "" {
		return database.ErrNotFound
	}
	reads := collectRecordingReads([]model.AutomationRule{rule})
	for chunk := range slices.Chunk(activityIDs, ruleBatchSize) {
		inputs, err := database.PreviewRuleInputs(ctx, tx, userID, chunk, includeGear)
		if err != nil {
			return err
		}
		owned := make([]string, 0, len(chunk))
		for _, id := range chunk {
			if inputs[id] != nil {
				owned = append(owned, id)
			}
		}
		if err := reads.addToPreview(ctx, tx, ownClimbs, userID, owned, inputs); err != nil {
			return err
		}
		for _, id := range chunk {
			var d rules.Decision
			if inputs[id] != nil {
				d = rules.Decide(rule, inputs[id], false)
			}
			if err := visit(id, inputs[id], d); err != nil {
				return err
			}
		}
	}
	return nil
}
