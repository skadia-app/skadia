package database

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
)

const (
	// DevAuthUserID is the fixed user ID injected by middleware.DevAuthMiddleware
	// when DEV_AUTH=true and originally seeded by migration 000002_users.up.sql.
	DevAuthUserID = "00000000-0000-0000-0000-000000000001"
)

// DevUserReconcileResult describes the action taken by ReconcileDevAuthUser.
type DevUserReconcileResult string

const (
	DevUserReconcileEnsured     DevUserReconcileResult = "ensured"
	DevUserReconcileAbsent      DevUserReconcileResult = "absent"
	DevUserReconcileDeleted     DevUserReconcileResult = "deleted"
	DevUserReconcileDeactivated DevUserReconcileResult = "deactivated"
	DevUserReconcilePreserved   DevUserReconcileResult = "preserved"
)

// reconcileDevUserDisabledSQL cleans up or deactivates the historical passwordless
// dev placeholder seeded by migration 000002_users.up.sql when DEV_AUTH=false.
//
// Checking pg_constraint dynamically avoids maintaining a fragile hardcoded list
// across 100+ tables referencing users(id) and automatically covers future tables.
const reconcileDevUserDisabledSQL = `
DO $$
DECLARE
	dev_id          CONSTANT uuid := '00000000-0000-0000-0000-000000000001'::uuid;
	u_rec           record;
	fk_rec          record;
	has_ref         boolean := false;
	has_user_data   boolean := false;
	has_oauth       boolean := false;
	users_regclass  oid := to_regclass('users');
BEGIN
	SELECT username,
	       COALESCE(email, '') AS email,
	       (password_hash IS NOT NULL AND password_hash <> '') AS has_password,
	       (last_login_at IS NOT NULL) AS has_last_login,
	       is_active,
	       (deleted_at IS NOT NULL) AS is_deleted
	INTO u_rec
	FROM users
	WHERE id = dev_id
	FOR UPDATE;

	IF NOT FOUND THEN
		PERFORM set_config('skadia.dev_reconcile_result', 'absent', true);
		RETURN;
	END IF;

	-- Never modify a row that was soft-deleted, repurposed, or given real credentials.
	IF u_rec.is_deleted
	   OR u_rec.username <> 'dev'
	   OR u_rec.email <> 'dev@localhost'
	   OR u_rec.has_password
	   OR u_rec.has_last_login THEN
		PERFORM set_config('skadia.dev_reconcile_result', 'preserved', true);
		RETURN;
	END IF;

	-- Set transaction-local RLS context so tables with FORCE ROW LEVEL SECURITY
	-- (e.g. automation_rules, chat_user_preferences, agent_audit_log) remain
	-- visible when running under non-superuser database roles.
	PERFORM set_config('app.current_user_id', dev_id::text, true);

	FOR fk_rec IN
		SELECT n.nspname, cl.relname, a.attname
		FROM pg_constraint c
		JOIN pg_class cl ON cl.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = cl.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY(c.conkey)
		WHERE c.contype = 'f'
		  AND c.confrelid = users_regclass
		  AND cl.relkind IN ('r', 'p')
		  AND NOT cl.relispartition
		  AND n.nspname NOT LIKE '!_timescaledb!_%' ESCAPE '!'
		ORDER BY n.nspname, cl.relname, a.attname
	LOOP
		has_ref := false;
		IF fk_rec.relname = 'tags' AND fk_rec.attname = 'user_id' THEN
			-- Ignore system tags and starter tags seeded for every user by migration 000270.
			EXECUTE format(
				$q$SELECT EXISTS (
					SELECT 1 FROM %I.%I
					WHERE %I = $1
					  AND is_system = false
					  AND name NOT IN (
						'Intervalltraining', 'Intervall-Training',
						'Ultramarathon', 'Marathon', 'Halbmarathon',
						'Mit Einkehr', 'Grenzquerung'
					  )
				)$q$,
				fk_rec.nspname, fk_rec.relname, fk_rec.attname
			) INTO has_ref USING dev_id;
		ELSIF fk_rec.relname = 'automation_rules' AND fk_rec.attname = 'user_id' THEN
			-- Ignore system rules and starter rules seeded for every user by migration 000270+.
			EXECUTE format(
				$q$SELECT EXISTS (
					SELECT 1 FROM %I.%I
					WHERE %I = $1
					  AND is_system = false
					  AND name NOT IN (
						'Laufdistanz', 'Ultramarathon', 'Marathon', 'Halbmarathon',
						'Intervalltraining', 'Intervall-Training',
						'Mit Einkehr', 'Grenzquerung'
					  )
				)$q$,
				fk_rec.nspname, fk_rec.relname, fk_rec.attname
			) INTO has_ref USING dev_id;
		ELSIF fk_rec.relname = 'user_file_schemas' AND fk_rec.attname = 'user_id' THEN
			-- Migration 000232 seeds five default naming templates for every existing user
			-- (carrying over migration 000009's activity template if present); treat any
			-- non-default schema row as user data.
			EXECUTE format(
				$q$SELECT EXISTS (
					SELECT 1 FROM %I.%I
					WHERE %I = $1
					  AND NOT (
						(file_type = 'activity' AND schema_template IN (
							'{year}/{month}/{day}_{time}_{sport}',
							'{year}/{month}/{day}_{sport}_{city}'
						))
						OR (file_type = 'media' AND schema_template = '{year}/{month}/{day}_{title}')
						OR (file_type = 'document' AND schema_template = '{year}/{category}_{title}')
						OR (file_type = 'health' AND schema_template = '{year}/{month}/{day}_{type}')
						OR (file_type = 'route' AND schema_template = '{sport}/{title}')
					  )
				)$q$,
				fk_rec.nspname, fk_rec.relname, fk_rec.attname
			) INTO has_ref USING dev_id;
		ELSIF fk_rec.relname = 'workshop_takeover_checks' AND fk_rec.attname = 'user_id' THEN
			-- Outcome of the automatic workshop switch. Its migration and a
			-- trigger on users give every account a pending row. It describes
			-- the account's data, which other tables hold, and is none itself;
			-- deleting the user removes it.
			has_ref := false;
		ELSE
			EXECUTE format(
				'SELECT EXISTS (SELECT 1 FROM %I.%I WHERE %I = $1)',
				fk_rec.nspname, fk_rec.relname, fk_rec.attname
			) INTO has_ref USING dev_id;
		END IF;

		IF has_ref THEN
			has_user_data := true;
			EXIT;
		END IF;
	END LOOP;

	IF NOT has_user_data THEN
		DELETE FROM users WHERE id = dev_id;
		PERFORM set_config('skadia.dev_reconcile_result', 'deleted', true);
		RETURN;
	END IF;

	-- Row owns real data from prior DEV_AUTH=true usage: never delete it.
	-- If it has no OAuth login either, deactivate it while DEV_AUTH=false so
	-- last-admin guards and approval emails ignore this un-loginnable dev user.
	IF to_regclass('oauth_connections') IS NOT NULL THEN
		SELECT EXISTS (SELECT 1 FROM oauth_connections WHERE user_id = dev_id) INTO has_oauth;
	END IF;

	IF NOT has_oauth AND u_rec.is_active THEN
		UPDATE users SET is_active = false, updated_at = NOW() WHERE id = dev_id;
		PERFORM set_config('skadia.dev_reconcile_result', 'deactivated', true);
		RETURN;
	END IF;

	PERFORM set_config('skadia.dev_reconcile_result', 'preserved', true);
END $$;
`

