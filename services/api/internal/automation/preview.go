package automation

import (
	"context"
	"encoding/json"
	"fmt"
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

func PreviewRuleMatches(ctx context.Context, db *database.DB, userID string, rule model.AutomationRule, activityIDs []string) ([]RulePreviewMatch, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, fmt.Errorf("RLS context not initialized: userID is required")
	}
	if rule.TriggerEvent == "on_gear_usage_update" || rule.UserID != userID {
		return nil, database.ErrNotFound
	}
	matches := []RulePreviewMatch{}
	err := db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
		if err := database.ValidateRuleTargets(ctx, tx, userID, rule); err != nil {
			return err
		}
		if len(activityIDs) > 500 {
			activityIDs = activityIDs[:500]
		}
		inputs := make(map[string]map[string]any, len(activityIDs))
		var ids []string
		for _, id := range activityIDs {
			owned, err := db.ActivityOwnedByTx(ctx, tx, id, userID)
			if err != nil {
				return err
			}
			if !owned {
				continue
			}
			input, err := db.GetActivityAsMapTx(ctx, tx, id, userID)
			if err != nil {
				return err
			}
			if input != nil {
				inputs[id] = input
				ids = append(ids, id)
			}
		}
		if err := injectTrackSpecs(ctx, tx, ids, inputs, collectTrackGeofences([]model.AutomationRule{rule})); err != nil {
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
