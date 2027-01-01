package database

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/dbutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ListActiveUserIDs returns the IDs of all active users.
func (db *DB) ListActiveUserIDs(ctx context.Context) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id FROM public.skadia_accounts WHERE is_active = true AND deleted_at IS NULL`)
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
	return getUserProfile(ctx, db.Pool, userID)
}

func getUserProfile(ctx context.Context, q dbQueryer, userID string) (*model.UserProfile, error) {
	var p model.UserProfile
	var birthDate *time.Time
	err := q.QueryRow(ctx,
		// Older account imports stored male and female as words.
		`SELECT birth_date, CASE gender WHEN 'male' THEN 'M' WHEN 'female' THEN 'F' ELSE COALESCE(gender,'') END, height_cm, weight_kg, ftp_w, lthr_bpm,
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
		formula := maxHRFormulaForBirthYear(birthDate.Year())
		p.MaxHrFormulaBpm = &formula
	}
	p.EffectiveMaxHr = p.EffectiveMaxHR()
	return &p, nil
}

// maxHRFormulaForBirthYear estimates max HR from the local calendar year.
// Tanaka formula: 208 - 0.7 × age. Keep whole-year age and truncation
// identical in both profile readers.
func maxHRFormulaForBirthYear(birthYear int) int {
	age := time.Now().Year() - birthYear
	return int(208.0 - 0.7*float64(age))
}

// UpdateUserProfile updates writable physiological profile fields.
func (db *DB) UpdateUserProfile(ctx context.Context, userID string, u *model.UserProfileUpdate) (*model.UserProfile, error) {
	return db.editProfile(ctx, userID, func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `UPDATE users SET
            birth_date     = CASE WHEN $10 THEN $2 ELSE birth_date END,
            gender         = COALESCE($3, gender),
            height_cm      = COALESCE($4, height_cm),
            weight_kg      = COALESCE($5, weight_kg),
            ftp_w          = CASE WHEN $11 THEN $6 ELSE ftp_w END,
            lthr_bpm       = CASE WHEN $12 THEN $7 ELSE lthr_bpm END,
            max_hr_bpm     = CASE WHEN $13 THEN $8 ELSE max_hr_bpm END,
            resting_hr_bpm = CASE WHEN $14 THEN $9 ELSE resting_hr_bpm END
        WHERE id = $1`, userID, birthDateForDB(u.BirthDate.Value), u.Gender, u.HeightCm, u.WeightKg,
			u.FtpW.Value, u.LthrBpm.Value, u.MaxHrBpm.Value, u.RestingHrBpm.Value,
			u.BirthDate.Set, u.FtpW.Set, u.LthrBpm.Set, u.MaxHrBpm.Set, u.RestingHrBpm.Set)
		return false, err
	})
}

// RaiseDetectedMaxHR keeps the highest estimate from the user's own activities.
func (db *DB) RaiseDetectedMaxHR(ctx context.Context, userID string, bpm int) (bool, error) {
	var updated bool
	_, err := db.editProfile(ctx, userID, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `UPDATE users SET max_hr_detected_bpm = $2
			WHERE id = $1 AND (max_hr_detected_bpm IS NULL OR max_hr_detected_bpm < $2)`, userID, bpm)
		updated = tag.RowsAffected() > 0
		return false, err
	})
	return updated && err == nil, err
}

// SetUserProfileFieldsIfNull keeps independent fields usable even when an
// export contains an invalid value. Each write checks the current row.
func (db *DB) SetUserProfileFieldsIfNull(ctx context.Context, userID string, imp *model.UserProfileImport) error {
	if imp == nil {
		return nil
	}
	err := db.fillMissingProfile(ctx, userID, imp)
	// An import cannot resubmit a recording after it is accepted. Retry
	// once after a scheduling rollback, still filling only empty fields.
	if errors.Is(err, errLoadQueue) && ctx.Err() == nil {
		return db.fillMissingProfile(ctx, userID, imp)
	}
	return err
}

