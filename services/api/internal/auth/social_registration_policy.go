package auth

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// socialUserCreationPolicy captures one effective registration policy for both
// activation and creation. The seeder runs only for a new account, within the
// creation transaction: rejecting it rolls back all new-account writes without
// interrupting sign-in for an existing linked account.
func socialUserCreationPolicy(registration settings.CachedSetting, seed database.UserCreateSeeder) (bool, database.UserCreateSeeder) {
	mode, err := trustedRegistrationMode(registration)
	if err != nil {
		return false, func(context.Context, pgx.Tx, string) error {
			return err
		}
	}
	return mode != "approval", seed
}
