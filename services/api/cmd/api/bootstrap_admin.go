package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"

	"github.com/alexedwards/argon2id"

	"github.com/skadia-app/skadia/services/api/internal/auth"
	"github.com/skadia-app/skadia/services/api/internal/automation"
	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
)

// bootstrapAdmin is a validated BOOTSTRAP_ADMIN_* configuration.
type bootstrapAdmin struct {
	email    string
	username string
	password string
}

// resolveBootstrapAdmin validates BOOTSTRAP_ADMIN_USER, BOOTSTRAP_ADMIN_EMAIL
// and BOOTSTRAP_ADMIN_PASSWORD. It returns (nil, nil) when bootstrap is not
// configured. Error messages name the variable to fix and never echo the
// configured values.
func resolveBootstrapAdmin(cfg *config.Config) (*bootstrapAdmin, error) {
	email, username, err := database.ResolveBootstrapAdminIdentity(cfg.BootstrapAdminUser, cfg.BootstrapAdminEmail)
	if err != nil {
		return nil, err
	}
	if email == "" {
		return nil, nil
	}
	if errKey := auth.ValidateUsername(username); errKey != "" {
		return nil, fmt.Errorf("BOOTSTRAP_ADMIN_USER must be 3-30 letters, digits, or underscores and start with a letter or digit (%s)", errKey)
	}
	if cfg.BootstrapAdminPassword == "" {
		return nil, errors.New("BOOTSTRAP_ADMIN_PASSWORD is empty")
	}
	if errKey := auth.ValidatePasswordLength(cfg.BootstrapAdminPassword); errKey != "" {
		return nil, fmt.Errorf("BOOTSTRAP_ADMIN_PASSWORD must be %d-%d bytes long (%s)", auth.PasswordMinLen, auth.PasswordMaxLen, errKey)
	}
	return &bootstrapAdmin{email: email, username: username, password: cfg.BootstrapAdminPassword}, nil
}

// bootstrapAdminFromEnv creates the first admin from BOOTSTRAP_ADMIN_* when no
// user exists yet. A configured but unusable bootstrap admin is returned as an
// error so the caller can refuse to start: with zero users the first browser
// registration becomes admin, so continuing would leave that open on an
// instance whose operator asked for a preconfigured admin.
func bootstrapAdminFromEnv(ctx context.Context, db *database.DB, cfg *config.Config) error {
	if cfg.BootstrapAdminUser == "" && cfg.BootstrapAdminEmail == "" {
		return nil
	}
	defer func() {
		if cfg.BootstrapAdminPassword != "" {
			slog.Warn("SECURITY: BOOTSTRAP_ADMIN_PASSWORD is still set in .env — remove it for security")
		}
	}()

	ctx = dbaccount.System(ctx, dbaccount.SignIn)
	hasUsers, err := db.HasActiveUsers(ctx)
	if err != nil {
		return fmt.Errorf("check for existing users: %w", err)
	}
	if hasUsers {
		logBootstrapIgnored(cfg)
		return nil
	}

	admin, err := resolveBootstrapAdmin(cfg)
	if err != nil {
		return err
	}

	hash, err := argon2id.CreateHash(admin.password, auth.GetArgon2Params())
	if err != nil {
		return fmt.Errorf("hash bootstrap admin password: %w", err)
	}
	created, err := db.CreateBootstrapAdminSeeded(ctx, admin.email, admin.username, hash, net.ParseIP("127.0.0.1"), automation.EnsureSystemArtifactsTx)
	if err != nil {
		return fmt.Errorf("create bootstrap admin: %w", err)
	}
	if created == nil {
		logBootstrapIgnored(cfg)
		return nil
	}
	slog.Info("bootstrap admin created — sign in with the configured email address",
		"user_id", created.ID)
	// The entry is written with the context of the start: it ends with the server.
	dbaccount.Go(ctx, func(context.Context) {
		db.LogAuthEvent(ctx, created.ID, "bootstrap_admin_created", "127.0.0.1", "setup.sh", nil)
	})
	return nil
}

// logBootstrapIgnored explains that BOOTSTRAP_ADMIN_* has no effect once users
// exist. Earlier versions created a plain BOOTSTRAP_ADMIN_USER as
// <user>@localhost; that account keeps signing in with that address.
func logBootstrapIgnored(cfg *config.Config) {
	user := strings.TrimSpace(cfg.BootstrapAdminUser)
	if cfg.BootstrapAdminEmail == "" && user != "" && !strings.Contains(user, "@") {
		slog.Info("BOOTSTRAP_ADMIN_* is ignored because users already exist; an admin created from BOOTSTRAP_ADMIN_USER by an earlier version signs in with <BOOTSTRAP_ADMIN_USER>@localhost")
		return
	}
	slog.Info("BOOTSTRAP_ADMIN_* is ignored because users already exist")
}
