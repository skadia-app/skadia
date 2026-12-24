package dataimport

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// checkUserMapLayerImportRow applies the checks the map layer API runs on a
// new layer to an imported user_map_layers row: all rules of
// model.MapLayerFields and the servers of its address (https only, no private
// or internal hosts), here through the import's address checker. The values are
// replaced in place by the ones the API stores. It returns a skip reason when the
// row must not be imported, and warnings to report once the row is inserted.
//
// An address whose host cannot be resolved during the import (a host that no
// longer exists, or no DNS on the importing server) is imported with a
// warning instead of skipped. The scheme, the IP-literal and the blocked
// hostname checks run before the lookup and still reject the row, and the
// browser resolves and loads the address itself when the map shows the
// layer; skipping would lose layers only because the import ran offline.
// The warning names only the field: the lookup error may name the resolver.
//
// A layer that is loaded through the Skadia server may name a server this
// installation has not opened. It is imported without that option, with a
// warning, if the browser can load its address too, and skipped otherwise.
//
// The key of a layer is not part of an export, and one that is there all the same
// is dropped. A layer that needs one is imported switched off.
func checkUserMapLayerImportRow(row map[string]any, addresses *model.LayerAddressChecker) (skip string, warnings []string) {
	model.DropMapLayerSecret(row)
	layer, err := model.NewMapLayerFields(model.OwnMapLayer, row, addresses)
	if invalid, ok := errors.AsType[*model.MapLayerFieldError](err); ok && invalid.Code == model.MapLayerSecretMissing {
		row["enabled"] = false
		layer, err = model.NewMapLayerFields(model.OwnMapLayer, row, addresses)
	}
	if errors.Is(err, model.ErrProxyTargetNotAllowed) {
		direct := maps.Clone(row)
		direct["proxy_through_backend"] = false
		if directLayer, directErr := model.NewMapLayerFields(model.OwnMapLayer, direct, addresses); directErr == nil || errors.Is(directErr, model.ErrHostResolutionFailed) {
			layer, err = directLayer, directErr
			warnings = append(warnings, "imported, but not loaded through Skadia, because this installation has not opened the server of the map")
		}
	}
	if err != nil {
		field := "layer"
		if invalid, ok := errors.AsType[*model.MapLayerFieldError](err); ok {
			field = invalid.Field
		}
		if !errors.Is(err, model.ErrHostResolutionFailed) {
			return fmt.Sprintf("invalid %s: %v", field, err), nil
		}
		warnings = append(warnings, fmt.Sprintf("imported, but the address could not be checked (%s)", field))
	}
	if layer.UsesSecret() {
		warnings = append(warnings, "imported switched off, because an export does not contain the key for the map server; enter it again")
	}
	layer.WriteTo(row)
	return "", warnings
}

// Own map layers have BIGSERIAL IDs, not UUIDs. Allocate from the target DB
// instead of inserting a source ID that may already belong to another account.
// A layer beyond the limit per account is left out, as the API refuses it.
func (e *Engine) insertUserMapLayer(ctx context.Context, tx pgx.Tx, spec tableSpec, row map[string]any, userID string, insertCols []string, geometryCols map[string]bool, targetCols []targetColumn) (insertResult, int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM user_map_layers WHERE user_id=$1 AND lower(name)=lower($2) ORDER BY id LIMIT 1`, userID, row["name"]).Scan(&id)
	if err == nil {
		return skipped, id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return failed, 0, fmt.Errorf("find own map layer: %w", err)
	}
	if e.SettingsStore != nil {
		limit, err := e.SettingsStore.GetInt("library.user_map_layer_limit")
		if err != nil {
			return failed, 0, err
		}
		full, err := database.UserMapLayersFull(ctx, tx, userID, limit)
		if err != nil {
			return failed, 0, fmt.Errorf("count own map layers: %w", err)
		}
		if full {
			return skippedLayerLimit, 0, nil
		}
	}
	// Older restores inserted explicit IDs without advancing the sequence.
	// Only retry a primary-key collision; never overwrite that existing row or
	// swallow a name/constraint failure. Keep the allocation bounded by time
	// and attempts even when an old import occupied many consecutive values.
	allocationCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !slices.Contains(insertCols, "id") {
		insertCols = append(slices.Clip(insertCols), "id")
	}
	for range 256 {
		if err := tx.QueryRow(allocationCtx, `SELECT nextval(pg_get_serial_sequence('user_map_layers', 'id'))`).Scan(&id); err != nil {
			return failed, 0, fmt.Errorf("allocate own map layer: %w", err)
		}
		row["id"] = id
		res, err := e.doInsert(allocationCtx, tx, spec, row, insertCols, geometryCols, targetCols)
		if err != nil || res != skipped {
			return res, id, err
		}
	}
	return failed, 0, fmt.Errorf("allocate own map layer: too many occupied sequence values")
}
