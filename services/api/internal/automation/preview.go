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
		specs := collectTrackGeofences([]model.AutomationRule{rule})
		for chunk := range slices.Chunk(activityIDs, ruleBatchSize) {
			inputs, err := db.GetActivitiesAsMapBatchTx(ctx, tx, userID, chunk)
			if err != nil {
				return err
			}
			// Keep the requested order and duplicates, but only query tracks for owned rows.
			ids := make([]string, 0, len(chunk))
			for _, id := range chunk {
				if inputs[id] != nil {
					ids = append(ids, id)
				}
			}
			if err := injectTrackSpecs(ctx, tx, ids, inputs, specs); err != nil {
				return err
			}
			for _, id := range ids {
				d := rules.Decide(rule, inputs[id], false)
				if d.Status != "matched" {
					continue
				}
				actions := make([]map[string]any, 0, len(d.Actions))
				for i, a := range d.Actions {
					actions = append(actions, map[string]any{"action": a.Action, "suppressed": d.Suppressed[i] != ""})
				}
				data, err := json.Marshal(actions)
				if err != nil {
					return err
				}
				matches = append(matches, RulePreviewMatch{ActivityID: id, BranchIndex: branchIndex(d), Actions: data})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

func branchIndex(d rules.Decision) *int {
	if d.BranchIndex < 0 {
		return nil
	}
	return &d.BranchIndex
}
