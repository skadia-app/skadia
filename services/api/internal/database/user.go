package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/crypto"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ForEachUser iterates over all users in batches, calling fn for each user ID.
// Stops early if fn returns an error or ctx is cancelled.
func (db *DB) ForEachUser(ctx context.Context, fn func(userID string) error) error {
	const batchSize = 100
	var cursor string
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rows, err := db.Pool.Query(ctx,
			"SELECT id FROM users WHERE id > $1 AND deleted_at IS NULL ORDER BY id LIMIT $2",
			cursor, batchSize)
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			cursor = id
			count++
			if err := fn(id); err != nil {
				rows.Close()
				return err
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if count < batchSize {
			break
		}
	}
	return nil
}

// ListActiveUserIDs returns the IDs of all active users.
func (db *DB) ListActiveUserIDs(ctx context.Context) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id FROM users WHERE is_active = true AND deleted_at IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("list active user ids: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan user id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list active user ids: %w", err)
	}
	return ids, nil
}

// GetUserProfile returns the physiological profile of a user.
func (db *DB) GetUserProfile(ctx context.Context, userID string) (*model.UserProfile, error) {
	var p model.UserProfile
	var birthDate *time.Time
	err := db.Pool.QueryRow(ctx,
		`SELECT birth_date, COALESCE(gender,''), height_cm, weight_kg, ftp_w, lthr_bpm,
		        max_hr_bpm, max_hr_detected_bpm, resting_hr_bpm
		 FROM users WHERE id = $1`,
		userID,
	).Scan(&birthDate, &p.Gender, &p.HeightCm, &p.WeightKg, &p.FtpW, &p.LthrBpm,
		&p.MaxHrBpm, &p.MaxHrDetectedBpm, &p.RestingHrBpm)
	if err != nil {
		return nil, fmt.Errorf("get user profile: %w", err)
	}
	if birthDate != nil {
		d := model.DateOnly{Time: *birthDate}
		p.BirthDate = &d
		// Tanaka formula: 208 - 0.7 × age (computed in Go, not stored in DB)
		age := time.Now().Year() - birthDate.Year()
		formula := int(208.0 - 0.7*float64(age))
		p.MaxHrFormulaBpm = &formula
	}
	p.EffectiveMaxHr = p.EffectiveMaxHR()
	return &p, nil
}