func (db *DB) fillMissingProfile(ctx context.Context, userID string, imp *model.UserProfileImport) error {
	var writeErr error
	_, err := db.editProfile(ctx, userID, func(tx pgx.Tx) (bool, error) {
		var fatal error
		write := func(query string, values ...any) {
			if fatal != nil {
				return
			}
			var stepErr error
			stepErr, fatal = RunOptionalStep(ctx, tx, func(sp pgx.Tx) error {
				_, err := sp.Exec(ctx, query, append([]any{userID}, values...)...)
				return err
			})
			writeErr = errors.Join(writeErr, stepErr)
		}
		fillProfileFields(imp, write)
		if fatal != nil || imp.RunningFTP <= 0 {
			return false, fatal
		}
		return editZoneThresholds(ctx, tx, userID, model.FITSportRunning, func([]model.TrainingZone) error {
			// Preserve the source and all other thresholds on an existing row.
			write(`INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, functional_threshold_power, source_type)
            VALUES ($1, $2, 0, $3, $4, 'activity_fit')
            ON CONFLICT (user_id, sport, sub_sport, zone_type) DO UPDATE SET
                functional_threshold_power = EXCLUDED.functional_threshold_power
            WHERE training_zones.functional_threshold_power IS NULL`,
				model.FITSportRunning, model.ZoneTypeProfile, imp.RunningFTP)
			return fatal
		})
	})
	return errors.Join(writeErr, err)
}

func fillProfileFields(imp *model.UserProfileImport, write func(string, ...any)) {
	if imp.Gender != "" {
		write(`UPDATE users SET gender = $2 WHERE id = $1 AND (gender IS NULL OR gender = '')`, imp.Gender)
	}
	if !imp.BirthDate.IsZero() {
		write(`UPDATE users SET birth_date = $2 WHERE id = $1 AND birth_date IS NULL`, imp.BirthDate)
	}
	if imp.HeightCm > 0 {
		write(`UPDATE users SET height_cm = $2 WHERE id = $1 AND height_cm IS NULL`, imp.HeightCm)
	}
	if imp.WeightKg > 0 {
		write(`UPDATE users SET weight_kg = $2 WHERE id = $1 AND weight_kg IS NULL`, imp.WeightKg)
	}
	if imp.RestingHR > 0 {
		write(`UPDATE users SET resting_hr_bpm = $2 WHERE id = $1 AND resting_hr_bpm IS NULL`, imp.RestingHR)
	}
	if imp.MaxHR > 0 {
		write(`UPDATE users SET max_hr_detected_bpm = $2
			WHERE id = $1 AND max_hr_bpm IS NULL AND max_hr_detected_bpm IS NULL`, imp.MaxHR)
	}
	if imp.LTHR > 0 {
		write(`UPDATE users SET lthr_bpm = $2 WHERE id = $1 AND lthr_bpm IS NULL`, imp.LTHR)
	}
	if imp.FTP > 0 {
		write(`UPDATE users SET ftp_w = $2 WHERE id = $1 AND ftp_w IS NULL`, imp.FTP)
	}
}

// ReplaceProfileFTP replaces the FTP of the profile if it still is old. An
// entry the user changed in the meantime stays.
func (db *DB) ReplaceProfileFTP(ctx context.Context, userID string, old, ftp int) error {
	_, err := db.editProfile(ctx, userID, func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `UPDATE users SET ftp_w = $3 WHERE id = $1 AND ftp_w = $2`, userID, old, ftp)
		return false, err
	})
	return err
}

