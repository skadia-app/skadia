package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// gearSchemaRow is a single row from gear_schema_definitions.
type gearSchemaRow struct {
	TypeKey    string
	Definition []byte // JSONB
}

// listGearSchemaDefinitions returns all user-override rows for the given user.
func listGearSchemaDefinitions(ctx context.Context, q Querier, userID string) ([]gearSchemaRow, error) {
	rows, err := q.Query(ctx,
		`SELECT type_key, definition FROM gear_schema_definitions WHERE user_id = $1 ORDER BY type_key`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list gear schema definitions: %w", err)
	}
	defer rows.Close()

	var result []gearSchemaRow
	for rows.Next() {
		var r gearSchemaRow
		if err := rows.Scan(&r.TypeKey, &r.Definition); err != nil {
			return nil, fmt.Errorf("scan gear schema definition: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// GetEffectiveGearSchema loads the generated base schema and overlays
// per-user customizations from gear_schema_definitions.
func (db *DB) GetEffectiveGearSchema(ctx context.Context, userID string) (gear.GearSchema, error) {
	c, _, err := db.GetGearCatalog(ctx, userID)
	return c.GearSchema, err
}

// GetGearCatalog uses the latest live version in entry order. An edit
// supersedes a whole definition set, while cancellation exposes the prior set.
func (db *DB) GetGearCatalog(ctx context.Context, userID string) (gear.AccountCatalog, *gear.PersonalCatalog, error) {
	return db.gearCatalog(ctx, userID, false)
}

// GetGearCatalogForDisplay also names the deleted types that items were
// recorded with. They are hidden and must not pass as valid for a change.
func (db *DB) GetGearCatalogForDisplay(ctx context.Context, userID string) (gear.AccountCatalog, *gear.PersonalCatalog, error) {
	return db.gearCatalog(ctx, userID, true)
}

func loadGearCatalogTx(ctx context.Context, q Querier, userID string) (gear.AccountCatalog, *gear.PersonalCatalog, error) {
	var personal *gear.PersonalCatalog
	err := q.QueryRow(ctx, `SELECT a.payload->'catalog' FROM workshop_operations a
 WHERE a.user_id=$1 AND a.kind='catalog'
 AND NOT EXISTS (SELECT FROM workshop_operations b WHERE b.user_id=a.user_id AND b.supersedes=a.id)
 ORDER BY a.sequence DESC LIMIT 1`, userID).Scan(&personal)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return gear.AccountCatalog{}, nil, err
	}
	base, err := baseGearSchema(ctx, q, userID)
	if err != nil {
		return gear.AccountCatalog{}, nil, err
	}
	c, err := resolveGearCatalog(base, personal)
	return c, personal, err
}

func (db *DB) gearCatalog(ctx context.Context, userID string, recorded bool) (gear.AccountCatalog, *gear.PersonalCatalog, error) {
	tx, err := db.workshopTx(ctx, userID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return gear.AccountCatalog{}, nil, err
	}
	defer tx.Rollback(ctx)
	read := loadGearCatalogTx
	if recorded {
		read = GearCatalogForDisplayTx
	}
	c, personal, err := read(ctx, tx, userID)
	if err != nil {
		return c, personal, err
	}
	if err := tx.Commit(ctx); err != nil {
		return gear.AccountCatalog{}, nil, err
	}
	return c, personal, nil
}

// GearCatalogForDisplayTx is GetGearCatalogForDisplay inside a transaction
// that already belongs to the account.
func GearCatalogForDisplayTx(ctx context.Context, q Querier, userID string) (gear.AccountCatalog, *gear.PersonalCatalog, error) {
	c, personal, err := loadGearCatalogTx(ctx, q, userID)
	if err != nil {
		return c, personal, err
	}
	identities, err := loadPersonalTypeIdentities(ctx, q, userID)
	if err != nil {
		return gear.AccountCatalog{}, nil, err
	}
	return workshop.CatalogWithTypes(c, identities), personal, nil
}

// GearEntryKindsTx returns what decides whether an entry of the equipment
// list is whole gear or a part, by its recorded type. Own and deleted types of
// the account count as well. It is the only place for this decision.
func GearEntryKindsTx(ctx context.Context, q Querier, userID string) (func(typeKey string) gear.EntryKind, error) {
	c, _, err := GearCatalogForDisplayTx(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("read kinds of equipment: %w", err)
	}
	return c.ComponentTypeResolver().EntryKind, nil
}

// loadPersonalTypeIdentities reads the latest identity recorded with each own
// type of the account.
func loadPersonalTypeIdentities(ctx context.Context, q Querier, userID string) ([]*workshop.Identity, error) {
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (target_kind, payload->'identity'->>'typeKey') payload->'identity'
 FROM workshop_operations WHERE user_id=$1 AND starts_with(payload->'identity'->>'typeKey', $2)
 ORDER BY target_kind, payload->'identity'->>'typeKey', sequence DESC`, userID, catalog.PersonalPrefix)
	if err != nil {
		return nil, fmt.Errorf("read own types in use: %w", err)
	}
	identities, err := pgx.CollectRows(rows, pgx.RowTo[*workshop.Identity])
	if err != nil {
		return nil, fmt.Errorf("read own types in use: %w", err)
	}
	return identities, nil
}

func resolveGearCatalog(base gear.GearSchema, personal *gear.PersonalCatalog) (gear.AccountCatalog, error) {
	if personal == nil {
		return gear.NewAccountCatalog(base), nil
	}
	return gear.MergePersonalCatalog(base, *personal)
}

func baseGearSchema(ctx context.Context, q Querier, userID string) (gear.GearSchema, error) {
	rows, err := listGearSchemaDefinitions(ctx, q, userID)
	if err != nil {
		return gear.GearSchema{}, err
	}
	if len(rows) == 0 {
		return gear.Schema, nil
	}

	custom, err := rowsToUserDefinitions(rows)
	if err != nil {
		return gear.GearSchema{}, err
	}

	return gear.MergeSchemaWithUserCustom(gear.Schema, custom)
}

// UpsertGearSchemaDefinition inserts or replaces the user-override for a
// single type_key. The definition is JSON-encoded from def.
func (db *DB) UpsertGearSchemaDefinition(ctx context.Context, userID, typeKey string, def gear.UserSchemaDefinition) error {
	data, err := json.Marshal(def)
	if err != nil {
		return fmt.Errorf("marshal gear schema definition: %w", err)
	}
	_, err = db.Pool.Exec(ctx, `
		INSERT INTO gear_schema_definitions (user_id, type_key, definition)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id, type_key) DO UPDATE SET definition = EXCLUDED.definition, updated_at = now()`,
		userID, typeKey, data,
	)
	if err != nil {
		return fmt.Errorf("upsert gear schema definition: %w", err)
	}
	return nil
}

// DeleteGearSchemaDefinition removes the user override for a type_key.
func (db *DB) DeleteGearSchemaDefinition(ctx context.Context, userID, typeKey string) error {
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM gear_schema_definitions WHERE user_id = $1 AND type_key = $2`,
		userID, typeKey,
	)
	if err != nil {
		return fmt.Errorf("delete gear schema definition: %w", err)
	}
	return nil
}

// ListGearSchemaDefinitions returns all user-override definitions for the given user.
func (db *DB) ListGearSchemaDefinitions(ctx context.Context, userID string) ([]gear.UserSchemaDefinition, error) {
	rows, err := listGearSchemaDefinitions(ctx, db.Pool, userID)
	if err != nil {
		return nil, err
	}
	return rowsToUserDefinitions(rows)
}

func rowsToUserDefinitions(rows []gearSchemaRow) ([]gear.UserSchemaDefinition, error) {
	defs := make([]gear.UserSchemaDefinition, 0, len(rows))
	for _, r := range rows {
		var def gear.UserSchemaDefinition
		if err := json.Unmarshal(r.Definition, &def); err != nil {
			return nil, fmt.Errorf("unmarshal gear schema definition for type %q: %w", r.TypeKey, err)
		}
		// type_key from DB row is authoritative (not the JSON body).
		def.TypeKey = r.TypeKey
		defs = append(defs, def)
	}
	return defs, nil
}
