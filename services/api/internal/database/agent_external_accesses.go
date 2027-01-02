package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxExternalAccesses is the number of external accesses an account can have.
const MaxExternalAccesses = 10

var (
	// ErrMaxAccessesReached reports an account that has all its external
	// accesses already.
	ErrMaxAccessesReached = errors.New("max_accesses_reached")
	// ErrAccessNotFound reports an ID that names no external access of the
	// account. It does not tell why.
	ErrAccessNotFound = errors.New("access not found")
	// ErrAccessChanged reports rights that were changed after the caller read
	// them. Nothing was stored.
	ErrAccessChanged = errors.New("access changed in the meantime")
)

// ExternalAccess is the access of a program outside of Skadia. The columns with
// the write rights of the assistant have no effect on it. The state is that of
// its current key.
type ExternalAccess struct {
	ID         string
	Name       string
	ReadScopes []string
	// WriteScopes are the areas the program may change, always a part of
	// ReadScopes.
	WriteScopes []string
	// UpdatedAt changes with every stored change of the access.
	UpdatedAt    time.Time
	Status       string // "active" | "expired" | "revoked"
	KeyID        string `json:"-"`
	KeyPrefix    string
	CreatedAt    time.Time
	KeyCreatedAt *time.Time
	ExpiresAt    *time.Time
	LastUsedAt   *time.Time
}

// ExternalAccesses returns the external accesses of an account, newest first.
func (db *DB) ExternalAccesses(ctx context.Context, userID string) ([]ExternalAccess, error) {
	accesses := []ExternalAccess{}
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
		accesses, err = externalAccessesTx(ctx, tx, userID, nil)
		return err
	})
	return accesses, err
}

// GetExternalAccess returns one external access of the account.
func (db *DB) GetExternalAccess(ctx context.Context, userID, accessID string) (*ExternalAccess, error) {
	var access *ExternalAccess
	err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
		access, err = ExternalAccessTx(ctx, tx, userID, accessID)
		return err
	})
	return access, err
}

// ExternalAccessTx reads one external access within a transaction of the
// account. A caller that holds a connection needs no second one that way.
func ExternalAccessTx(ctx context.Context, tx pgx.Tx, userID, accessID string) (*ExternalAccess, error) {
	accesses, err := externalAccessesTx(ctx, tx, userID, &accessID)
	if err != nil {
		return nil, err
	}
	if len(accesses) == 0 {
		return nil, ErrAccessNotFound
	}
	return &accesses[0], nil
}

