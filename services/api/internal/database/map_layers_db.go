package database

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// Sentinel errors for the map-layer DB layer. Callers MUST use errors.Is.
var (
	ErrSystemLayerImmutable = errors.New("system layer immutable")
	ErrDuplicateName        = errors.New("duplicate name")
	ErrLimitReached         = errors.New("limit reached")
	ErrStaleUpdate          = errors.New("stale updated_at")
	// ErrBulkSortItemNotFound is returned by BulkSort* when an item ID does not
	// match any row owned by the caller. The transaction is rolled back before return.
	ErrBulkSortItemNotFound = errors.New("bulk sort item not found")
)

// SystemLayerImmutableError is an ErrSystemLayerImmutable that names the fields
// an update tried to change.
type SystemLayerImmutableError struct{ Fields []string }

func (e *SystemLayerImmutableError) Error() string {
	return ErrSystemLayerImmutable.Error() + ": " + strings.Join(e.Fields, ", ")
}

func (e *SystemLayerImmutableError) Is(target error) bool { return target == ErrSystemLayerImmutable }

// SortItem is a (id, sort_order) tuple used by BulkSort* functions.
type SortItem struct {
	ID        int64 `json:"id"`
	SortOrder int32 `json:"sort_order"`
}

// ─── map_layers ──────────────────────────────────────────────────────────────

// mapLayerFieldColumns are the columns both tables have for the settings of a
// layer, in the order of model.MapLayerFields.Refs.
var mapLayerFieldColumns = strings.Join(model.MapLayerColumns(), ", ")

// mapLayerFieldValues lists the parameters for mapLayerFieldColumns, starting
// with $first.
func mapLayerFieldValues(first int) string {
	return sqlParameters(first, len(model.MapLayerColumns()))
}

var mapLayerColumns = `id, key, is_system, requires_capability, created_at, updated_at, ` + mapLayerFieldColumns

func scanMapLayer(row pgx.CollectableRow) (m model.MapLayer, err error) {
	err = row.Scan(append([]any{
		&m.ID, &m.Key, &m.IsSystem, &m.RequiresCapability, &m.CreatedAt, &m.UpdatedAt,
	}, m.Refs()...)...)
	return m, err
}

// ListMapLayers returns rows from map_layers ordered by (role, sort_order, id).
// When includeDisabled is false, only rows with enabled=true are returned —
// use false for the public authenticated endpoint, true for the admin endpoint.
func (db *DB) ListMapLayers(ctx context.Context, includeDisabled bool) ([]model.MapLayer, error) {
	ctx = dbaccount.System(ctx, dbaccount.Settings)
	query := `SELECT ` + mapLayerColumns + ` FROM map_layers`
	if !includeDisabled {
		query += " WHERE enabled = true"
	}
	query += " ORDER BY role, sort_order, id"
	rows, err := db.Pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return collectLayers(rows, scanMapLayer)
}

// GetMapLayer returns one map layer, or ErrNotFound.
func (db *DB) GetMapLayer(ctx context.Context, id int64) (model.MapLayer, error) {
	ctx = dbaccount.System(ctx, dbaccount.Settings)
	return queryLayer(ctx, db.Pool, scanMapLayer, `SELECT `+mapLayerColumns+` FROM map_layers WHERE id = $1`, id)
}

// InsertMapLayer inserts a layer of the instance. is_system marks the layers
// Skadia ships; one created by an administrator does not set it.
// On success, m.ID / m.CreatedAt / m.UpdatedAt are populated from RETURNING.
func (db *DB) InsertMapLayer(ctx context.Context, m *model.MapLayer) error {
	err := db.Pool.QueryRow(ctx, `
		INSERT INTO map_layers (key, is_system, requires_capability, `+mapLayerFieldColumns+`)
		VALUES ($1, $2, $3, `+mapLayerFieldValues(4)+`)
		RETURNING id, created_at, updated_at
	`, append([]any{m.Key, m.IsSystem, m.RequiresCapability}, m.Refs()...)...,
	).Scan(&m.ID, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err, "map_layers_key_key") {
			return ErrDuplicateName
		}
		return err
	}
	return nil
}

