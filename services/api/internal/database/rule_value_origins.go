package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// ruleValueOrigins is what a rule has to know about the current values of an
// activity before it writes one of them.
type ruleValueOrigins struct {
	manual     []string
	visibility string
	values     []byte
}

// lockRuleValueOriginsTx locks the activity for a rule. The marks are read
// under the lock: an edit may have set a value since the rule was evaluated.
func lockRuleValueOriginsTx(ctx context.Context, tx pgx.Tx, userID, activityID string) (ruleValueOrigins, error) {
	var o ruleValueOrigins
	err := tx.QueryRow(ctx, `SELECT manual_fields, COALESCE(visibility, ''), `+manualFieldValuesSQL("")+`
		FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, userID).
		Scan(&o.manual, &o.visibility, &o.values)
	return o, err
}

// protected lists the values that a rule run with opts must keep.
func (o ruleValueOrigins) protected(opts RuleChangeOptions) []string {
	if opts.OverrideManual {
		return nil
	}
	return o.manual
}

// admit reduces a write to what the rule may change. Without override the rule
// runs by itself and keeps the values set by hand. For a modifier tag the
// write itself decides, once it has read the tag.
func (o ruleValueOrigins) admit(write rules.ActivityChange, override bool) (rules.ActivityChange, bool) {
	if excluded, ok := write.Value.(bool); ok {
		if c, legacy := rules.LegacyCountingChange(write.Field, excluded); legacy {
			write = rules.ActivityChange{Field: "counting", Value: c}
		}
	}
	if override {
		return write, true
	}
	if c, ok := write.Value.(rules.CountingChange); ok && len(c.Fields()) > 0 {
		rest := c.Without(o.manual)
		write.Value = rest
		return write, len(rest.Fields()) > 0
	}
	if slices.Contains(o.manual, write.Field) {
		return write, false
	}
	if wanted, ok := write.Value.(string); ok && write.Field == "visibility" && slices.Contains(o.manual, model.UnknownVisibilityOrigin) {
		write.Value = model.NarrowestVisibility(o.visibility, wanted)
	}
	return write, true
}

// releaseChangedTx drops the marks of the values that differ from o. They
// come from a rule now: the user applied it, or it made the activity virtual,
// which takes it off the heatmap. A rule that runs by itself and narrows a
// visibility of unknown origin does not settle who had set it.
func (o ruleValueOrigins) releaseChangedTx(ctx context.Context, tx pgx.Tx, userID, activityID string, byUser bool) error {
	if len(o.manual) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE activities SET manual_fields = ARRAY(
			SELECT field FROM unnest(manual_fields) field
			WHERE `+manualFieldValuesSQL("")+`->field IS NOT DISTINCT FROM $3::jsonb->field OR (field = $4 AND NOT $5))
		WHERE id = $1 AND user_id = $2`, activityID, userID, o.values, model.UnknownVisibilityOrigin, byUser); err != nil {
		return fmt.Errorf("release values set by hand: %w", err)
	}
	return nil
}