// UpdateUserProfile updates writable physiological profile fields.
func (db *DB) UpdateUserProfile(ctx context.Context, userID string, u *model.UserProfileUpdate) (*model.UserProfile, error) {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET
		    birth_date     = COALESCE($2, birth_date),
		    gender         = COALESCE($3, gender),
		    height_cm      = COALESCE($4, height_cm),
		    weight_kg      = COALESCE($5, weight_kg),
		    ftp_w          = COALESCE($6, ftp_w),
		    lthr_bpm       = COALESCE($7, lthr_bpm),
		    max_hr_bpm     = COALESCE($8, max_hr_bpm),
		    resting_hr_bpm = COALESCE($9, resting_hr_bpm)
		 WHERE id = $1`,
		userID, birthDateForDB(u.BirthDate), u.Gender, u.HeightCm, u.WeightKg,
		u.FtpW, u.LthrBpm, u.MaxHrBpm, u.RestingHrBpm,
	)
	if err != nil {
		return nil, fmt.Errorf("update user profile: %w", err)
	}
	return db.GetUserProfile(ctx, userID)
}

// SetUserProfileFieldsIfNull sets profile fields from FIT import only if currently NULL.
func (db *DB) SetUserProfileFieldsIfNull(ctx context.Context, userID string, imp *model.UserProfileImport) error {
	if imp == nil {
		return nil
	}
	if imp.Gender != "" {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET gender = $2 WHERE id = $1 AND (gender IS NULL OR gender = '')`, userID, imp.Gender); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set gender", "err", err)
		}
	}
	if imp.AgeYears > 0 {
		year := time.Now().Year() - imp.AgeYears
		birthDate := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET birth_date = $2 WHERE id = $1 AND birth_date IS NULL`, userID, birthDate); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set birth_date", "err", err)
		}
	}
	if imp.HeightCm > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET height_cm = $2 WHERE id = $1 AND height_cm IS NULL`, userID, imp.HeightCm); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set height_cm", "err", err)
		}
	}
	if imp.WeightKg > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET weight_kg = $2 WHERE id = $1 AND weight_kg IS NULL`, userID, imp.WeightKg); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set weight_kg", "err", err)
		}
	}
	if imp.RestingHR > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET resting_hr_bpm = $2 WHERE id = $1 AND resting_hr_bpm IS NULL`, userID, imp.RestingHR); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set resting_hr_bpm", "err", err)
		}
	}
	if imp.MaxHRDetected > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET max_hr_detected_bpm = $2 WHERE id = $1 AND (max_hr_detected_bpm IS NULL OR max_hr_detected_bpm < $2)`, userID, imp.MaxHRDetected); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set max_hr_detected_bpm", "err", err)
		}
	}
	if imp.LTHR > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET lthr_bpm = $2 WHERE id = $1 AND lthr_bpm IS NULL`, userID, imp.LTHR); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set lthr_bpm", "err", err)
		}
	}
	if imp.FTP > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET ftp_w = $2 WHERE id = $1 AND ftp_w IS NULL`, userID, imp.FTP); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set ftp_w", "err", err)
		}
	}
	if imp.MaxHR > 0 {
		if _, err := db.Pool.Exec(ctx, `UPDATE users SET max_hr_detected_bpm = $2 WHERE id = $1 AND (max_hr_detected_bpm IS NULL OR max_hr_detected_bpm < $2)`, userID, imp.MaxHR); err != nil {
			slog.Warn("SetUserProfileFieldsIfNull: failed to set max_hr_detected_bpm (MaxHR)", "err", err)
		}
	}
	return nil
}

// GetMaxHRPercentile returns the 90th percentile max heart rate from historical activity data.
func (db *DB) GetMaxHRPercentile(ctx context.Context, userID string) (int, error) {
	var maxHR int
	err := db.Pool.QueryRow(ctx,
		`SELECT COALESCE(PERCENTILE_CONT(0.9) WITHIN GROUP (ORDER BY max_heart_rate), 0)::int
		 FROM activities a WHERE a.user_id = $1 AND max_heart_rate IS NOT NULL AND max_heart_rate > 0
		   AND `+visibleActivityFilter,
		userID,
	).Scan(&maxHR)
	if err != nil {
		return 0, fmt.Errorf("get max hr percentile: %w", err)
	}
	return maxHR, nil
}

// birthDateForDB converts *model.DateOnly to *time.Time for pgx.
func birthDateForDB(d *model.DateOnly) *time.Time {
	if d == nil || d.IsZero() {
		return nil
	}
	t := d.Time
	return &t
}

// ErrEmailCollision is returned when a social login email matches an existing user.
var ErrEmailCollision = fmt.Errorf("email already registered")

// allUserColumns is the shared column list for scanning a full model.User.
const allUserColumns = `id, username, display_name, email, is_admin, is_active,
	COALESCE(locale, 'en'), COALESCE(units, 'metric'), created_at, updated_at, password_hash, email_verified, registration_source,
	password_changed_at, last_login_at, failed_login_count, login_delay_until,
	deleted_at, must_change_password, pending_email, COALESCE(timezone, ''), pending_approval`

// scanUser scans a row into a model.User using the allUserColumns column order.
func scanUser(row pgx.Row) (*model.User, error) {
	var u model.User
	err := row.Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email,
		&u.IsAdmin, &u.IsActive, &u.Locale, &u.Units, &u.CreatedAt, &u.UpdatedAt,
		&u.PasswordHash, &u.EmailVerified, &u.RegistrationSrc,
		&u.PasswordChangedAt, &u.LastLoginAt, &u.FailedLoginCount, &u.LoginDelayUntil,
		&u.DeletedAt, &u.MustChangePassword, &u.PendingEmail, &u.Timezone,
		&u.PendingApproval,
	)
	return &u, err
}

// UserCreateOption customizes a user-create transaction.
type UserCreateOption func(*userCreateOptions)

type userCreateOptions struct {
	locale string
}

// WithInitialLocale stores the given interface language on the new user.
// An empty value keeps the column default. Validation is the caller's job; the
// users_locale_supported_chk constraint rejects unsupported values.
func WithInitialLocale(locale string) UserCreateOption {
	return func(o *userCreateOptions) { o.locale = locale }
}

// applyUserCreateOptions applies opts to the freshly inserted user inside tx.
func applyUserCreateOptions(ctx context.Context, tx pgx.Tx, u *model.User, opts []UserCreateOption) error {
	var o userCreateOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.locale == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET locale = $1 WHERE id = $2`, o.locale, u.ID); err != nil {
		return fmt.Errorf("set initial locale: %w", err)
	}
	u.Locale = o.locale
	return nil
}