// GetMaxHRPercentile returns the 90th percentile of the maximum heart rates of
// the activities that count in records, legs instead of their multisport activity.
func (db *DB) GetMaxHRPercentile(ctx context.Context, userID string) (int, error) {
	var maxHR int
	err := db.Pool.QueryRow(ctx,
		`SELECT COALESCE(PERCENTILE_CONT(0.9) WITHIN GROUP (ORDER BY max_heart_rate), 0)::int
		 FROM activities a WHERE a.user_id = $1 AND max_heart_rate IS NOT NULL AND max_heart_rate > 0
		   AND `+CountedUnitSQL(CountingRecords),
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
	COALESCE(locale, 'en'), COALESCE(units, 'metric'), currency, created_at, updated_at, password_hash, email_verified, registration_source,
	password_changed_at, last_login_at, failed_login_count, login_delay_until,
	deleted_at, must_change_password, pending_email, COALESCE(timezone, ''), pending_approval,
	session_generation`

// scanUser scans a row into a model.User using the allUserColumns column order.
func scanUser(row pgx.Row) (*model.User, error) {
	var u model.User
	err := row.Scan(
		&u.ID, &u.Username, &u.DisplayName, &u.Email,
		&u.IsAdmin, &u.IsActive, &u.Locale, &u.Units, &u.Currency, &u.CreatedAt, &u.UpdatedAt,
		&u.PasswordHash, &u.EmailVerified, &u.RegistrationSrc,
		&u.PasswordChangedAt, &u.LastLoginAt, &u.FailedLoginCount, &u.LoginDelayUntil,
		&u.DeletedAt, &u.MustChangePassword, &u.PendingEmail, &u.Timezone,
		&u.PendingApproval, &u.SessionGeneration,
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
	return db.createPasswordUser(ctx, email, username, passwordHash, registrationSrc, ipAddress, isActive, pendingApproval,
		userInitialization{opts: opts, seeder: seeder})
}

// CreateUserWithPasswordAndEmailTokenSeeded creates a password user, email token,
// and seed data in one transaction.
func (db *DB) CreateUserWithPasswordAndEmailTokenSeeded(ctx context.Context, email, username, passwordHash, registrationSrc string, ipAddress net.IP, isActive bool, pendingApproval bool, tokenHash, tokenType string, expiresAt time.Time, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, error) {
	return db.createPasswordUser(ctx, email, username, passwordHash, registrationSrc, ipAddress, isActive, pendingApproval,
		userInitialization{
			opts: opts, seeder: seeder,
			attach: initialEmailToken(tokenHash, tokenType, expiresAt),
		})
}

func initialEmailToken(hash, kind string, expiresAt time.Time) func(context.Context, pgx.Tx, string) error {
	return func(ctx context.Context, tx pgx.Tx, id string) error {
		return CreateEmailTokenTx(ctx, tx, uuid.MustParse(id), hash, kind, expiresAt)
	}
}

func (db *DB) createPasswordUser(ctx context.Context, email, username, passwordHash, registrationSrc string, ipAddress net.IP, isActive, pendingApproval bool, init userInitialization) (*model.User, error) {
	return db.createSeededUser(ctx, "create user with password",
		`INSERT INTO users (username, email, password_hash, registration_source, email_verified, is_active, pending_approval, created_by_ip)
		 VALUES ($1, $2, $3, $4, false, $5, $6, $7)`,
		[]any{username, email, passwordHash, registrationSrc, isActive, pendingApproval, ipAddress}, init)
}

func (db *DB) createSeededUser(ctx context.Context, operation, insert string, args []any, init userInitialization) (*model.User, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: begin tx: %w", operation, err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	u, err := db.insertAndLoadUser(ctx, tx, insert, args, init)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("%s: commit: %w", operation, err)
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
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	var exists bool
	if err := db.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE deleted_at IS NULL)").Scan(&exists); err != nil {
		return false, fmt.Errorf("check users: %w", err)
	}
	return exists, nil
}

// Attach the initial credential before seeding, so failures retain their own context.
type userInitialization struct {
	opts   []UserCreateOption
	attach func(context.Context, pgx.Tx, string) error
	seeder UserCreateSeeder
}

// insertAndLoadUser keeps creation, profile loading and initial data in
// one transaction. Only the new account reads its full profile.
func (db *DB) insertAndLoadUser(ctx context.Context, tx pgx.Tx, insert string, args []any, init userInitialization) (*model.User, error) {
	var id string
	if err := tx.QueryRow(ctx, insert+" RETURNING id", args...).Scan(&id); err != nil {
		return nil, err
	}
	var u *model.User
	err := db.Accounts.InAccount(ctx, tx, id, func(own context.Context) error {
		var err error
		u, err = scanUser(tx.QueryRow(own, "SELECT "+allUserColumns+" FROM users WHERE id=$1", id))
		if err != nil {
			return err
		}
		if err = applyUserCreateOptions(own, tx, u, init.opts); err != nil {
			return err
		}
		if init.attach != nil {
			if err := init.attach(own, tx, id); err != nil {
				return err
			}
		}
		return runUserCreateSeeder(own, tx, id, init.seeder)
	})
	if err != nil {
		return nil, err
	}
	return u, nil
}

// CreateBootstrapAdminSeeded creates the first admin and seed data in one transaction.
func (db *DB) CreateBootstrapAdminSeeded(ctx context.Context, email, username, passwordHash string, ipAddress net.IP, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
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

	u, err := db.insertAndLoadUser(ctx, tx,
		`INSERT INTO users (username, email, password_hash, registration_source,
 email_verified, is_admin, is_active, created_by_ip)
 VALUES ($1, $2, $3, 'email', true, true, true, $4)`,
		[]any{username, email, passwordHash, ipAddress}, userInitialization{opts: opts, seeder: seeder})
	if err != nil {
		return nil, fmt.Errorf("create bootstrap admin: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return u, nil
}

// GetOrCreateUserByOAuthSeeded looks up or creates a user via OAuth provider and
// creates seed data in the same transaction as a new user.
// Returns (user, isNewUser, error). Returns ErrEmailCollision if the provider
// email already belongs to an existing user.
func (db *DB) GetOrCreateUserByOAuthSeeded(ctx context.Context, provider, providerID, providerEmail string, providerEmailVerified bool, username string, isActive bool, pendingApproval bool, seeder UserCreateSeeder, opts ...UserCreateOption) (*model.User, bool, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)

	// 1. Check oauth_connections for existing link.
	var userID, staleUserID string
	err := db.Pool.QueryRow(ctx,
		`SELECT user_id FROM oauth_connections WHERE provider = $1 AND provider_id = $2`,
		provider, providerID,
	).Scan(&userID)
	if err == nil {
		// Found existing connection — load user, but only if not soft-deleted.
		u, err := db.GetUserByID(dbaccount.As(ctx, userID), userID)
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
		err := db.Accounts.InAccount(ctx, tx, staleUserID, func(own context.Context) error {
			_, err := tx.Exec(own,
				`DELETE FROM oauth_connections WHERE provider = $1 AND provider_id = $2 AND user_id = $3
				 AND EXISTS (SELECT 1 FROM users WHERE id = $3 AND deleted_at IS NOT NULL)`,
				provider, providerID, staleUserID)
			return err
		})
		if err != nil {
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

	// 3. Create the account, then add its connection and initial data as that account.
	newID := uuid.New().String()
	u, err := db.insertAndLoadUser(ctx, tx,
		`INSERT INTO users (id, username, email, email_verified, registration_source, is_active, pending_approval)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		[]any{newID, username, emailPtr, emailVerified, provider, isActive, pendingApproval},
		userInitialization{
			opts: opts, seeder: seeder,
			attach: func(own context.Context, tx pgx.Tx, userID string) error {
				return db.CreateOAuthConnection(own, tx, userID, provider, providerID, providerEmail, "")
			},
		})
	if err != nil {
		return nil, false, fmt.Errorf("create oauth user: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("get or create user by oauth: commit: %w", err)
	}
	return u, true, nil
}

// CreateOAuthConnection stores an OAuth provider connection for a user.
// The provider's tokens are not stored: they are only needed during the login.
func (db *DB) CreateOAuthConnection(ctx context.Context, tx pgx.Tx, userID, provider, providerID, providerEmail, scopes string) error {
	var emailPtr *string
	if providerEmail != "" {
		emailPtr = &providerEmail
	}

	_, err := tx.Exec(ctx,
		`INSERT INTO oauth_connections (user_id, provider, provider_id, provider_email, scopes)
		 VALUES ($1, $2, $3, $4, $5)`,
		userID, provider, providerID, emailPtr, scopes,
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

// PasswordChange describes a new password of an account.
type PasswordChange struct {
	UserID, Hash string
	// MustChange makes the user replace the password at the next sign-in.
	MustChange bool
	// Session is the generation of the session that asks for the change; nil if
	// no session does. Only a current session can change the password.
	Session *int
}

// UpdatePassword changes a password in a transaction of its own, see UpdatePasswordTx.
func (db *DB) UpdatePassword(ctx context.Context, change PasswordChange) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		return db.UpdatePasswordTx(ctx, tx, change)
	})
}

