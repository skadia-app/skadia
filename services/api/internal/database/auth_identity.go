package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// signInAccount resolves the account attached to a presented credential before
// continuing under that account. The caller still consumes or updates the
// credential atomically with its original conditions.
func (db *DB) signInAccount(ctx context.Context, query string, args ...any) (context.Context, error) {
	if !db.Accounts.Enabled() {
		return ctx, nil
	}
	var userID string
	if err := db.Pool.QueryRow(dbaccount.System(ctx, dbaccount.SignIn), query, args...).Scan(&userID); err != nil {
		return nil, err
	}
	return dbaccount.As(ctx, userID), nil
}

// GetSignInUserByEmail reads only the fields needed to validate a password
// sign-in. General profile readers do not establish an account from an email.
func (db *DB) GetSignInUserByEmail(ctx context.Context, email string) (*model.User, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	user, err := scanSignInUser(db.Pool.QueryRow(ctx,
		`SELECT `+signInUserColumns+` FROM users WHERE email = $1 AND deleted_at IS NULL`, email))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgx.ErrNoRows
	}
	if err != nil {
		return nil, fmt.Errorf("get sign-in user: %w", err)
	}
	return user, nil
}

const signInUserColumns = `id, username, display_name, email, is_active, is_admin,
    deleted_at, password_hash, email_verified, pending_email, failed_login_count,
    login_delay_until, password_changed_at, must_change_password, pending_approval,
    registration_source, COALESCE(locale, 'en'), session_generation`

func scanSignInUser(row pgx.Row) (*model.User, error) {
	var user model.User
	err := row.Scan(&user.ID, &user.Username, &user.DisplayName, &user.Email,
		&user.IsActive, &user.IsAdmin, &user.DeletedAt, &user.PasswordHash,
		&user.EmailVerified, &user.PendingEmail, &user.FailedLoginCount,
		&user.LoginDelayUntil, &user.PasswordChangedAt, &user.MustChangePassword,
		&user.PendingApproval, &user.RegistrationSrc, &user.Locale,
		&user.SessionGeneration)
	return &user, err
}
