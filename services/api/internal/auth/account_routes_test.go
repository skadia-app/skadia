package auth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func routeDB(t *testing.T) *database.DB {
	t.Helper()
	pool, sw := strict.Open(t)
	return &database.DB{Pool: pool, Accounts: sw}
}

func TestAdministrativeCreationIdentity(t *testing.T) {
	db := routeDB(t)
	fixture := testdb.Open(t)
	ctx := dbaccount.System(dbaccount.AsGuest(t.Context()), dbaccount.Admin)
	seed := func(c context.Context, tx pgx.Tx, id string) error {
		var got string
		if err := tx.QueryRow(c, "SELECT current_setting('app.current_user_id')").Scan(&got); err != nil {
			return err
		}
		if got != id {
			t.Fatal("seed account", got, id)
		}
		return nil
	}
	name := "created_" + uuid.NewString()[:8]
	u, err := db.CreateAdminPasswordUserSeeded(ctx, name+"@example.invalid", name, "unused", nil, seed)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(context.Background(), "DELETE FROM users WHERE id=$1", u.ID)
	if !u.MustChangePassword || !u.EmailVerified {
		t.Fatal("temporary password flags")
	}
	name = "invited_" + uuid.NewString()[:8]
	token := uuid.NewString()
	invited, err := db.CreateInvitedUserSeeded(ctx, name+"@example.invalid", name, "admin_invite", nil, true, token, time.Now().Add(time.Hour), seed)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Exec(context.Background(), "DELETE FROM users WHERE id=$1", invited.ID)
	id, err := db.ConsumeEmailToken(dbaccount.AsGuest(t.Context()), token, "reset")
	if err != nil || id.String() != invited.ID {
		t.Fatal(id, err)
	}
}