// UserCreateSeeder runs required per-user seed work inside a caller-owned
// user-create transaction.
type UserCreateSeeder func(ctx context.Context, tx pgx.Tx, userID string) error

func runUserCreateSeeder(ctx context.Context, tx pgx.Tx, userID string, seeder UserCreateSeeder) error {
	if seeder == nil {
		return nil
	}
	if err := seeder(ctx, tx, userID); err != nil {
		return fmt.Errorf("seed user artifacts: %w", err)
	}
	return nil
}

// GetUserByID returns a user by their ID.
func (db *DB) GetUserByID(ctx context.Context, userID string) (*model.User, error) {
	u, err := scanUser(db.Pool.QueryRow(ctx,
		`SELECT `+allUserColumns+` FROM users WHERE id = $1 AND deleted_at IS NULL`, userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, pgx.ErrNoRows
		}
		return nil, fmt.Errorf("get user by id: %w", err)
	}
	return u, nil
}

// GetUserByEmail returns a user by their email address.
func (db *DB) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	u, err := scanUser(db.Pool.QueryRow(ctx,
		`SELECT `+allUserColumns+` FROM users WHERE email = $1 AND deleted_at IS NULL`, email))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, pgx.ErrNoRows
		}
		return nil, fmt.Errorf("get user by email: %w", err)
	}
	return u, nil
}

// CreateUserWithPassword creates a new user with email/password credentials.
func (db *DB) CreateUserWithPassword(ctx context.Context, email, username, passwordHash, registrationSrc string, ipAddress net.IP, isActive bool, pendingApproval bool) (*model.User, error) {
	return db.CreateUserWithPasswordSeeded(ctx, email, username, passwordHash, registrationSrc, ipAddress, isActive, pendingApproval, nil)
}