// UpdateMapLayer locks the row, lets change edit the layer and stores the result.
// change sees the layer as it is now and must check the edited one. ID, key and
// the flags set by the server are not stored. An unchanged layer is not written.
//
// Returns, in this order, ErrNotFound, a SystemLayerImmutableError when change
// edited a protected field of a system layer before it returned, ErrStaleUpdate when
// ifMatchUpdatedAt is set and the row has another updated_at, and the error of
// change as it is.
func (db *DB) UpdateMapLayer(ctx context.Context, id int64, ifMatchUpdatedAt *time.Time, change func(*model.MapLayer) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		before, err := queryLayer(ctx, tx, scanMapLayer,
			`SELECT `+mapLayerColumns+` FROM map_layers WHERE id = $1 FOR UPDATE`, id)
		if err != nil {
			return err
		}
		m := before
		invalid := change(&m)
		if fields := m.ImmutableChanges(&before); before.IsSystem && len(fields) > 0 {
			return &SystemLayerImmutableError{Fields: fields}
		}
		// Before the rules: values that fit the version the caller knows may
		// break them only because of what somebody else has changed.
		if ifMatchUpdatedAt != nil && !before.UpdatedAt.Equal(*ifMatchUpdatedAt) {
			return ErrStaleUpdate
		}
		if invalid != nil {
			return invalid
		}
		if reflect.DeepEqual(m, before) {
			return nil
		}
		_, err = tx.Exec(ctx, `
			UPDATE map_layers
			SET (requires_capability, `+mapLayerFieldColumns+`) = ($2, `+mapLayerFieldValues(3)+`)
			WHERE id = $1`,
			append([]any{id, m.RequiresCapability}, m.Refs()...)...)
		return err
	})
}

// DeleteMapLayer deletes a non-system layer. Returns ErrSystemLayerImmutable for
// is_system=true rows and ErrNotFound if the id does not exist.
func (db *DB) DeleteMapLayer(ctx context.Context, id int64) error {
	var isSystem bool
	err := db.Pool.QueryRow(ctx, `SELECT is_system FROM map_layers WHERE id = $1`, id).Scan(&isSystem)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if isSystem {
		return ErrSystemLayerImmutable
	}
	_, err = db.Pool.Exec(ctx, `DELETE FROM map_layers WHERE id = $1`, id)
	return err
}

