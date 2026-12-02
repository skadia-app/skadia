package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrMaxAPIKeysReached is returned when a user already has the maximum allowed
// number of active personal API keys.
var ErrMaxAPIKeysReached = errors.New("max_api_keys_reached")

// APIKeyEntry is the metadata representation of a user_api_keys row.
// Plaintext keys and key_hash are never included.
type APIKeyEntry struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	Scopes     []string   `json:"scopes"`
	Status     string     `json:"status"` // "active" | "expired" | "revoked"
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	LastUsedIP *string    `json:"last_used_ip"`
}

func computeAPIKeyStatus(expiresAt, revokedAt *time.Time, now time.Time) string {
	if revokedAt != nil {
		return "revoked"
	}
	if expiresAt != nil && !expiresAt.After(now) {
		return "expired"
	}
	return "active"
}

// CreateAPIKey atomically enforces maxActive active keys per user using a
// per-user advisory transaction lock and inserts a new API key record.
func (db *DB) CreateAPIKey(
	ctx context.Context,
	userID, name, keyPrefix, keyHash string,
	scopes []string,
	expiresAt *time.Time,
	maxActive int,
) (*APIKeyEntry, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create api key begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('api_keys:' || $1))`, userID); err != nil {
		return nil, fmt.Errorf("create api key advisory lock: %w", err)
	}

	var activeCount int
	if err := tx.QueryRow(ctx, `
		SELECT count(*)
		  FROM user_api_keys
		 WHERE user_id = $1
		   AND revoked_at IS NULL
		   AND (expires_at IS NULL OR expires_at > NOW())`,
		userID,
	).Scan(&activeCount); err != nil {
		return nil, fmt.Errorf("create api key count active: %w", err)
	}
	if activeCount >= maxActive {
		return nil, ErrMaxAPIKeysReached
	}

	var e APIKeyEntry
	err = tx.QueryRow(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id::text, name, key_prefix, scopes, created_at, expires_at, revoked_at, last_used_at, host(last_used_ip)`,
		userID, name, keyPrefix, keyHash, scopes, expiresAt,
	).Scan(
		&e.ID, &e.Name, &e.KeyPrefix, &e.Scopes,
		&e.CreatedAt, &e.ExpiresAt, &e.RevokedAt, &e.LastUsedAt, &e.LastUsedIP,
	)
	if err != nil {
		return nil, fmt.Errorf("create api key insert: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create api key commit: %w", err)
	}

	e.Status = computeAPIKeyStatus(e.ExpiresAt, e.RevokedAt, time.Now())
	return &e, nil
}

// ListUserAPIKeys returns all API keys belonging to userID ordered newest-first,
// along with the number of currently active keys.
func (db *DB) ListUserAPIKeys(ctx context.Context, userID string) ([]APIKeyEntry, int, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text, name, key_prefix, scopes, created_at, expires_at, revoked_at, last_used_at, host(last_used_ip)
		  FROM user_api_keys
		 WHERE user_id = $1
		 ORDER BY created_at DESC`,
		userID,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list user api keys: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	keys := make([]APIKeyEntry, 0)
	activeCount := 0
	for rows.Next() {
		var e APIKeyEntry
		if err := rows.Scan(
			&e.ID, &e.Name, &e.KeyPrefix, &e.Scopes,
			&e.CreatedAt, &e.ExpiresAt, &e.RevokedAt, &e.LastUsedAt, &e.LastUsedIP,
		); err != nil {
			return nil, 0, fmt.Errorf("scan user api key: %w", err)
		}
		if e.Scopes == nil {
			e.Scopes = []string{}
		}
		e.Status = computeAPIKeyStatus(e.ExpiresAt, e.RevokedAt, now)
		if e.Status == "active" {
			activeCount++
		}
		keys = append(keys, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate user api keys: %w", err)
	}
	return keys, activeCount, nil
}

// UserExists reports whether a user row with userID exists (including soft-deleted
// rows so admins can inspect or revoke historical credentials).
func (db *DB) UserExists(ctx context.Context, userID string) (bool, error) {
	var exists bool
	if err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE id = $1)`, userID,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check user exists: %w", err)
	}
	return exists, nil
}

