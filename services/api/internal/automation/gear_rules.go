package automation

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// EvaluateGearLifecycleRule is a read-only simulation including inactive rules.
func EvaluateGearLifecycleRule(ctx context.Context, db *database.DB, userID string, r model.AutomationRule) ([]string, error) {
	var ids []string
	err := db.RulePreviewTx(ctx, userID, func(tx pgx.Tx) error {
		if r.UserID != userID || r.TriggerEvent != "on_gear_usage_update" {
			return database.ErrNotFound
		}
		if err := database.ValidateRuleTargets(ctx, tx, userID, r); err != nil {
			return err
		}
		items, _, err := database.RuleGearMaps(ctx, tx, userID)
		if err != nil {
			return err
		}
		for _, item := range items {
			if rules.Decide(r, item, false).Status == "matched" {
				ids = append(ids, item["gear_id"].(string))
			}
		}
		return nil
	})
	return ids, err
}

// EnqueueGearWebhook only receives committed gear events.
func EnqueueGearWebhook(userID, ruleID, name, gearID, url string) bool {
	data, err := json.Marshal(map[string]string{"gear_id": gearID, "rule_id": ruleID, "rule_name": name})
	return err == nil && defaultWebhookDispatcher.Enqueue(userID, ruleID, url, data)
}