// BulkSortMapLayers updates sort_order for a list of (id, sort_order) pairs in one
// SERIALIZABLE transaction to prevent torn-ordering when two admins drag-sort concurrently.
// Caller MUST retry on serialization failure (SQLSTATE 40001).
func (db *DB) BulkSortMapLayers(ctx context.Context, items []SortItem) error {
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Lock all affected rows up-front so the snapshot is consistent across the loop.
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM map_layers WHERE id = ANY($1) FOR UPDATE`, ids); err != nil {
		return err
	}
	for _, it := range items {
		tag, err := tx.Exec(ctx,
			`UPDATE map_layers SET sort_order = $1 WHERE id = $2`, it.SortOrder, it.ID,
		)
		if err != nil {
			return err
		}
		// Reject silently-ignored IDs (unknown or not matched) so callers get 422
		// instead of a spurious 200 that hides a stale client payload.
		if tag.RowsAffected() != 1 {
			return ErrBulkSortItemNotFound
		}
	}
	return tx.Commit(ctx)
}

// ─── system_layer_visibility ─────────────────────────────────────────────────

// ListSystemLayerVisibility returns all visibility overrides ordered by layer_key.
func (db *DB) ListSystemLayerVisibility(ctx context.Context) ([]model.SystemLayerVisibility, error) {
	ctx = dbaccount.System(ctx, dbaccount.Settings)
	rows, err := db.Pool.Query(ctx, `
		SELECT layer_key, enabled, default_enabled_for_new_users, default_opacity, label_override, updated_at
		FROM system_layer_visibility
		ORDER BY layer_key
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.SystemLayerVisibility
	for rows.Next() {
		var v model.SystemLayerVisibility
		if err := rows.Scan(
			&v.LayerKey, &v.Enabled, &v.DefaultEnabledForNewUsers,
			&v.DefaultOpacity, &v.LabelOverride, &v.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// UpdateSystemLayerVisibility UPSERTs a single system_layer_visibility row.
// The patch map may contain any subset of: enabled, default_enabled_for_new_users,
// default_opacity, label_override. Unknown keys are rejected by the caller (handler),
// which also validates `key` against model.SystemLayerKeySet() — so the closed-set
// invariant holds before this function runs.
//
// Behavior: when a row for `key` exists, the patch fields are written via the
// ON CONFLICT DO UPDATE branch. When the row is missing (e.g. deleted
// out-of-band, partial down/up cycle), the INSERT branch creates it with the
// patch values inlined into the VALUES list — unpatched columns fall back to
// the migration 000333 column DEFAULTs. This way a fresh row created by an
// admin PATCH carries the patched value, not just the column default.
//
// An empty patch is a no-op and does not create a missing row — there is no
// observable change to apply, and silent row creation on an empty PATCH would
// be surprising.
func (db *DB) UpdateSystemLayerVisibility(ctx context.Context, key string, patch map[string]any) error {
	if len(patch) == 0 {
		return nil
	}
	// Build INSERT column list, VALUES placeholders, and the ON CONFLICT DO UPDATE
	// SET clause from a single ordered iteration so column/parameter ordering stays
	// in lock-step. EXCLUDED.<col> on the UPDATE branch references the row we
	// tried to insert, which keeps the SET clause one source-of-truth derived
	// from the patch keys.
	cols := make([]string, 0, len(patch)+1)
	placeholders := make([]string, 0, len(patch)+1)
	setClauses := make([]string, 0, len(patch))
	args := make([]any, 0, len(patch)+1)

	cols = append(cols, "layer_key")
	placeholders = append(placeholders, "$1")
	args = append(args, key)
	i := 2 // $1 is reserved for layer_key
	for k, v := range patch {
		col := sysVisibilityPgIdent(k)
		cols = append(cols, col)
		placeholders = append(placeholders, fmt.Sprintf("$%d", i))
		setClauses = append(setClauses, fmt.Sprintf("%s = EXCLUDED.%s", col, col))
		args = append(args, v)
		i++
	}
	query := fmt.Sprintf(
		`INSERT INTO system_layer_visibility (%s) VALUES (%s)
		 ON CONFLICT (layer_key) DO UPDATE SET %s`,
		strings.Join(cols, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(setClauses, ", "),
	)
	if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
		return err
	}
	return nil
}

// ─── user_map_layers ─────────────────────────────────────────────────────────

var userMapLayerColumns = `id, user_id, created_at, updated_at, ` + mapLayerFieldColumns

func scanUserMapLayer(row pgx.CollectableRow) (m model.UserMapLayer, err error) {
	err = row.Scan(append([]any{&m.ID, &m.UserID, &m.CreatedAt, &m.UpdatedAt}, m.Refs()...)...)
	return m, err
}

// ListUserMapLayers returns all layers owned by userID, sorted by (sort_order, id).
// userID is a UUID string matching the users.id column.
func (db *DB) ListUserMapLayers(ctx context.Context, userID string) ([]model.UserMapLayer, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT `+userMapLayerColumns+`
		FROM user_map_layers
		WHERE user_id = $1
		ORDER BY sort_order, id
	`, userID)
	if err != nil {
		return nil, err
	}
	return collectLayers(rows, scanUserMapLayer)
}

// GetUserMapLayer returns a layer owned by userID, or ErrNotFound when no row
// matches (non-existent or belongs to a different user).
func (db *DB) GetUserMapLayer(ctx context.Context, userID string, id int64) (model.UserMapLayer, error) {
	return queryLayer(ctx, db.Pool, scanUserMapLayer,
		`SELECT `+userMapLayerColumns+` FROM user_map_layers WHERE user_id = $1 AND id = $2`, userID, id)
}

// UserMapLayersFull tells whether the user already has as many own layers as
// the limit allows.
func UserMapLayersFull(ctx context.Context, tx pgx.Tx, userID string, limit int) (bool, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM user_map_layers WHERE user_id = $1`, userID).Scan(&n)
	return n >= limit, err
}

// InsertUserMapLayer enforces the per-user limit before inserting. Inserts of the
// same user wait for each other, so they cannot pass it together. Returns
// ErrLimitReached when count >= limit, ErrDuplicateName on a case-insensitive
// name collision within the same user.
// m.UserID must be set by the caller before calling.
func (db *DB) InsertUserMapLayer(ctx context.Context, m *model.UserMapLayer, limit int) error {
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('user_map_layers:' || $1, 0))`, m.UserID); err != nil {
		return err
	}
	full, err := UserMapLayersFull(ctx, tx, m.UserID, limit)
	if err != nil {
		return err
	}
	if full {
		return ErrLimitReached
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO user_map_layers (user_id, `+mapLayerFieldColumns+`)
		VALUES ($1, `+mapLayerFieldValues(2)+`)
		RETURNING id, created_at, updated_at
	`, append([]any{m.UserID}, m.Refs()...)...,
	).Scan(&m.ID, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		if isUniqueViolation(err, "user_map_layers_user_name") {
			return ErrDuplicateName
		}
		return err
	}
	return tx.Commit(ctx)
}

