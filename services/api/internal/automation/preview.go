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
	actMaps := make(map[string]map[string]any, len(activityIDs))
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT set_config('app.current_user_id', $1, true)", userID); err != nil {
		return nil, fmt.Errorf("set local rls context: %w", err)
	}
	ownedIDs := make([]string, 0, len(activityIDs))
	for _, activityID := range activityIDs {
		owned, err := db.ActivityOwnedByTx(ctx, tx, activityID, userID)
		if err != nil {
			return nil, err
		}
		if !owned {
			continue
		}
		ownedIDs = append(ownedIDs, activityID)
		actMap, err := db.GetActivityAsMapTx(ctx, tx, activityID, userID)
		if err != nil {
			return nil, err
		}
		if actMap != nil {
			actMaps[activityID] = actMap
		}
	}
	InjectTrackGeofenceResultsBatchTx(ctx, db, tx, ownedIDs, actMaps, []model.AutomationRule{rule})
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	matches := make([]RulePreviewMatch, 0)
	for _, activityID := range activityIDs {
		actMap := actMaps[activityID]
		if actMap == nil {
			continue
		}
		matched, branchIndex, actions := previewRuleAgainstActivity(rule, actMap)
		if !matched {
			continue
		}
		matches = append(matches, RulePreviewMatch{
			ActivityID:  activityID,
			BranchIndex: branchIndex,
			Actions:     actions,
		})
	}
	return matches, nil
}

func previewRuleAgainstActivity(rule model.AutomationRule, actMap map[string]any) (bool, *int, json.RawMessage) {
	if rule.HasBranches() {
		branches := rules.ParseBranches(rule.Branches)
		for i, br := range branches {
			branchMatched := false
			if br.Type == "else" {
				if i > 0 {
					branchMatched = true
				}
			} else if len(br.ConditionGroups) > 0 {
				branchMatched = rules.EvaluateGroups(br.ConditionGroups, actMap)
			}
			if branchMatched {
				idx := i
				return true, &idx, br.Actions
			}
		}
		return false, nil, nil
	}
	if !EvaluateRule(rule, actMap) {
		return false, nil, nil
	}
	return true, nil, rule.Actions
}
