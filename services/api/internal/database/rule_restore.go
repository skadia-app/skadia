package database

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// ValidateRestoredRule checks the complete effective definition under the
// import transaction. The baseline actions come from the local template,
// never from the backup. The caller handles read-only sync placeholders.
func ValidateRestoredRule(ctx context.Context, q pgx.Tx, userID string, r *model.AutomationRule, baseline json.RawMessage) error {
	// Even an otherwise invalid user rule can be retained inactive for
	// repair. Check the original references before any recoverable error.
	effective := rules.SportTaxonomyRuleJSON{Actions: r.Actions, Branches: r.Branches, Conditions: r.Conditions, ConditionGroups: r.ConditionGroups}
	if err := validateWorkshopRuleGearTx(ctx, q, userID, effective); err != nil {
		return err
	}
	if r.IsSystem {
		if isReadonlySyncRuleType(r.SystemType) {
			return ErrSystemRuleActionsImmutable
		}
		// Explicitly check *all* lists, including inherited ones on partial updates.
		branches := r.Branches
		if branches == nil {
			branches = json.RawMessage("[]")
		}
		update := model.AutomationRuleUpdate{Actions: &r.Actions, Branches: branches}
		if err := guardSystemRuleActions(ctx, q, userID, r.SystemType, &update, baseline, nil, effective); err != nil {
			return err
		}
	}
	if err := normalizeForWrite(ctx, q, userID, r, nil); err != nil {
		return err
	}
	if err := validateRuleReferences(ctx, q, userID, r.Actions, r.Branches, nil); err != nil {
		return err
	}
	if r.IsActive {
		return enforceActiveWebhookRuleCap(ctx, q, userID, r.ID, r.Actions, r.Branches)
	}
	return nil
}