// CreateUserWithPasswordSeeded creates a new password user and seed data in one transaction.
func (db *DB) CreateUserWithPasswordSeeded(ctx context.Context, email, username, passwordHash, registrationSrc string, ipAddress net.IP, isActive bool, pendingApproval bool, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create user with password: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (username, email, password_hash, registration_source, email_verified, is_active, pending_approval, created_by_ip)
		 VALUES ($1, $2, $3, $4, false, $5, $6, $7)
		 RETURNING `+allUserColumns,
		username, email, passwordHash, registrationSrc, isActive, pendingApproval, ipAddress))
	if err != nil {
		return nil, fmt.Errorf("create user with password: %w", err)
	}
	if err := applyUserCreateOptions(ctx, tx, u, opts); err != nil {
		return nil, err
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create user with password: commit: %w", err)
	}
	return u, nil
}

// CreateUserWithPasswordAndEmailTokenSeeded creates a password user, email token,
// and seed data in one transaction.
func (db *DB) CreateUserWithPasswordAndEmailTokenSeeded(ctx context.Context, email, username, passwordHash, registrationSrc string, ipAddress net.IP, isActive bool, pendingApproval bool, tokenHash, tokenType string, expiresAt time.Time, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create user with password and token: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (username, email, password_hash, registration_source, email_verified, is_active, pending_approval, created_by_ip)
		 VALUES ($1, $2, $3, $4, false, $5, $6, $7)
		 RETURNING `+allUserColumns,
		username, email, passwordHash, registrationSrc, isActive, pendingApproval, ipAddress))
	if err != nil {
		return nil, fmt.Errorf("create user with password and token: %w", err)
	}
	if err := applyUserCreateOptions(ctx, tx, u, opts); err != nil {
		return nil, err
	}
	if err := CreateEmailTokenTx(ctx, tx, uuid.MustParse(u.ID), tokenHash, tokenType, expiresAt); err != nil {
		return nil, err
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create user with password and token: commit: %w", err)
	}
	return u, nil
}

// CreateBootstrapAdmin creates the first admin user with an advisory lock to prevent races.
// Returns (nil, nil) if users already exist (someone was faster).
func (db *DB) CreateBootstrapAdmin(ctx context.Context, email, username, passwordHash string, ipAddress net.IP) (*model.User, error) {
	return db.CreateBootstrapAdminSeeded(ctx, email, username, passwordHash, ipAddress, nil)
}

// HasActiveUsers reports whether at least one non-deleted user exists.
func (db *DB) HasActiveUsers(ctx context.Context) (bool, error) {
	var exists bool
	if err := db.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE deleted_at IS NULL)").Scan(&exists); err != nil {
		return false, fmt.Errorf("check users: %w", err)
	}
	return exists, nil
}