// ReconcileDevAuthUser aligns the historical dev placeholder user (seeded by
// migration 000002_users.up.sql) with the active DEV_AUTH mode at API startup:
//   - When devAuth is true: ensures the dev user exists, is active, and is admin.
//   - When devAuth is false: removes the untouched placeholder so fresh installs
//     enter bootstrap_mode and existing installs do not carry a ghost admin that
//     defeats last-admin guards; if the dev user owns real data, preserves all
//     data and only deactivates the passwordless/non-OAuth row.
func (db *DB) ReconcileDevAuthUser(ctx context.Context, devAuth bool) (DevUserReconcileResult, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin dev-user reconcile tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", LockBootstrapAdmin); err != nil {
		return "", fmt.Errorf("acquire bootstrap lock for dev-user reconcile: %w", err)
	}

	var result DevUserReconcileResult
	if devAuth {
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, username, display_name, email, is_admin, is_active, email_verified)
			VALUES ($1, 'dev', 'Dev User', 'dev@localhost', true, true, true)
			ON CONFLICT (id) DO UPDATE
			  SET is_active = true,
			      is_admin = true,
			      email_verified = true,
			      deleted_at = NULL,
			      updated_at = NOW()
		`, DevAuthUserID); err != nil {
			return "", fmt.Errorf("ensure dev auth user: %w", err)
		}
		result = DevUserReconcileEnsured
	} else {
		if _, err := tx.Exec(ctx, reconcileDevUserDisabledSQL); err != nil {
			return "", fmt.Errorf("reconcile disabled dev auth user: %w", err)
		}
		var raw string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('skadia.dev_reconcile_result', true), 'preserved')`).Scan(&raw); err != nil {
			return "", fmt.Errorf("read dev-user reconcile result: %w", err)
		}
		result = DevUserReconcileResult(raw)
	}

	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit dev-user reconcile tx: %w", err)
	}
	return result, nil
}

