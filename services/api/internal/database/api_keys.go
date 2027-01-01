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

// AgentAccessKeyScope is the only scope of a key that belongs to an external
// agent access. No route of the REST interface accepts it.
const AgentAccessKeyScope = "agent:access"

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

// NewAPIKey describes an API key to be issued.
type NewAPIKey struct {
	UserID, Name, Prefix, Hash string
	Scopes                     []string
	ExpiresAt                  *time.Time
	// Session is the generation of the session that asks for the key; nil if
	// no session does.
	Session *int
	// MaxActive limits the active keys of the account. It does not apply to the
	// key of an agent access: the number of accesses has a limit of its own.
	MaxActive int
	// AccessID names the agent access that the key belongs to; nil for an
	// ordinary key.
	AccessID *string
}

// CreateAPIKey issues an API key in a transaction of its own, see CreateAPIKeyTx.
func (db *DB) CreateAPIKey(ctx context.Context, key NewAPIKey) (*APIKeyEntry, error) {
	var entry *APIKeyEntry
	err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) (err error) {
		entry, err = db.CreateAPIKeyTx(ctx, tx, key)
		return err
	})
	if err != nil {
		return nil, err
	}
	return entry, nil
}

// CreateAPIKeyTx issues an API key with tx. It returns ErrAccountInactive for a
// locked or deleted account, ErrSessionsEnded if the asking session was ended,
// and ErrMaxAPIKeysReached at the limit.
func (db *DB) CreateAPIKeyTx(ctx context.Context, tx pgx.Tx, key NewAPIKey) (*APIKeyEntry, error) {
	if err := admitCredentialTx(ctx, tx, key.UserID, key.Session); err != nil {
		return nil, err
	}

	if key.AccessID == nil {
		var activeCount int
		if err := tx.QueryRow(ctx, `
			SELECT count(*)
			  FROM user_api_keys
			 WHERE user_id = $1
			   AND access_id IS NULL
			   AND revoked_at IS NULL
			   AND (expires_at IS NULL OR expires_at > NOW())`,
			key.UserID,
		).Scan(&activeCount); err != nil {
			return nil, fmt.Errorf("create api key count active: %w", err)
		}
		if activeCount >= key.MaxActive {
			return nil, ErrMaxAPIKeysReached
		}
	}

	var e APIKeyEntry
	err := tx.QueryRow(ctx, `
		INSERT INTO user_api_keys (user_id, name, key_prefix, key_hash, scopes, expires_at, access_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id::text, name, key_prefix, scopes, created_at, expires_at, revoked_at, last_used_at, host(last_used_ip)`,
		key.UserID, key.Name, key.Prefix, key.Hash, key.Scopes, key.ExpiresAt, key.AccessID,
	).Scan(
		&e.ID, &e.Name, &e.KeyPrefix, &e.Scopes,
		&e.CreatedAt, &e.ExpiresAt, &e.RevokedAt, &e.LastUsedAt, &e.LastUsedIP,
	)
	if err != nil {
		return nil, fmt.Errorf("create api key insert: %w", err)
	}
	e.Status = computeAPIKeyStatus(e.ExpiresAt, e.RevokedAt, time.Now())
	return &e, nil
}

