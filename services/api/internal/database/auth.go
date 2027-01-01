package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// --- Refresh Tokens ---

// CreateRefreshToken stores a new refresh token. The generation is the one the
// account had when it signed in or presented its previous token. It returns
// ErrSessionsEnded if all sessions were ended since then, and
// ErrAccountInactive for an account that may not sign in.
func (db *DB) CreateRefreshToken(ctx context.Context, userID string, generation int, familyID, tokenHash, userAgent string, ipAddress net.IP, expiresAt time.Time) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := admitCredentialTx(ctx, tx, userID, &generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO refresh_tokens (user_id, family_id, token_hash, user_agent, ip_address, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			userID, familyID, tokenHash, userAgent, ipAddress, expiresAt,
		); err != nil {
			return fmt.Errorf("create refresh token: %w", err)
		}
		return nil
	})
}

// RotateRefreshToken atomically revokes an old token and returns the associated user/family.
// Returns (userID, familyID, session generation of the account, error).
// If pgx.ErrNoRows: token was already revoked (reuse) or doesn't exist.
func (db *DB) RotateRefreshToken(ctx context.Context, tokenHash string) (uuid.UUID, string, int, error) {
	var err error
	ctx, err = db.signInAccount(ctx, `SELECT user_id FROM refresh_tokens WHERE token_hash = $1 AND NOT revoked AND expires_at > NOW()`, tokenHash)
	if err != nil {
		return uuid.Nil, "", 0, err
	}

	var (
		userID     uuid.UUID
		familyID   string
		generation int
	)
	err = db.Pool.QueryRow(ctx,
		`UPDATE refresh_tokens t SET revoked = true
		   FROM users u
		  WHERE t.token_hash = $1 AND t.revoked = false AND t.expires_at > NOW() AND u.id = t.user_id
		 RETURNING t.user_id, t.family_id, u.session_generation`,
		tokenHash,
	).Scan(&userID, &familyID, &generation)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", 0, pgx.ErrNoRows
		}
		return uuid.Nil, "", 0, fmt.Errorf("rotate refresh token: %w", err)
	}
	return userID, familyID, generation, nil
}

// RevokeTokenFamily revokes ALL tokens in a family (reuse detection).
func (db *DB) RevokeTokenFamily(ctx context.Context, familyID string) error {
	var err error
	ctx, err = db.signInAccount(ctx, `SELECT user_id FROM refresh_tokens WHERE family_id = $1 LIMIT 1`, familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}

	_, err = db.Pool.Exec(ctx,
		`UPDATE refresh_tokens SET revoked = true WHERE family_id = $1`,
		familyID,
	)
	if err != nil {
		return fmt.Errorf("revoke token family: %w", err)
	}
	return nil
}