// ErrBootstrapAdminEmailRequired is returned when neither BOOTSTRAP_ADMIN_EMAIL
// nor an email-shaped BOOTSTRAP_ADMIN_USER is configured. POST /auth/login looks
// accounts up by email, so a bootstrap admin without a real address could never
// sign in; no placeholder address is invented.
var ErrBootstrapAdminEmailRequired = errors.New("BOOTSTRAP_ADMIN_EMAIL is required: the admin signs in with an email address")

// ResolveBootstrapAdminIdentity derives the (email, username) pair for the
// bootstrap admin from BOOTSTRAP_ADMIN_USER and BOOTSTRAP_ADMIN_EMAIL.
//
//   - rawEmail set: it is the login address; the username is rawUser, or a
//     username derived from the email local part when rawUser is empty.
//   - rawEmail empty and rawUser contains "@": rawUser is the login address and
//     the username is derived from its local part (legacy single-variable form).
//   - otherwise: ErrBootstrapAdminEmailRequired.
//
// Returns ("", "", nil) when both inputs are empty (bootstrap disabled). The
// error never echoes the configured address, so it is safe to log.
func ResolveBootstrapAdminIdentity(rawUser, rawEmail string) (email, username string, err error) {
	user := strings.TrimSpace(rawUser)
	email = strings.ToLower(strings.TrimSpace(rawEmail))
	if user == "" && email == "" {
		return "", "", nil
	}
	if email == "" {
		if !strings.Contains(user, "@") {
			return "", "", ErrBootstrapAdminEmailRequired
		}
		email = strings.ToLower(user)
		user = ""
	}
	addr, parseErr := mail.ParseAddress(email)
	if parseErr != nil || addr.Address != email {
		return "", "", errors.New("the configured bootstrap admin email is not a valid email address")
	}
	if user == "" {
		user = bootstrapUsernameFromLocalPart(email[:strings.LastIndexByte(email, '@')])
	}
	return email, user, nil
}

// bootstrapUsernameFromLocalPart turns an email local part into a username
// that passes auth.ValidateUsername: characters outside [A-Za-z0-9_] become
// "_", leading underscores are dropped, the result is cut to 30 characters and
// padded with "_" to the minimum length of 3. An empty result becomes "admin".
func bootstrapUsernameFromLocalPart(local string) string {
	var b strings.Builder
	for _, r := range local {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	name := strings.TrimLeft(b.String(), "_")
	if name == "" {
		return "admin"
	}
	if len(name) > 30 {
		name = name[:30]
	}
	for len(name) < 3 {
		name += "_"
	}
	return name
}
