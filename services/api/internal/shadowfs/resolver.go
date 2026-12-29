// services/api/internal/shadowfs/resolver.go
package shadowfs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// ResolveUserSchema returns the effective schema template for (userID, fileType).
// Resolution priority (spec §4.2):
//  1. library.user_can_edit_schemas = "true" AND user_file_schemas override exists → user override
//  2. server_settings['library.default_schema.<fileType>'] if non-empty → global default
//  3. renderer.DefaultSchema(fileType) → built-in last-ditch fallback
//
// Lockdown (user_can_edit_schemas="false") skips the user override even if
// stored — the user value stays in DB, reactivates when lock lifts.
func ResolveUserSchema(ctx context.Context, pool *pgxpool.Pool,
	store *settings.SettingsStore, renderer *SchemaRenderer,
	userID, fileType string) (string, error) {

	return SnapshotSchema(store, renderer, fileType).Resolve(ctx, pool, userID)
}

// SchemaSnapshot holds the shared settings for one file type across a batch.
type SchemaSnapshot struct {
	fileType, fallback string
	canEdit            bool
}

func SnapshotSchema(store *settings.SettingsStore, renderer *SchemaRenderer, fileType string) SchemaSnapshot {
	canEdit := store.Get("library.user_can_edit_schemas").Value == "true"
	fallback := store.Get("library.default_schema." + fileType).Value
	if fallback == "" {
		fallback = renderer.DefaultSchema(fileType)
	}
	return SchemaSnapshot{fileType: fileType, fallback: fallback, canEdit: canEdit}
}

func (s SchemaSnapshot) Resolve(ctx context.Context, pool *pgxpool.Pool, userID string) (string, error) {
	if s.canEdit {
		var userSchema string
		err := pool.QueryRow(ctx,
			`SELECT schema_template FROM user_file_schemas WHERE user_id = $1 AND file_type = $2`,
			userID, s.fileType).Scan(&userSchema)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("resolve user schema: query user override: %w", err)
		}
		if userSchema != "" {
			return userSchema, nil
		}
	}

	return s.fallback, nil
}

// ErrUserNotFound is returned by ResolveLibraryDirName when the queried user
// does not exist (pgx.ErrNoRows). Callers should map this to HTTP 404.
// MED #25: separating "user deleted" from generic DB errors prevents 500 for
// a condition that is a normal, caller-recoverable outcome.
var ErrUserNotFound = errors.New("user not found")

// ResolveLibraryDirName returns the effective library directory prefix for userID.
// Resolution (spec §4.2):
//  1. users.library_dir_name IS NOT NULL → that value
//  2. users.id::text → UUID fallback
//
// Lockdown on user_can_edit_dir_name does NOT override an admin-set value.
// The flag only gates the user-facing PUT endpoint, not resolution.
//
// Returns ErrUserNotFound (suitable for HTTP 404) when the user row does not exist.
func ResolveLibraryDirName(ctx context.Context, pool database.Querier, userID string) (string, error) {
	var name *string
	err := pool.QueryRow(ctx,
		`SELECT library_dir_name FROM users WHERE id = $1`, userID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve library dir: query: %w", err)
	}
	if name != nil && *name != "" {
		return *name, nil
	}
	return userID, nil
}