// UpdatePasswordTx sets a new password with tx. With it, it ends all sessions
// and drops a pending email change with its tokens. It returns ErrSessionsEnded
// if the asking session was ended.
func (db *DB) UpdatePasswordTx(ctx context.Context, tx pgx.Tx, change PasswordChange) error {
	tag, err := tx.Exec(ctx, `
		UPDATE users SET password_hash = $2, password_changed_at = NOW(), updated_at = NOW(),
			pending_email = NULL, must_change_password = $3
		WHERE id = $1 AND ($4::int IS NULL OR session_generation = $4)`,
		change.UserID, change.Hash, change.MustChange, change.Session)
	if err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	if change.Session != nil && tag.RowsAffected() == 0 {
		return ErrSessionsEnded
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM email_tokens WHERE user_id = $1 AND type = 'email_change'`, change.UserID); err != nil {
		return fmt.Errorf("update password: drop email change: %w", err)
	}
	return db.EndSessionsTx(ctx, tx, change.UserID)
}

// SetPendingEmail stores the address an account wants to change to until its
// owner confirms it. Only a current session can set it: with another
// generation it returns ErrSessionsEnded. session is nil if no session asks for the change.
func (db *DB) SetPendingEmail(ctx context.Context, userID, email string, session *int) error {
	tag, err := db.Pool.Exec(ctx,
		`UPDATE users SET pending_email = $2 WHERE id = $1 AND ($3::int IS NULL OR session_generation = $3)`,
		userID, email, session)
	if err != nil {
		return fmt.Errorf("set pending email: %w", err)
	}
	if session != nil && tag.RowsAffected() == 0 {
		return ErrSessionsEnded
	}
	return nil
}

// CheckEmailCollision returns true if a user with the given email already exists.
func (db *DB) CheckEmailCollision(ctx context.Context, email string) (bool, error) {
	ctx = dbaccount.System(ctx, dbaccount.SignIn)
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

// SetUserActive sets the is_active flag for a user and ends all sessions.
func (db *DB) SetUserActive(ctx context.Context, userID string, active bool) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			"UPDATE users SET is_active = $2, pending_approval = false, updated_at = NOW() WHERE id = $1", userID, active); err != nil {
			return fmt.Errorf("set user active: %w", err)
		}
		return db.EndSessionsTx(ctx, tx, userID)
	})
}

// ErrEmailChangeConflict reports that the pending address of an email change
// is now used by another account.
var ErrEmailChangeConflict = errors.New("pending email is used by another account")

// ConfirmEmailChange consumes an email_change token, applies the user's
// pending email and ends the user's sessions in one transaction. The token
// stays valid when that fails, so the link can be retried.
//
// It returns pgx.ErrNoRows for an unknown or expired token, and changed =
// false when the token was valid but no pending email was left to apply.
func (db *DB) ConfirmEmailChange(ctx context.Context, tokenHash string) (userID uuid.UUID, changed bool, err error) {
	const token = `token_hash = $1 AND type = 'email_change' AND expires_at > NOW()`
	ctx, err = db.signInAccount(ctx, `SELECT user_id FROM email_tokens WHERE `+token, tokenHash)
	if err != nil {
		return uuid.Nil, false, err
	}

	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		// A password change drops the token, so the account comes first here too.
		// The address is unique, and changing it needs the full lock of the row.
		if err := tx.QueryRow(ctx, `
			SELECT id FROM users WHERE id = (SELECT user_id FROM email_tokens WHERE `+token+`)
			FOR UPDATE`, tokenHash).Scan(&userID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx,
			`DELETE FROM email_tokens WHERE `+token+` RETURNING user_id`, tokenHash).Scan(&userID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE users SET email = pending_email, pending_email = NULL, email_verified = true
			WHERE id = $1 AND pending_email IS NOT NULL`, userID)
		if err != nil {
			return err
		}
		if changed = tag.RowsAffected() > 0; !changed {
			return nil
		}
		return db.EndSessionsTx(ctx, tx, userID.String())
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, pgx.ErrNoRows
	}
	if isUniqueViolation(err, "") {
		return uuid.Nil, false, ErrEmailChangeConflict
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("confirm email change: %w", err)
	}

	// Best-effort cleanup of expired tokens.
	_, _ = db.Pool.Exec(dbaccount.System(ctx, dbaccount.Cleanup), `DELETE FROM email_tokens WHERE expires_at < NOW()`)

	return userID, changed, nil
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
	return db.createSeededUser(ctx, "create admin password user",
		`INSERT INTO users (
			username, email, password_hash, registration_source,
			email_verified, is_active, pending_approval, must_change_password, created_by_ip
		)
		 VALUES ($1, $2, $3, 'admin', true, true, false, true, $4)`,
		[]any{username, email, passwordHash, ipAddress}, userInitialization{seeder: seeder})
}