// externalAccessesTx reads the accesses with their current key: the one that is
// not revoked, or else the one revoked last.
func externalAccessesTx(ctx context.Context, tx pgx.Tx, userID string, accessID *string) ([]ExternalAccess, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.id::text, a.name, a.read_scopes, a.write_scopes, a.updated_at, a.created_at, COALESCE(k.key_prefix, ''), k.created_at,
		       k.expires_at, k.revoked_at, k.last_used_at, COALESCE(k.id::text, '')
		  FROM agent_accesses a
		  LEFT JOIN LATERAL (
		       SELECT * FROM user_api_keys
		        WHERE user_id = a.user_id AND access_id = a.id
		        ORDER BY revoked_at DESC NULLS FIRST, created_at DESC
		        LIMIT 1) k ON true
		 WHERE a.user_id = $1 AND a.kind = 'external' AND ($2::uuid IS NULL OR a.id = $2)
		 ORDER BY a.created_at DESC, a.id`, userID, accessID)
	if err != nil {
		return nil, fmt.Errorf("read external accesses: %w", err)
	}
	now := time.Now()
	accesses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ExternalAccess, error) {
		var access ExternalAccess
		var scopes, writeScopes []byte
		var revokedAt *time.Time

		if err := row.Scan(&access.ID, &access.Name, &scopes, &writeScopes, &access.UpdatedAt, &access.CreatedAt, &access.KeyPrefix, &access.KeyCreatedAt,
			&access.ExpiresAt, &revokedAt, &access.LastUsedAt, &access.KeyID); err != nil {
			return access, err
		}
		access.Status = computeAPIKeyStatus(access.ExpiresAt, revokedAt, now)
		if access.KeyID == "" {
			access.Status = "revoked"
		}
		var err error
		if access.ReadScopes, err = textElements(scopes); err != nil {
			return access, err
		}
		access.WriteScopes, err = textElements(writeScopes)
		return access, err
	})
	if err != nil {
		return nil, fmt.Errorf("read external accesses: %w", err)
	}
	return accesses, nil
}

// Every change of an external access takes its locks in one order: the account,
// the access, the credential lock of the account, the key.

// lockAccessAccountTx makes tx the only one that changes the external accesses
// of the account.
func lockAccessAccountTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID); err != nil {
		return fmt.Errorf("lock account of agent access: %w", err)
	}
	return nil
}

// CreateExternalAccess stores an access together with its key. The key takes
// the name of the access. At the limit it returns ErrMaxAccessesReached, and
// it returns the errors of CreateAPIKeyTx.
func (db *DB) CreateExternalAccess(ctx context.Context, name string, readScopes []string, key NewAPIKey) (*ExternalAccess, error) {
	scopes, err := json.Marshal(nonNil(readScopes))
	if err != nil {
		return nil, fmt.Errorf("marshal read scopes: %w", err)
	}
	var access *ExternalAccess
	err = db.WithUserTx(ctx, key.UserID, func(tx pgx.Tx) error {
		if err := lockAccessAccountTx(ctx, tx, key.UserID); err != nil {
			return err
		}
		// Counted after the wait for the account, or two requests could both
		// take the last place.
		var count int
		if err := tx.QueryRow(ctx,
			`SELECT count(*) FROM agent_accesses WHERE user_id = $1 AND kind = 'external'`, key.UserID).Scan(&count); err != nil {
			return fmt.Errorf("count external accesses: %w", err)
		}
		if count >= MaxExternalAccesses {
			return ErrMaxAccessesReached
		}
		var id string
		if err := tx.QueryRow(ctx, `
			INSERT INTO agent_accesses (user_id, kind, name, read_scopes)
			VALUES ($1, 'external', $2, $3::jsonb)
			RETURNING id::text`, key.UserID, name, scopes).Scan(&id); err != nil {
			return fmt.Errorf("store external access: %w", err)
		}
		if err := db.issueAccessKeyTx(ctx, tx, id, name, key); err != nil {
			return err
		}
		access, err = ExternalAccessTx(ctx, tx, key.UserID, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return access, nil
}

func (db *DB) issueAccessKeyTx(ctx context.Context, tx pgx.Tx, accessID, name string, key NewAPIKey) error {
	key.AccessID, key.Name, key.Scopes = &accessID, name, []string{AgentAccessKeyScope}
	_, err := db.CreateAPIKeyTx(ctx, tx, key)
	return err
}

// ExternalAccessChange is what the user stores for an access.
type ExternalAccessChange struct {
	Name       string
	ReadScopes []string
	// WriteScopes replace the stored areas; nil keeps those that can still be
	// read.
	WriteScopes []string
	// Seen is the UpdatedAt the user decided on. If set, a newer state wins and
	// the change returns ErrAccessChanged.
	Seen *time.Time
}

// UpdateExternalAccess replaces the name and the rights. The key takes the new
// name. The table itself takes write rights away with the read rights.
func (db *DB) UpdateExternalAccess(ctx context.Context, userID, accessID string, change ExternalAccessChange) (*ExternalAccess, error) {
	scopes, err := json.Marshal(nonNil(change.ReadScopes))
	if err != nil {
		return nil, fmt.Errorf("marshal read scopes: %w", err)
	}
	var writeScopes []byte
	if change.WriteScopes != nil {
		if writeScopes, err = json.Marshal(change.WriteScopes); err != nil {
			return nil, fmt.Errorf("marshal write scopes: %w", err)
		}
	}
	var access *ExternalAccess
	err = db.changeExternalAccess(ctx, userID, accessID, func(tx pgx.Tx, _ string) error {
		// The time always moves on, also after the clock went back: two states
		// with the same time would look like one.
		tag, err := tx.Exec(ctx, `
			UPDATE agent_accesses
			   SET name = $3, read_scopes = $4::jsonb, write_scopes = COALESCE($5::jsonb, write_scopes),
			       updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond')
			 WHERE id = $1 AND user_id = $2 AND ($6::timestamptz IS NULL OR updated_at = $6)`,
			accessID, userID, change.Name, scopes, writeScopes, change.Seen)
		if err != nil {
			return fmt.Errorf("update external access: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrAccessChanged
		}
		if err := db.RenameAccessAPIKeysTx(ctx, tx, userID, accessID, change.Name); err != nil {
			return err
		}
		access, err = ExternalAccessTx(ctx, tx, userID, accessID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return access, nil
}

// ReplaceExternalAccessKey revokes the key of an access and issues the new one
// in one step. It returns the errors of CreateAPIKeyTx.
func (db *DB) ReplaceExternalAccessKey(ctx context.Context, accessID string, key NewAPIKey) (*ExternalAccess, error) {
	var access *ExternalAccess
	err := db.changeExternalAccess(ctx, key.UserID, accessID, func(tx pgx.Tx, name string) error {
		if err := db.RevokeAccessAPIKeyTx(ctx, tx, key.UserID, accessID, key.UserID); err != nil {
			return err
		}
		if err := db.issueAccessKeyTx(ctx, tx, accessID, name, key); err != nil {
			return err
		}
		var err error
		access, err = ExternalAccessTx(ctx, tx, key.UserID, accessID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return access, nil
}

// EndExternalAccess removes an access with its keys and returns its name.
func (db *DB) EndExternalAccess(ctx context.Context, userID, accessID string) (name string, err error) {
	err = db.changeExternalAccess(ctx, userID, accessID, func(tx pgx.Tx, current string) error {
		name = current
		if err := db.RevokeAccessAPIKeyTx(ctx, tx, userID, accessID, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM agent_accesses WHERE id = $1 AND user_id = $2`, accessID, userID); err != nil {
			return fmt.Errorf("end external access: %w", err)
		}
		return nil
	})
	return name, err
}

// changeExternalAccess runs change in a transaction that holds the account and
// the access.
func (db *DB) changeExternalAccess(ctx context.Context, userID, accessID string, change func(tx pgx.Tx, name string) error) error {
	return db.WithUserTx(ctx, userID, func(tx pgx.Tx) error {
		if err := lockAccessAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		var name string
		err := tx.QueryRow(ctx, `
			SELECT name FROM agent_accesses
			 WHERE id = $1 AND user_id = $2 AND kind = 'external' FOR UPDATE`, accessID, userID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAccessNotFound
		}
		if err != nil {
			return fmt.Errorf("lock external access: %w", err)
		}
		return change(tx, name)
	})
}