// UpdateUserMapLayer is UpdateMapLayer for a layer owned by userID
// (user-isolation: WHERE user_id=$1 AND id=$2). Returns ErrNotFound when no row
// matches (non-existent or belongs to a different user) and ErrDuplicateName on
// a case-insensitive name collision within the same user.
func (db *DB) UpdateUserMapLayer(ctx context.Context, userID string, id int64, change func(*model.UserMapLayer) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		before, err := queryLayer(ctx, tx, scanUserMapLayer,
			`SELECT `+userMapLayerColumns+` FROM user_map_layers WHERE user_id = $1 AND id = $2 FOR UPDATE`, userID, id)
		if err != nil {
			return err
		}
		m := before
		if err := change(&m); err != nil {
			return err
		}
		if reflect.DeepEqual(m, before) {
			return nil
		}
		_, err = tx.Exec(ctx, `
			UPDATE user_map_layers
			SET (`+mapLayerFieldColumns+`) = (`+mapLayerFieldValues(3)+`)
			WHERE user_id = $1 AND id = $2`,
			append([]any{userID, id}, m.Refs()...)...)
		if isUniqueViolation(err, "user_map_layers_user_name") {
			return ErrDuplicateName
		}
		return err
	})
}

// DeleteUserMapLayer deletes a layer owned by userID (user-isolation: WHERE user_id=$1 AND id=$2).
// Returns ErrNotFound when no row matches.
func (db *DB) DeleteUserMapLayer(ctx context.Context, userID string, id int64) error {
	tag, err := db.Pool.Exec(ctx,
		`DELETE FROM user_map_layers WHERE user_id = $1 AND id = $2`, userID, id,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// BulkSortUserMapLayers updates sort_order for a list of (id, sort_order) pairs
// belonging to userID. Uses SERIALIZABLE isolation (same as BulkSortMapLayers).
// Caller MUST retry on SQLSTATE 40001.
func (db *DB) BulkSortUserMapLayers(ctx context.Context, userID string, items []SortItem) error {
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	// Lock only rows that belong to this user to prevent cross-user lock escalation.
	if _, err := tx.Exec(ctx,
		`SELECT id FROM user_map_layers WHERE user_id = $1 AND id = ANY($2) FOR UPDATE`,
		userID, ids,
	); err != nil {
		return err
	}
	for _, it := range items {
		tag, err := tx.Exec(ctx,
			`UPDATE user_map_layers SET sort_order = $1 WHERE user_id = $2 AND id = $3`,
			it.SortOrder, userID, it.ID,
		)
		if err != nil {
			return err
		}
		// Reject items that did not match the user's own rows — prevents silent no-op
		// when a client sends an ID belonging to a different user or that does not exist.
		if tag.RowsAffected() != 1 {
			return ErrBulkSortItemNotFound
		}
	}
	return tx.Commit(ctx)
}

// ─── scan helpers ────────────────────────────────────────────────────────────

// collectLayers reads all rows. It returns nil for none, which the API passes on
// as null.
func collectLayers[T any](rows pgx.Rows, scan pgx.RowToFunc[T]) ([]T, error) {
	var none []T
	return pgx.AppendRows(none, rows, scan)
}

// queryLayer reads one row, or returns ErrNotFound.
func queryLayer[T any](ctx context.Context, q dbQueryer, scan pgx.RowToFunc[T], sql string, args ...any) (T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		var zero T
		return zero, err
	}
	layer, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return layer, ErrNotFound
	}
	return layer, err
}

// ─── SQL-injection defense: column whitelist ─────────────────────────────────

// sysVisibilityPgIdent whitelists columns PATCHable on system_layer_visibility.
func sysVisibilityPgIdent(field string) string {
	allowed := map[string]string{
		"enabled":                       "enabled",
		"default_enabled_for_new_users": "default_enabled_for_new_users",
		"default_opacity":               "default_opacity",
		"label_override":                "label_override",
	}
	if col, ok := allowed[field]; ok {
		return col
	}
	panic("unknown system_layer_visibility patch field: " + field)
}