// CreateInvitedUserSeeded creates an admin-invited account, reset token, and
// seed data in one transaction.
func (db *DB) CreateInvitedUserSeeded(ctx context.Context, email, username, registrationSrc string, ipAddress net.IP, isActive bool, tokenHash string, expiresAt time.Time, seeder UserCreateSeeder) (*model.User, error) {
	return db.createSeededUser(ctx, "create invited user",
		`INSERT INTO users (username, email, registration_source, created_by_ip,
			is_active, email_verified, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, true, NOW(), NOW())`,
		[]any{username, email, registrationSrc, ipAddress, isActive}, userInitialization{seeder: seeder, attach: initialEmailToken(tokenHash, "reset", expiresAt)})
}

// CheckUsernameCollision returns true if a user with the given username already
// exists, excluding the user identified by excludeUserID.
func (db *DB) CheckUsernameCollision(ctx context.Context, username, excludeUserID string) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM public.skadia_accounts WHERE username = $1 AND id != $2 AND deleted_at IS NULL)`,
		username, excludeUserID).Scan(&exists)
	return exists, err
}

// AccountUpdate holds the account fields PATCH /me can change; nil keeps the
// stored value.
type AccountUpdate struct {
	Username, DisplayName, Locale, Units, Timezone *string
	// Currency is the default currency; an empty string removes it.
	Currency *string
}

// accountZoneLockTimeout limits each wait for a lock while a zone change holds
// locks of its own. It is far below the server's deadlock_timeout (one second
// by default), so the change steps back before a deadlock is reported.
const accountZoneLockTimeout = "100ms"

// UpdateAccount stores the changes in one transaction. When the time zone
// changes, the activities whose training load now counts for another day are
// queued in the same transaction (enqueueAccountZoneChangeTx). It returns
// ErrUnknownTimeZone for an unknown zone. A new currency also applies to
// equipment without any recorded amount; its prices would otherwise be in one
// the user never chose.
//
// A zone change needs the user's row and queue rows of many activities. No
// fixed order suits every other writer: a delete queues dependent activities
// before it updates the user's row in the trigger invalidate_fusion_cache, a
// changed recording window does it the other way round. So the change waits
// only accountZoneLockTimeout for a lock, then releases all it holds and starts
// again, until ctx ends.
func (db *DB) UpdateAccount(ctx context.Context, userID string, in AccountUpdate) error {
	for {
		var moved int64
		err := db.WithUserTx(ctx, userID, func(tx pgx.Tx) (err error) {
			moved, err = updateAccountTx(ctx, tx, userID, in)
			return err
		})
		if in.Timezone != nil && isLockTimeoutError(err) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return fmt.Errorf("update account: %w", err)
		}
		if moved > 0 {
			db.StartQueuedRecompute(ctx, userID)
		}
		return nil
	}
}

// updateAccountTx returns the number of activities it queued.
func updateAccountTx(ctx context.Context, tx pgx.Tx, userID string, in AccountUpdate) (int64, error) {
	if in.Timezone != nil {
		if err := CheckTimeZone(ctx, tx, *in.Timezone); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+accountZoneLockTimeout+`'`); err != nil {
			return 0, err
		}
	}
	newCurrency := in.Currency != nil && *in.Currency != ""
	if newCurrency {
		// The equipment refuses changes while a workshop change runs. Wait for
		// its end instead of failing, and before the user's row is locked: the
		// workshop change may need it.
		if err := shareWorkshop(ctx, tx, userID); err != nil {
			return 0, err
		}
	}
	var previous, current string
	// Lock the row so concurrent updates see the latest zone.
	if err := tx.QueryRow(ctx, `
		SELECT timezone FROM users WHERE id = $1 AND deleted_at IS NULL FOR NO KEY UPDATE`,
		userID).Scan(&previous); err != nil {
		return 0, err
	}
	// An UPDATE that names the unique username takes the full row lock and
	// waits for every open insert that references the user, so it runs only
	// for a new name.
	if in.Username != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE users SET username = $2 WHERE id = $1 AND username IS DISTINCT FROM $2`,
			userID, *in.Username); err != nil {
			return 0, err
		}
	}
	if err := tx.QueryRow(ctx, `
		UPDATE users SET
			display_name = COALESCE($2, display_name),
			locale       = COALESCE($3, locale),
			units        = COALESCE($4, units),
			timezone     = COALESCE($5, timezone),
			currency     = CASE WHEN $6::text IS NULL THEN currency ELSE NULLIF($6, '') END,
			updated_at   = NOW()
		WHERE id = $1
		RETURNING timezone`,
		userID, in.DisplayName, in.Locale, in.Units, in.Timezone, in.Currency).Scan(&current); err != nil {
		return 0, err
	}
	if newCurrency {
		if _, err := tx.Exec(ctx, `
			UPDATE gear g SET currency = $2
			WHERE g.user_id = $1 AND g.currency IS DISTINCT FROM $2 AND g.purchase_price IS NULL
			  AND NOT `+workshopActiveSQL("$1")+`
			  AND NOT EXISTS (SELECT FROM gear_components c WHERE c.gear_id = g.id AND c.purchase_price IS NOT NULL)
			  AND NOT EXISTS (SELECT FROM gear_service_events s JOIN gear_components c ON c.id = s.component_id
			                  WHERE c.gear_id = g.id AND s.cost IS NOT NULL)`, userID, *in.Currency); err != nil {
			return 0, fmt.Errorf("update equipment currency: %w", err)
		}
	}
	if previous == current {
		return 0, nil
	}
	// Cached results can depend on the account's current day.
	if _, err := tx.Exec(ctx, `DELETE FROM analytics_cache WHERE user_id = $1`, userID); err != nil {
		return 0, err
	}
	return enqueueAccountZoneChangeTx(ctx, tx, userID, previous, current)
}

// enqueueAccountZoneChangeTx queues the user's activities whose training load
// counts for another day once the account zone changes from previous to next.
// Only activities without a recorded zone follow the account, and those whose
// recorded zone the database does not know (withUnknownZones).
//
// An import can store the load of such an activity between this statement and
// the commit of the zone. The activity then stays on its day in the previous
// zone until the curve is recalculated next, at the latest when the server
// starts, and keeps the resting heart rate of that day.
func enqueueAccountZoneChangeTx(ctx context.Context, tx pgx.Tx, userID, previous, next string) (int64, error) {
	broken, err := unknownStoredZones(ctx, tx, userID, previous)
	if err != nil {
		return 0, err
	}
	return enqueueDerivedRecomputeOfTx(ctx, tx, true, `
		SELECT a.id FROM activities a
		WHERE a.user_id = $1
		  AND (NULLIF(a.timezone, '') IS NULL OR a.timezone = ANY($4::text[]))
		  AND `+storedTrainingLoadFilter+`
		  AND `+dayMovedSQL("a.started_at", "$2::text", "$3::text", "$4::text[]"),
		userID, previous, next, broken)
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

const checkHotfolderEligible = `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND ` + hotfolderEligible + `)`

// HotfolderEligible checks current eligibility without changing the saved preference.
func (db *DB) HotfolderEligible(ctx context.Context, userID string) (bool, error) {
	var eligible bool
	err := db.Pool.QueryRow(ctx, checkHotfolderEligible, userID).Scan(&eligible)
	return eligible, err
}

// Recheck a watcher snapshot under the same shared lock used for imports.
// No account row lock is held during directory setup.
func (db *DB) StartHotfolderIfEligible(ctx context.Context, userID string, start func()) error {
	key, err := userPurgeLockKey(ctx, db.Pool, userID)
	if err != nil {
		return err
	}
	lock, err := dbutil.TrySharedSessionLock(ctx, db.Pool, key, "hotfolder setup", nil)
	if lock == nil {
		return err
	}
	defer lock.Unlock()
	var eligible bool
	if err := lock.Conn().QueryRow(ctx, checkHotfolderEligible, userID).Scan(&eligible); err != nil {
		return err
	}
	if eligible {
		start()
	}
	return nil
}

// GetUsersWithHotfolderEnabled lists only accounts eligible for a watcher.
func (db *DB) GetUsersWithHotfolderEnabled(ctx context.Context) ([]string, error) {
	var ids []string
	err := db.userPages(ctx, dbaccount.Upkeep, "SELECT id FROM users WHERE "+hotfolderEligible, func(page []string) error {
		ids = append(ids, page...)
		return nil
	})
	return ids, err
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