// CreateBootstrapAdminSeeded creates the first admin and seed data in one transaction.
func (db *DB) CreateBootstrapAdminSeeded(ctx context.Context, email, username, passwordHash string, ipAddress net.IP, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Advisory lock prevents race conditions with parallel bootstrap requests.
	// Released automatically at COMMIT/ROLLBACK.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", LockBootstrapAdmin); err != nil {
		return nil, fmt.Errorf("advisory lock: %w", err)
	}

	// Double-check inside the lock: still no users?
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM users WHERE deleted_at IS NULL").Scan(&count); err != nil {
		return nil, fmt.Errorf("count users: %w", err)
	}
	if count > 0 {
		return nil, nil // Someone was faster — not an error
	}

	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (username, email, password_hash, registration_source,
		 email_verified, is_admin, is_active, created_by_ip)
		 VALUES ($1, $2, $3, 'email', true, true, true, $4)
		 RETURNING `+allUserColumns,
		username, email, passwordHash, ipAddress))
	if err != nil {
		return nil, fmt.Errorf("create bootstrap admin: %w", err)
	}
	if err := applyUserCreateOptions(ctx, tx, u, opts); err != nil {
		return nil, err
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return u, nil
}

// GetOrCreateUserByOAuth looks up or creates a user via OAuth provider.
// Returns (user, isNewUser, error). Returns ErrEmailCollision if the provider
// email already belongs to an existing user.
func (db *DB) GetOrCreateUserByOAuth(ctx context.Context, provider, providerID, providerEmail string, providerEmailVerified bool, username string, accessToken, refreshToken []byte, tokenExpiry *time.Time, oauthEncKey string, isActive bool, pendingApproval bool) (*model.User, bool, error) {
	return db.GetOrCreateUserByOAuthSeeded(ctx, provider, providerID, providerEmail, providerEmailVerified, username, accessToken, refreshToken, tokenExpiry, oauthEncKey, isActive, pendingApproval, nil)
}

// GetOrCreateUserByOAuthSeeded creates seed data in the same transaction as a new OAuth user.
func (db *DB) GetOrCreateUserByOAuthSeeded(ctx context.Context, provider, providerID, providerEmail string, providerEmailVerified bool, username string, accessToken, refreshToken []byte, tokenExpiry *time.Time, oauthEncKey string, isActive bool, pendingApproval bool, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, bool, error) {
	// 1. Check oauth_connections for existing link.
	var userID, staleUserID string
	err := db.Pool.QueryRow(ctx,
		`SELECT user_id FROM oauth_connections WHERE provider = $1 AND provider_id = $2`,
		provider, providerID,
	).Scan(&userID)
	if err == nil {
		// Found existing connection — load user, but only if not soft-deleted.
		u, err := scanUser(db.Pool.QueryRow(ctx,
			`SELECT `+allUserColumns+` FROM users WHERE id = $1 AND deleted_at IS NULL`, userID))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Cleanup belongs to the new-account transaction below. A
				// denied creation must leave the existing link untouched.
				staleUserID = userID
			} else {
				return nil, false, fmt.Errorf("get user by oauth: %w", err)
			}
		} else {
			return u, false, nil
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("lookup oauth connection: %w", err)
	}

	// 2. Create new user + oauth_connection in a transaction.
	// Email collision check is INSIDE the tx to prevent TOCTOU races.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("get or create user by oauth: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if staleUserID != "" {
		if _, err := tx.Exec(ctx,
			`DELETE FROM oauth_connections WHERE provider = $1 AND provider_id = $2 AND user_id = $3
			 AND EXISTS (SELECT 1 FROM users WHERE id = $3 AND deleted_at IS NOT NULL)`,
			provider, providerID, staleUserID); err != nil {
			return nil, false, fmt.Errorf("remove stale oauth connection: %w", err)
		}
	}

	// Only provider-verified email addresses become local account emails.
	var emailPtr *string
	emailVerified := providerEmail != "" && providerEmailVerified
	if emailVerified {
		emailPtr = &providerEmail

		// Check email collision inside tx to prevent TOCTOU race.
		// Ignore soft-deleted users so the email can be re-used.
		var exists bool
		err = tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM users WHERE email = $1 AND deleted_at IS NULL)`,
			providerEmail,
		).Scan(&exists)
		if err != nil {
			return nil, false, fmt.Errorf("check email collision: %w", err)
		}
		if exists {
			return nil, false, ErrEmailCollision
		}
	}

	// 3. Create the user.
	newID := uuid.New().String()
	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_active, pending_approval)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 RETURNING `+allUserColumns,
		newID, username, emailPtr, emailVerified, provider, isActive, pendingApproval))
	if err != nil {
		return nil, false, fmt.Errorf("create oauth user: %w", err)
	}
	if err := applyUserCreateOptions(ctx, tx, u, opts); err != nil {
		return nil, false, err
	}

	if err := db.CreateOAuthConnection(ctx, tx, u.ID, provider, providerID, providerEmail, "", accessToken, refreshToken, tokenExpiry, oauthEncKey); err != nil {
		return nil, false, err
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("get or create user by oauth: commit: %w", err)
	}
	return u, true, nil
}

// CreateOAuthConnection stores an OAuth provider connection for a user.
// Tokens are encrypted with AES-256-GCM before storage.
func (db *DB) CreateOAuthConnection(ctx context.Context, tx pgx.Tx, userID, provider, providerID, providerEmail, scopes string, accessToken, refreshToken []byte, tokenExpiry *time.Time, oauthEncKey string) error {
	var encAccess, encRefresh []byte

	if len(accessToken) > 0 {
		enc, err := crypto.Encrypt(string(accessToken), oauthEncKey)
		if err != nil {
			return fmt.Errorf("encrypt access token: %w", err)
		}
		encAccess = []byte(enc)
	}
	if len(refreshToken) > 0 {
		enc, err := crypto.Encrypt(string(refreshToken), oauthEncKey)
		if err != nil {
			return fmt.Errorf("encrypt refresh token: %w", err)
		}
		encRefresh = []byte(enc)
	}

	var emailPtr *string
	if providerEmail != "" {
		emailPtr = &providerEmail
	}

	_, err := tx.Exec(ctx,
		`INSERT INTO oauth_connections (user_id, provider, provider_id, provider_email, scopes, access_token, refresh_token, token_expiry)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		userID, provider, providerID, emailPtr, scopes, encAccess, encRefresh, tokenExpiry,
	)
	if err != nil {
		return fmt.Errorf("create oauth connection: %w", err)
	}
	return nil
}

