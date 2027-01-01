package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The sessions and API keys of an account are its credentials. Issuing and
// ending them take their locks in one order: the account rows involved, then
// the credential lock of the account, then the credentials themselves. Whoever
// comes second sees what the first one did. A transaction that changes one
// account only holds the others, which blocks no other change; one that locks
// several for a change takes them by ID.
//
// Every access token carries the session generation of its account. Ending all
// sessions raises the generation, and the sign-in check compares the two.

var (
	// ErrSessionsEnded reports that all sessions of the account were ended
	// after the caller had signed in.
	ErrSessionsEnded = errors.New("the sessions of the account were ended")
	// ErrAccountInactive reports an account that is locked, deleted or missing.
	ErrAccountInactive = errors.New("account is not active")
)

// holdAccountsTx keeps the accounts from being removed until tx ends and fixes
// the order in which one transaction reaches several of them. It waits for no
// ordinary change of an account.
func holdAccountsTx(ctx context.Context, tx pgx.Tx, userIDs ...string) error {
	if _, err := tx.Exec(ctx,
		`SELECT id FROM users WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE`, userIDs); err != nil {
		return fmt.Errorf("hold accounts: %w", err)
	}
	return nil
}

// lockCredentialsTx makes tx the only one that issues or ends credentials of
// the account. The accounts have to be held or changed before.
func lockCredentialsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('api_keys:' || $1))`, userID); err != nil {
		return fmt.Errorf("lock account credentials: %w", err)
	}
	return nil
}

// admitCredentialTx locks the credentials of an active account for a new one.
// With a session generation, the session that asks must not have been ended.
func admitCredentialTx(ctx context.Context, tx pgx.Tx, userID string, session *int) error {
	if err := holdAccountsTx(ctx, tx, userID); err != nil {
		return err
	}
	if err := lockCredentialsTx(ctx, tx, userID); err != nil {
		return err
	}
	// Read under the lock.
	generation, err := keepActiveAccountTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	if session != nil && *session != generation {
		return ErrSessionsEnded
	}
	return nil
}

// keepActiveAccountTx keeps the account from being removed until tx ends and
// returns its session generation.
func keepActiveAccountTx(ctx context.Context, tx pgx.Tx, userID string) (generation int, err error) {
	var active bool
	err = tx.QueryRow(ctx, `
		SELECT is_active AND deleted_at IS NULL AND purge_started_at IS NULL, session_generation
		FROM users WHERE id = $1 FOR KEY SHARE`, userID).Scan(&active, &generation)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return 0, ErrAccountInactive
	}
	return generation, err
}

// ChangeAccountAccess runs fn in one transaction that holds the changed account
// and the acting one from the start. The API keys name the acting account. The
// changed row is locked for the change at once: whoever holds it weakly first
// and strongly later can block with a change of the email address or username.
func (db *DB) ChangeAccountAccess(ctx context.Context, userID, actorID string, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT id FROM users WHERE id = $1 FOR NO KEY UPDATE`, userID); err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		if err := holdAccountsTx(ctx, tx, actorID); err != nil {
			return err
		}
		return fn(tx)
	})
}

// EndSessions ends every session of the account.
func (db *DB) EndSessions(ctx context.Context, userID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return db.EndSessionsTx(ctx, tx, userID)
	})
}

// EndSessionsTx ends every session of the account with tx: access tokens,
// refresh tokens and sign-ins that are waiting for their code exchange. Every
// change that has to sign an account out everywhere goes through here.
func (db *DB) EndSessionsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx,
		`UPDATE users SET session_generation = session_generation + 1 WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("end sessions: raise generation: %w", err)
	}
	if err := lockCredentialsTx(ctx, tx, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE refresh_tokens SET revoked = true WHERE user_id = $1 AND NOT revoked`, userID); err != nil {
		return fmt.Errorf("end sessions: revoke refresh tokens: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM auth_codes WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("end sessions: delete sign-in codes: %w", err)
	}
	return nil
}