// ActiveRefreshFamily identifies a session for throttling without consuming
// the cookie. Revoked tokens must still reach the replay detection path.
func (db *DB) ActiveRefreshFamily(ctx context.Context, tokenHash string) (string, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	var familyID string
	err := db.Pool.QueryRow(ctx,
		`SELECT family_id FROM refresh_tokens WHERE token_hash = $1 AND NOT revoked AND expires_at > NOW()`, tokenHash).Scan(&familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return familyID, err
}

// GetTokenFamily returns the family_id for a given token hash.
func (db *DB) GetTokenFamily(ctx context.Context, tokenHash string) (string, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	var familyID string
	err := db.Pool.QueryRow(ctx,
		"SELECT family_id FROM refresh_tokens WHERE token_hash = $1", tokenHash).Scan(&familyID)
	return familyID, err
}

// IsRevokedToken checks if a specific token hash exists and is revoked (for reuse detection).
func (db *DB) IsRevokedToken(ctx context.Context, tokenHash string) (bool, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM refresh_tokens WHERE token_hash = $1 AND revoked = true)`,
		tokenHash,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check revoked token: %w", err)
	}
	return exists, nil
}

// --- Email Tokens ---

// CreateEmailToken stores an email verification or password reset token.
// Deletes any existing token for the same user+type first (anti-email-bombing).
func (db *DB) CreateEmailToken(ctx context.Context, userID uuid.UUID, tokenHash, tokenType string, expiresAt time.Time) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("create email token: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := CreateEmailTokenTx(ctx, tx, userID, tokenHash, tokenType, expiresAt); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("create email token: commit: %w", err)
	}
	return nil
}

// CreateEmailTokenTx stores an email token inside a caller-owned transaction.
func CreateEmailTokenTx(ctx context.Context, tx pgx.Tx, userID uuid.UUID, tokenHash, tokenType string, expiresAt time.Time) error {
	// The account comes first, as in every change that drops the tokens.
	if err := holdAccountsTx(ctx, tx, userID.String()); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`DELETE FROM email_tokens WHERE user_id = $1 AND type = $2`,
		userID, tokenType,
	)
	if err != nil {
		return fmt.Errorf("create email token: delete existing: %w", err)
	}

	_, err = tx.Exec(ctx,
		`INSERT INTO email_tokens (user_id, token_hash, type, expires_at) VALUES ($1, $2, $3, $4)`,
		userID, tokenHash, tokenType, expiresAt,
	)
	if err != nil {
		return fmt.Errorf("create email token: insert: %w", err)
	}
	return nil
}

// ConsumeEmailToken validates and consumes an email token. Returns userID if valid.
// Also cleans up expired tokens.
func (db *DB) ConsumeEmailToken(ctx context.Context, tokenHash, tokenType string) (uuid.UUID, error) {
	var err error
	ctx, err = db.signInAccount(ctx, `SELECT user_id FROM email_tokens WHERE token_hash = $1 AND type = $2 AND expires_at > NOW()`, tokenHash, tokenType)
	if err != nil {
		return uuid.Nil, err
	}

	var userID uuid.UUID
	err = db.Pool.QueryRow(ctx,
		`DELETE FROM email_tokens WHERE token_hash = $1 AND type = $2 AND expires_at > NOW()
		 RETURNING user_id`,
		tokenHash, tokenType,
	).Scan(&userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, pgx.ErrNoRows
		}
		return uuid.Nil, fmt.Errorf("consume email token: %w", err)
	}

	// Best-effort cleanup of expired tokens.
	_, _ = db.Pool.Exec(dbaccount.System(ctx, dbaccount.Cleanup), `DELETE FROM email_tokens WHERE expires_at < NOW()`)

	return userID, nil
}

// --- Auth Codes ---

// CreateAuthCode stores a short-lived auth code for the auth-code exchange
// pattern. The generation is the one the account had when it signed in, see
// CreateRefreshToken.
func (db *DB) CreateAuthCode(ctx context.Context, userID uuid.UUID, generation int, codeHash, codeChallenge, redirectURI string, expiresAt time.Time) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := admitCredentialTx(ctx, tx, userID.String(), &generation); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO auth_codes (user_id, code_hash, code_challenge, redirect_uri, expires_at)
			 VALUES ($1, $2, $3, $4, $5)`,
			userID, codeHash, codeChallenge, redirectURI, expiresAt,
		); err != nil {
			return fmt.Errorf("create auth code: %w", err)
		}
		return nil
	})
}

// GetAuthCode validates an auth code without consuming it.
func (db *DB) GetAuthCode(ctx context.Context, codeHash string) (uuid.UUID, string, string, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	var (
		userID        uuid.UUID
		codeChallenge string
		redirectURI   string
	)
	err := db.Pool.QueryRow(ctx,
		`SELECT user_id, code_challenge, redirect_uri
		   FROM auth_codes
		  WHERE code_hash = $1 AND expires_at > NOW()`,
		codeHash,
	).Scan(&userID, &codeChallenge, &redirectURI)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", "", pgx.ErrNoRows
		}
		return uuid.Nil, "", "", fmt.Errorf("get auth code: %w", err)
	}
	return userID, codeChallenge, redirectURI, nil
}

// ConsumeAuthCode validates and consumes an auth code. Returns the user and the
// session generation of the account.
func (db *DB) ConsumeAuthCode(ctx context.Context, codeHash string) (uuid.UUID, int, error) {
	var err error
	ctx, err = db.signInAccount(ctx, `SELECT user_id FROM auth_codes WHERE code_hash = $1 AND expires_at > NOW()`, codeHash)
	if err != nil {
		return uuid.Nil, 0, err
	}

	var (
		userID     uuid.UUID
		generation int
	)
	err = db.Pool.QueryRow(ctx,
		`DELETE FROM auth_codes c USING users u
		  WHERE c.code_hash = $1 AND c.expires_at > NOW() AND u.id = c.user_id
		 RETURNING c.user_id, u.session_generation`,
		codeHash,
	).Scan(&userID, &generation)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, 0, pgx.ErrNoRows
		}
		return uuid.Nil, 0, fmt.Errorf("consume auth code: %w", err)
	}
	return userID, generation, nil
}