// UpdateLoginSuccess records a successful login for the user.
func (db *DB) UpdateLoginSuccess(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET last_login_at = NOW(), failed_login_count = 0, login_delay_until = NULL, updated_at = NOW()
		 WHERE id = $1`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("update login success: %w", err)
	}
	return nil
}

// UpdateLoginFailure increments the failed login counter and sets a progressive delay.
// Progressive delay: 2^(n-3) seconds after 3 failures, capped at 300s (5 min).
// With per-email rate limit (5/15min), an attacker can attempt ~5 passwords per 20 minutes.
// For passwords >= 10 chars this makes brute force impractical.
func (db *DB) UpdateLoginFailure(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET
			failed_login_count = failed_login_count + 1,
			login_delay_until = CASE
				WHEN failed_login_count + 1 > 3
				THEN NOW() + (LEAST(POWER(2, failed_login_count + 1 - 3), 300) || ' seconds')::interval
				ELSE NULL
			END,
			updated_at = NOW()
		 WHERE id = $1`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("update login failure: %w", err)
	}
	return nil
}

// SetEmailVerified marks a user's email as verified.
func (db *DB) SetEmailVerified(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET email_verified = true, updated_at = NOW() WHERE id = $1`,
		userID,
	)
	if err != nil {
		return fmt.Errorf("set email verified: %w", err)
	}
	return nil
}

// UpdatePassword sets a new password hash for the user. In the same
// statement it revokes the user's existing refresh tokens and drops a
// pending email change with its tokens, so the change and its clean-up
// commit together or not at all.
func (db *DB) UpdatePassword(ctx context.Context, userID, passwordHash string) error {
	_, err := db.Pool.Exec(ctx,
		`WITH revoked AS (
			UPDATE refresh_tokens SET revoked = true WHERE user_id = $1 AND NOT revoked
		), email_change_tokens AS (
			DELETE FROM email_tokens WHERE user_id = $1 AND type = 'email_change'
		)
		UPDATE users SET password_hash = $2, password_changed_at = NOW(), updated_at = NOW(),
			pending_email = NULL
		WHERE id = $1`,
		userID, passwordHash,
	)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	return nil
}

// CheckEmailCollision returns true if a user with the given email already exists.
func (db *DB) CheckEmailCollision(ctx context.Context, email string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE email = $1 AND deleted_at IS NULL)`,
		email,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check email collision: %w", err)
	}
	return exists, nil
}

// ClearLoginDelays resets failed login count and delay for a user.
func (db *DB) ClearLoginDelays(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		"UPDATE users SET failed_login_count = 0, login_delay_until = NULL, updated_at = NOW() WHERE id = $1", userID)
	return err
}

// SetUserActive sets the is_active flag for a user.
func (db *DB) SetUserActive(ctx context.Context, userID string, active bool) error {
	if active {
		_, err := db.Pool.Exec(ctx,
			"UPDATE users SET is_active = true, pending_approval = false, updated_at = NOW() WHERE id = $1", userID)
		return err
	}
	_, err := db.Pool.Exec(ctx,
		"UPDATE users SET is_active = false, pending_approval = false, updated_at = NOW() WHERE id = $1", userID)
	return err
}