// ListUserAPIKeys returns the ordinary API keys of userID ordered newest-first,
// along with the number of currently active ones. The keys of agent accesses
// are shown with their access.
func (db *DB) ListUserAPIKeys(ctx context.Context, userID string) ([]APIKeyEntry, int, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT id::text, name, key_prefix, scopes, created_at, expires_at, revoked_at, last_used_at, host(last_used_ip)
		  FROM user_api_keys
		 WHERE user_id = $1 AND access_id IS NULL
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
// (used by admin user management). It includes the keys of agent accesses.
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

// holdAPIKeysTx orders a revocation with every other change of the credentials.
// The revoked keys name revokedBy, so its account is held as well.
func holdAPIKeysTx(ctx context.Context, tx pgx.Tx, targetUserID, revokedBy string) error {
	if err := holdAccountsTx(ctx, tx, targetUserID, revokedBy); err != nil {
		return err
	}
	return lockCredentialsTx(ctx, tx, targetUserID)
}

// RevokeUserAPIKey soft-revokes a single key owned by targetUserID.
// Enforces ownership via WHERE id = $1 AND user_id = $2.
// Returns found=false if the key does not exist or belongs to a different user.
// Idempotent when already revoked (returns alreadyRevoked=true, found=true).
func (db *DB) RevokeUserAPIKey(
	ctx context.Context,
	targetUserID, keyID, revokedBy string,
) (keyPrefix, name string, alreadyRevoked, found bool, err error) {
	return db.revokeAPIKey(ctx, targetUserID, keyID, revokedBy, true)
}

// RevokeOwnAPIKey is RevokeUserAPIKey for the owner of an ordinary key. The key
// of an agent access is not found: it is replaced or ended with its access.
func (db *DB) RevokeOwnAPIKey(ctx context.Context, userID, keyID string) (keyPrefix, name string, alreadyRevoked, found bool, err error) {
	return db.revokeAPIKey(ctx, userID, keyID, userID, false)
}

func (db *DB) revokeAPIKey(
	ctx context.Context,
	targetUserID, keyID, revokedBy string, withAccessKeys bool,
) (keyPrefix, name string, alreadyRevoked, found bool, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := holdAPIKeysTx(ctx, tx, targetUserID, revokedBy); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			SELECT key_prefix, name, revoked_at IS NOT NULL
			  FROM user_api_keys
			 WHERE id = $1 AND user_id = $2 AND (access_id IS NULL OR $3)`,
			keyID, targetUserID, withAccessKeys,
		).Scan(&keyPrefix, &name, &alreadyRevoked); err != nil || alreadyRevoked {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE user_api_keys
			   SET revoked_at = NOW(), revoked_by = $3
			 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`,
			keyID, targetUserID, revokedBy)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, false, nil
	}
	if err != nil {
		return "", "", false, false, fmt.Errorf("revoke api key: %w", err)
	}
	return keyPrefix, name, alreadyRevoked, true, nil
}

// RevokeAccessAPIKeyTx revokes the key of an agent access inside tx.
func (db *DB) RevokeAccessAPIKeyTx(ctx context.Context, tx pgx.Tx, userID, accessID, revokedBy string) error {
	if err := holdAPIKeysTx(ctx, tx, userID, revokedBy); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE user_api_keys
		   SET revoked_at = NOW(), revoked_by = $3
		 WHERE user_id = $1 AND access_id = $2 AND revoked_at IS NULL`,
		userID, accessID, revokedBy,
	); err != nil {
		return fmt.Errorf("revoke key of agent access: %w", err)
	}
	return nil
}

// RenameAccessAPIKeysTx gives the keys of an agent access its name inside tx.
func (db *DB) RenameAccessAPIKeysTx(ctx context.Context, tx pgx.Tx, userID, accessID, name string) error {
	if err := holdAPIKeysTx(ctx, tx, userID, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE user_api_keys SET name = $3 WHERE user_id = $1 AND access_id = $2`, userID, accessID, name,
	); err != nil {
		return fmt.Errorf("rename keys of agent access: %w", err)
	}
	return nil
}

// RevokeAllUserAPIKeys revokes all non-revoked API keys for targetUserID.
func (db *DB) RevokeAllUserAPIKeys(ctx context.Context, targetUserID, revokedBy string) (count int64, err error) {
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		count, err = db.RevokeAllUserAPIKeysTx(ctx, tx, targetUserID, revokedBy)
		return err
	})
	return count, err
}

// RevokeAllUserAPIKeysTx revokes all non-revoked API keys for targetUserID inside tx.
func (db *DB) RevokeAllUserAPIKeysTx(ctx context.Context, tx pgx.Tx, targetUserID, revokedBy string) (int64, error) {
	if err := holdAPIKeysTx(ctx, tx, targetUserID, revokedBy); err != nil {
		return 0, err
	}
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
	if err := holdAPIKeysTx(ctx, tx, targetUserID, revokedBy); err != nil {
		return 0, err
	}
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