// --- Audit Log ---

// AuditLogEntry is the JSON response shape for admin audit log listings.
type AuditLogEntry struct {
	ID        int64     `json:"id"`
	UserID    *string   `json:"user_id,omitempty"`
	Username  *string   `json:"username,omitempty"`
	EventType string    `json:"event_type"`
	IPAddress *string   `json:"ip_address,omitempty"`
	UserAgent *string   `json:"user_agent,omitempty"`
	Details   any       `json:"details,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// GetAuditLog returns paginated audit log entries with optional filters.
func (db *DB) GetAuditLog(ctx context.Context, eventType, userID string,
	from, to *time.Time, limit, offset int) ([]AuditLogEntry, int, error) {

	query := `SELECT a.id, a.user_id::text, u.username, a.event_type,
                     a.ip_address::text, a.user_agent, a.details, a.created_at
              FROM auth_audit_log a
              LEFT JOIN users u ON u.id = a.user_id
              WHERE ($1 = '' OR a.event_type = $1)
                AND ($2 = '' OR a.user_id::text = $2)
                AND ($3::timestamptz IS NULL OR a.created_at >= $3)
                AND ($4::timestamptz IS NULL OR a.created_at <= $4)
              ORDER BY a.created_at DESC
              LIMIT $5 OFFSET $6`

	rows, err := db.Pool.Query(ctx, query, eventType, userID, from, to, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var entries []AuditLogEntry
	for rows.Next() {
		var e AuditLogEntry
		if err := rows.Scan(&e.ID, &e.UserID, &e.Username, &e.EventType,
			&e.IPAddress, &e.UserAgent, &e.Details, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	countQuery := `SELECT count(*) FROM auth_audit_log a
                   WHERE ($1 = '' OR a.event_type = $1)
                     AND ($2 = '' OR a.user_id::text = $2)
                     AND ($3::timestamptz IS NULL OR a.created_at >= $3)
                     AND ($4::timestamptz IS NULL OR a.created_at <= $4)`
	var total int
	db.Pool.QueryRow(ctx, countQuery, eventType, userID, from, to).Scan(&total) //nolint:errcheck

	return entries, total, nil
}

// LogAuthEvent records an auth event in the audit log. Best-effort: failures
// are logged at ERROR level (so they remain visible in centralised logs and
// can trigger alerts) but do not propagate up to the caller, preserving the
// fire-and-forget contract used throughout the codebase.
//
// For audit events where the absence of the entry is itself a compliance
// issue (e.g. GDPR purge events), use LogAuthEventStrict — it returns the
// error so callers can hard-fail instead of silently losing the audit trail.
func (db *DB) LogAuthEvent(ctx context.Context, userID, eventType, ipAddress, userAgent string, details map[string]string) {
	if err := db.LogAuthEventStrict(ctx, userID, eventType, ipAddress, userAgent, details); err != nil {
		slog.Error("auth_audit_log insert failed",
			"event_type", eventType, "user_id", userID, "error", err)
	}
}

// LogAuthEventStrict is the error-returning variant of LogAuthEvent. Use this
// for audit events where the lack of an entry is a compliance violation:
// GDPR purge lifecycle events, account deletion confirmations, admin actions
// that affect other users' data. The caller decides the error policy
// (fail-fast, retry, fallback channel, etc).
func (db *DB) LogAuthEventStrict(ctx context.Context, userID, eventType, ipAddress, userAgent string, details map[string]string) error {
	var uid *string
	if userID != "" {
		uid = &userID
	}
	var ip *string
	if ipAddress != "" {
		ip = &ipAddress
	}
	var detailsJSON []byte
	if len(details) > 0 {
		var err error
		if detailsJSON, err = json.Marshal(details); err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
	}
	if _, err := db.Pool.Exec(dbaccount.System(ctx, dbaccount.SignIn),
		`INSERT INTO auth_audit_log (user_id, event_type, ip_address, user_agent, details)
		 VALUES ($1, $2, $3::inet, $4, $5::jsonb)`,
		uid, eventType, ip, userAgent, detailsJSON); err != nil {
		return fmt.Errorf("auth_audit_log insert: %w", err)
	}
	return nil
}

// --- Cleanup ---

// CompleteBackgroundJobByType marks all non-completed jobs of a given type for
// a user as completed. Runs of the scheduler are left to the scheduler.
func (db *DB) CompleteBackgroundJobByType(ctx context.Context, jobType, userID string) {
	if _, err := db.Pool.Exec(ctx,
		`UPDATE background_jobs SET status = 'completed', completed_at = NOW()
         WHERE job_type = $1 AND user_id = $2 AND status != 'completed' AND task_key IS NULL`,
		jobType, userID); err != nil {
		slog.Warn("complete background jobs by type failed", "job_type", jobType, "user_id", userID, "error", err)
	}
}

// CleanupExpiredTokens removes old tokens per retention policy.
// CleanupExpiredTokens runs daily. Auth codes (30s TTL) and email tokens (1-24h TTL)
// are functionally dead after expiry (checked at consumption time) but accumulate
// in the DB until this cleanup runs. For a low-traffic single-user app this is acceptable.
func (db *DB) CleanupExpiredTokens(ctx context.Context) error {
	// Remove revoked refresh tokens older than 30 days.
	_, err := db.Pool.Exec(ctx,
		`DELETE FROM refresh_tokens WHERE revoked = true AND created_at < NOW() - INTERVAL '30 days'`)
	if err != nil {
		return fmt.Errorf("cleanup revoked refresh tokens: %w", err)
	}

	// Remove expired refresh tokens older than 7 days past expiry.
	_, err = db.Pool.Exec(ctx,
		`DELETE FROM refresh_tokens WHERE expires_at < NOW() - INTERVAL '7 days'`)
	if err != nil {
		return fmt.Errorf("cleanup expired refresh tokens: %w", err)
	}

	// Scrub IP addresses from refresh tokens older than 90 days.
	_, err = db.Pool.Exec(ctx,
		`UPDATE refresh_tokens SET ip_address = NULL WHERE created_at < NOW() - INTERVAL '90 days' AND ip_address IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("scrub old ip addresses: %w", err)
	}

	// Scrub IP addresses from API keys not used in the last 90 days.
	_, err = db.Pool.Exec(ctx,
		`UPDATE user_api_keys SET last_used_ip = NULL WHERE last_used_ip IS NOT NULL AND last_used_at < NOW() - INTERVAL '90 days'`)
	if err != nil {
		return fmt.Errorf("scrub api key last_used_ip: %w", err)
	}

	// Remove expired email tokens.
	_, err = db.Pool.Exec(ctx,
		`DELETE FROM email_tokens WHERE expires_at < NOW()`)
	if err != nil {
		return fmt.Errorf("cleanup expired email tokens: %w", err)
	}

	// Remove expired auth codes.
	_, err = db.Pool.Exec(ctx,
		`DELETE FROM auth_codes WHERE expires_at < NOW()`)
	if err != nil {
		return fmt.Errorf("cleanup expired auth codes: %w", err)
	}

	// GDPR: scrub registration IP after 90 days.
	_, err = db.Pool.Exec(ctx,
		`UPDATE users SET created_by_ip = NULL WHERE created_at < NOW() - INTERVAL '90 days' AND created_by_ip IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("scrub user registration IPs: %w", err)
	}

	// GDPR: IP-Adressen nach 90 Tagen scrubben, Events nach 365 Tagen löschen.
	_, err = db.Pool.Exec(ctx,
		`UPDATE auth_audit_log SET ip_address = NULL
		 WHERE created_at < NOW() - INTERVAL '90 days' AND ip_address IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("scrub audit log IPs: %w", err)
	}
	_, err = db.Pool.Exec(ctx,
		"DELETE FROM auth_audit_log WHERE created_at < NOW() - INTERVAL '365 days'")
	if err != nil {
		return fmt.Errorf("purge old audit log: %w", err)
	}

	return nil
}