// ClearMustChangePassword resets the must_change_password flag after a successful password change.
func (db *DB) ClearMustChangePassword(ctx context.Context, userID string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET must_change_password = false WHERE id = $1`, userID)
	return err
}

// ErrEmailChangeConflict reports that the pending address of an email change
// is now used by another account.
var ErrEmailChangeConflict = errors.New("pending email is used by another account")

// ConfirmEmailChange consumes an email_change token, applies the user's
// pending email and revokes the user's refresh tokens in one statement. The
// token stays valid when the statement fails, so the link can be retried.
//
// It returns pgx.ErrNoRows for an unknown or expired token, and changed =
// false when the token was valid but no pending email was left to apply.
func (db *DB) ConfirmEmailChange(ctx context.Context, tokenHash string) (userID uuid.UUID, oldEmail, newEmail string, changed bool, err error) {
	var oldPtr, newPtr *string
	err = db.Pool.QueryRow(ctx,
		`WITH consumed AS (
			DELETE FROM email_tokens
			WHERE token_hash = $1 AND type = 'email_change' AND expires_at > NOW()
			RETURNING user_id
		 ),
		 old AS (SELECT u.id, u.email FROM users u WHERE u.id IN (SELECT user_id FROM consumed)),
		 changed AS (
			UPDATE users SET email = pending_email, pending_email = NULL, email_verified = true
			WHERE id IN (SELECT user_id FROM consumed) AND pending_email IS NOT NULL
			RETURNING id, email
		 ),
		 -- Revoke the sessions in the same statement as the change.
		 revoked AS (
			UPDATE refresh_tokens SET revoked = true
			WHERE user_id IN (SELECT id FROM changed) AND NOT revoked
		 )
		 SELECT c.user_id, o.email, ch.email
		 FROM consumed c
		 LEFT JOIN old o ON o.id = c.user_id
		 LEFT JOIN changed ch ON ch.id = c.user_id`,
		tokenHash).Scan(&userID, &oldPtr, &newPtr)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", "", false, pgx.ErrNoRows
	}
	if isUniqueViolation(err, "") {
		return uuid.Nil, "", "", false, ErrEmailChangeConflict
	}
	if err != nil {
		return uuid.Nil, "", "", false, fmt.Errorf("confirm email change: %w", err)
	}

	// Best-effort cleanup of expired tokens.
	_, _ = db.Pool.Exec(ctx, `DELETE FROM email_tokens WHERE expires_at < NOW()`)

	if newPtr == nil {
		return userID, "", "", false, nil
	}
	if oldPtr != nil {
		oldEmail = *oldPtr
	}
	return userID, oldEmail, *newPtr, true, nil
}

// CreateUserWithoutPassword creates a new user without a password (for admin invite flow).
// The user must set a password via the reset-password token flow.
// Admin-invite path: pending_approval intentionally left DEFAULT=false.
// The invite e-mail and reset-token serve as the approval mechanism.
func (db *DB) CreateUserWithoutPassword(ctx context.Context, email, username, registrationSrc string, ipAddress net.IP, isActive bool) (*model.User, error) {
	u, err := scanUser(db.Pool.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source, created_by_ip,
			is_active, email_verified, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, false, NOW(), NOW())
		 RETURNING `+allUserColumns,
		username, email, registrationSrc, ipAddress, isActive))
	if err != nil {
		return nil, fmt.Errorf("create user without password: %w", err)
	}
	return u, nil
}