// ListUserAPIKeysPaginated returns a paginated slice of API keys for userID
// along with the total key count and active key count across all pages
// (used by admin user management).
func (db *DB) ListUserAPIKeysPaginated(ctx context.Context, userID string, limit, offset int) ([]APIKeyEntry, int, int, error) {
	var total, activeCount int
	if err := db.Pool.QueryRow(ctx, `
		SELECT count(*),
		       count(*) FILTER (WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()))
		  FROM user_api_keys
		 WHERE user_id = $1`, userID,
	).Scan(&total, &activeCount); err != nil {
		return nil, 0, 0, fmt.Errorf("count user api keys: %w", err)
	}

	rows, err := db.Pool.Query(ctx, `
		SELECT id::text, name, key_prefix, scopes, created_at, expires_at, revoked_at, last_used_at, host(last_used_ip)
		  FROM user_api_keys
		 WHERE user_id = $1
		 ORDER BY created_at DESC
		 LIMIT $2 OFFSET $3`,
		userID, limit, offset,
	)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list user api keys paginated: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	keys := make([]APIKeyEntry, 0)
	for rows.Next() {
		var e APIKeyEntry
		if err := rows.Scan(
			&e.ID, &e.Name, &e.KeyPrefix, &e.Scopes,
			&e.CreatedAt, &e.ExpiresAt, &e.RevokedAt, &e.LastUsedAt, &e.LastUsedIP,
		); err != nil {
			return nil, 0, 0, fmt.Errorf("scan user api key: %w", err)
		}
		if e.Scopes == nil {
			e.Scopes = []string{}
		}
		e.Status = computeAPIKeyStatus(e.ExpiresAt, e.RevokedAt, now)
		keys = append(keys, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("iterate user api keys: %w", err)
	}
	return keys, total, activeCount, nil
}

// RevokeUserAPIKey soft-revokes a single key owned by targetUserID.
// Enforces ownership via WHERE id = $1 AND user_id = $2.
// Returns found=false if the key does not exist or belongs to a different user.
// Idempotent when already revoked (returns alreadyRevoked=true, found=true).
func (db *DB) RevokeUserAPIKey(
	ctx context.Context,
	targetUserID, keyID, revokedBy string,
) (keyPrefix, name string, alreadyRevoked, found bool, err error) {
	var existingRevokedAt *time.Time
	err = db.Pool.QueryRow(ctx, `
		SELECT key_prefix, name, revoked_at
		  FROM user_api_keys
		 WHERE id = $1 AND user_id = $2`,
		keyID, targetUserID,
	).Scan(&keyPrefix, &name, &existingRevokedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", false, false, nil
		}
		return "", "", false, false, fmt.Errorf("lookup api key for revoke: %w", err)
	}
	if existingRevokedAt != nil {
		return keyPrefix, name, true, true, nil
	}

	tag, err := db.Pool.Exec(ctx, `
		UPDATE user_api_keys
		   SET revoked_at = NOW(), revoked_by = $3
		 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
		keyID, targetUserID, revokedBy,
	)
	if err != nil {
		return "", "", false, false, fmt.Errorf("revoke api key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return keyPrefix, name, true, true, nil
	}
	return keyPrefix, name, false, true, nil
}

// RevokeAllUserAPIKeys revokes all non-revoked API keys for targetUserID.
func (db *DB) RevokeAllUserAPIKeys(ctx context.Context, targetUserID, revokedBy string) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE user_api_keys
		   SET revoked_at = NOW(), revoked_by = $2
		 WHERE user_id = $1 AND revoked_at IS NULL`,
		targetUserID, revokedBy,
	)
	if err != nil {
		return 0, fmt.Errorf("revoke all user api keys: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RevokeAllUserAPIKeysTx revokes all non-revoked API keys for targetUserID inside tx.
func (db *DB) RevokeAllUserAPIKeysTx(ctx context.Context, tx pgx.Tx, targetUserID, revokedBy string) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE user_api_keys
		   SET revoked_at = NOW(), revoked_by = $2
		 WHERE user_id = $1 AND revoked_at IS NULL`,
		targetUserID, revokedBy,
	)
	if err != nil {
		return 0, fmt.Errorf("revoke all user api keys tx: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RevokeUserAdminAPIKeysTx revokes all non-revoked API keys containing admin:ops
// or admin:full for targetUserID inside tx (used when demoting an admin).
func (db *DB) RevokeUserAdminAPIKeysTx(ctx context.Context, tx pgx.Tx, targetUserID, revokedBy string) (int64, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE user_api_keys
		   SET revoked_at = NOW(), revoked_by = $2
		 WHERE user_id = $1
		   AND revoked_at IS NULL
		   AND scopes && ARRAY['admin:ops','admin:full']`,
		targetUserID, revokedBy,
	)
	if err != nil {
		return 0, fmt.Errorf("revoke admin api keys tx: %w", err)
	}
	return tag.RowsAffected(), nil
}
