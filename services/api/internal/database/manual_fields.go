package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/tags"
)

// activities.manual_fields names the columns whose value the user set by hand.
// Rules keep these values unless the user lets a run replace them, and a
// recording group keeps the two modifiers it would otherwise complete. Title,
// sport and gear have their own marks (title_is_manual, sport_type_is_manual,
// the source of the assignment). The write that sets a value by hand also marks
// it, with MarkManualFieldsTx.

// MarkManualFieldsTx records that the user set these columns by hand. The
// caller holds the row locks and has checked the values.
func MarkManualFieldsTx(ctx context.Context, tx pgx.Tx, userID string, ids, fields []string) error {
	if len(ids) == 0 || len(fields) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE public.activities
		SET manual_fields = ARRAY(SELECT DISTINCT unnest(manual_fields || $3::text[]) ORDER BY 1)
		WHERE user_id = $1 AND id = ANY($2::uuid[]) AND NOT manual_fields @> $3::text[]`, userID, ids, fields); err != nil {
		return fmt.Errorf("mark values set by hand: %w", err)
	}
	return nil
}

// CarryManualFieldsTx marks what the user set by hand in one of the sources of
// a merged activity, if the merged activity has that value. Any limit of the
// visibility set by hand counts, because the merged activity shows data of all
// sources.
func CarryManualFieldsTx(ctx context.Context, tx pgx.Tx, userID, mergedID string, sourceIDs []string) error {
	var fields []string
	if err := tx.QueryRow(ctx, `SELECT ARRAY(
		SELECT DISTINCT field
		FROM public.activities m, public.activities s, unnest(s.manual_fields) field
		WHERE m.id = $2 AND s.id = ANY($3::uuid[]) AND m.user_id = $1 AND s.user_id = $1
		  AND (field IN ('visibility', $4)
		       OR `+manualFieldValuesSQL("m.")+`->field = `+manualFieldValuesSQL("s.")+`->field))`,
		userID, mergedID, sourceIDs, model.UnknownVisibilityOrigin).Scan(&fields); err != nil {
		return fmt.Errorf("read values set by hand in the sources: %w", err)
	}
	return MarkManualFieldsTx(ctx, tx, userID, []string{mergedID}, fields)
}

// manualFieldValuesSQL reads the current value of every column that can be
// marked. An unknown origin of the visibility ends with the next change to it.
func manualFieldValuesSQL(prefix string) string {
	pairs := []string{"'" + model.UnknownVisibilityOrigin + "', " + prefix + "visibility"}
	columns := []string{"visibility", "hide_map"}
	for _, area := range model.CountingAreas {
		columns = append(columns, model.CountingColumn(area))
	}
	for _, sync := range tags.SystemTagSyncs {
		columns = append(columns, sync.ModifierKey)
	}
	for _, column := range columns {
		pairs = append(pairs, "'"+column+"', "+prefix+column)
	}
	return "jsonb_build_object(" + strings.Join(pairs, ", ") + ")"
}

// markManualEditTx marks what an edit of the activity before has set.
func markManualEditTx(ctx context.Context, tx pgx.Tx, before *model.Activity, update *model.ActivityUpdate) error {
	fields := manualEditFields(update)
	if update.Tags != nil {
		modifiers, err := changedModifiersTx(ctx, tx, before)
		if err != nil {
			return err
		}
		fields = append(fields, modifiers...)
	}
	return MarkManualFieldsTx(ctx, tx, before.UserID, []string{before.ID}, fields)
}

// manualEditFields lists the columns that an edit sets explicitly.
func manualEditFields(update *model.ActivityUpdate) []string {
	var fields []string
	for column, set := range map[string]bool{
		"visibility": update.Visibility != nil, "hide_map": update.HideMap != nil,
		"is_indoor": update.IsIndoor != nil, "is_electric": update.IsElectric != nil, "is_virtual": update.IsVirtual != nil,
	} {
		if set {
			fields = append(fields, column)
		}
	}
	for area := range update.Counting {
		fields = append(fields, model.CountingColumn(area))
	}
	return fields
}

// changedModifiersTx lists the modifier flags that differ from before. The
// modifier tags in the tag list of an edit set them.
func changedModifiersTx(ctx context.Context, tx pgx.Tx, before *model.Activity) ([]string, error) {
	var indoor, electric, virtual, commute bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(is_indoor, false), COALESCE(is_electric, false),
		COALESCE(is_virtual, false), COALESCE(is_commute, false)
		FROM public.activities WHERE id = $1 AND user_id = $2`, before.ID, before.UserID).
		Scan(&indoor, &electric, &virtual, &commute); err != nil {
		return nil, fmt.Errorf("read modifiers after edit: %w", err)
	}
	var fields []string
	for column, changed := range map[string]bool{
		"is_indoor": indoor != before.IsIndoor, "is_electric": electric != before.IsElectric,
		"is_virtual": virtual != before.IsVirtual, "is_commute": commute != before.IsCommute,
	} {
		if changed {
			fields = append(fields, column)
		}
	}
	return fields, nil
}