// CreateAdminPasswordUserSeeded creates an admin-provisioned password account
// with required account flags and seed data in one transaction.
func (db *DB) CreateAdminPasswordUserSeeded(ctx context.Context, email, username, passwordHash string, ipAddress net.IP, seeder UserCreateSeeder) (*model.User, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create admin password user: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (
			username, email, password_hash, registration_source,
			email_verified, is_active, pending_approval, must_change_password, created_by_ip
		)
		 VALUES ($1, $2, $3, 'admin', true, true, false, true, $4)
		 RETURNING `+allUserColumns,
		username, email, passwordHash, ipAddress))
	if err != nil {
		return nil, fmt.Errorf("create admin password user: %w", err)
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create admin password user: commit: %w", err)
	}
	return u, nil
}

// CreateInvitedUserSeeded creates an admin-invited account, reset token, and
// seed data in one transaction.
func (db *DB) CreateInvitedUserSeeded(ctx context.Context, email, username, registrationSrc string, ipAddress net.IP, isActive bool, tokenHash string, expiresAt time.Time, seeder UserCreateSeeder) (*model.User, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("create invited user: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (username, email, registration_source, created_by_ip,
			is_active, email_verified, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, true, NOW(), NOW())
		 RETURNING `+allUserColumns,
		username, email, registrationSrc, ipAddress, isActive))
	if err != nil {
		return nil, fmt.Errorf("create invited user: %w", err)
	}
	if err := CreateEmailTokenTx(ctx, tx, uuid.MustParse(u.ID), tokenHash, "reset", expiresAt); err != nil {
		return nil, err
	}
	if err := runUserCreateSeeder(ctx, tx, u.ID, seeder); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("create invited user: commit: %w", err)
	}
	return u, nil
}

// CheckUsernameCollision returns true if a user with the given username already
// exists, excluding the user identified by excludeUserID.
func (db *DB) CheckUsernameCollision(ctx context.Context, username, excludeUserID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE username = $1 AND id != $2 AND deleted_at IS NULL)`,
		username, excludeUserID).Scan(&exists)
	return exists, err
}

// UpdateAccountInfo updates the username and/or display_name for a user.
// Nil pointers leave the corresponding field unchanged (COALESCE semantics).
func (db *DB) UpdateAccountInfo(ctx context.Context, userID string, username, displayName *string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET
			username     = COALESCE($1, username),
			display_name = COALESCE($2, display_name),
			updated_at   = NOW()
		 WHERE id = $3 AND deleted_at IS NULL`,
		username, displayName, userID)
	return err
}

// UpdateUserPreferences updates locale and unit preferences for a user.
// Nil pointers leave the corresponding field unchanged.
func (db *DB) UpdateUserPreferences(ctx context.Context, userID string, locale, units *string) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET
			locale     = COALESCE($1, locale),
			units      = COALESCE($2, units),
			updated_at = NOW()
		 WHERE id = $3 AND deleted_at IS NULL`,
		locale, units, userID)
	return err
}

// GetUserHotfolderEnabled returns the user's hotfolder_enabled preference.
func (db *DB) GetUserHotfolderEnabled(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := db.Pool.QueryRow(ctx,
		`SELECT hotfolder_enabled FROM users WHERE id = $1`,
		userID,
	).Scan(&enabled)
	return enabled, err
}

const hotfolderEligible = "hotfolder_enabled = true AND is_active = true AND deleted_at IS NULL"

// HotfolderEligible checks current eligibility without changing the saved preference.
func (db *DB) HotfolderEligible(ctx context.Context, userID string) (bool, error) {
	var eligible bool
	err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND `+hotfolderEligible+`)`, userID).Scan(&eligible)
	return eligible, err
}

// GetUsersWithHotfolderEnabled lists only accounts eligible for a watcher.
func (db *DB) GetUsersWithHotfolderEnabled(ctx context.Context) ([]string, error) {
	rows, err := db.Pool.Query(ctx,
		`SELECT id FROM users WHERE `+hotfolderEligible)
	if err != nil {
		return nil, fmt.Errorf("get users with hotfolder enabled: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan user id: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// UpdateUserHotfolderEnabled persists the hotfolder_enabled toggle for a user.
func (db *DB) UpdateUserHotfolderEnabled(ctx context.Context, userID string, enabled bool) error {
	_, err := db.Pool.Exec(ctx,
		`UPDATE users SET hotfolder_enabled = $2 WHERE id = $1`,
		userID, enabled,
	)
	if err != nil {
		return fmt.Errorf("update hotfolder enabled: %w", err)
	}
	return nil
}
