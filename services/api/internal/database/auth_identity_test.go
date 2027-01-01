package database

import (
	"reflect"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestSignInAccountOffPreservesContext(t *testing.T) {
	for name, policy := range map[string]*dbaccount.Switch{"legacy": nil, "off": dbaccount.NewSwitch(dbaccount.Off)} {
		t.Run(name, func(t *testing.T) {
			ctx := dbaccount.AsGuest(t.Context())
			// No pool is needed: disabled binding preserves the existing query path.
			db := &DB{Accounts: policy}
			got, err := db.signInAccount(ctx, "unused lookup")
			if err != nil || got != ctx {
				t.Fatalf("context changed while disabled: %v", err)
			}
		})
	}
}

type signInIdentityRow func(...any) error

func (r signInIdentityRow) Scan(dest ...any) error { return r(dest...) }

func TestScanSignInUserFields(t *testing.T) {
	const userID = "00000000-0000-4000-9000-000000000033"
	email, hash, registration := "sample@example.invalid", "synthetic-hash", "email"
	displayName, pendingEmail := "Sample", "next@example.invalid"
	deleted := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	delay, changed := deleted.Add(-time.Hour), deleted.Add(-time.Hour*24)
	// Set one flag per row to catch swaps between boolean columns.
	for _, flags := range []struct {
		active, admin, verified, change, pending bool
	}{
		{active: true}, {admin: true}, {verified: true}, {change: true}, {pending: true},
	} {
		row := signInIdentityRow(func(dest ...any) error {
			if len(dest) != 18 {
				t.Fatalf("sign-in columns = %d", len(dest))
			}
			*dest[0].(*string) = userID
			*dest[1].(*string) = "sample-user"
			*dest[2].(**string) = &displayName
			*dest[3].(**string) = &email
			*dest[4].(*bool) = flags.active
			*dest[5].(*bool) = flags.admin
			*dest[6].(**time.Time) = &deleted
			*dest[7].(**string) = &hash
			*dest[8].(*bool) = flags.verified
			*dest[9].(**string) = &pendingEmail
			*dest[10].(*int) = 2
			*dest[11].(**time.Time) = &delay
			*dest[12].(**time.Time) = &changed
			*dest[13].(*bool) = flags.change
			*dest[14].(*bool) = flags.pending
			*dest[15].(**string) = &registration
			*dest[16].(*string) = "de"
			*dest[17].(*int) = 3
			return nil
		})
		user, err := scanSignInUser(row)
		if err != nil {
			t.Fatal(err)
		}
		want := &model.User{
			ID: userID, Username: "sample-user", DisplayName: &displayName,
			Email: &email, IsActive: flags.active, IsAdmin: flags.admin, DeletedAt: &deleted,
			PasswordHash: &hash, EmailVerified: flags.verified, PendingEmail: &pendingEmail,
			FailedLoginCount: 2, LoginDelayUntil: &delay, PasswordChangedAt: &changed,
			MustChangePassword: flags.change, PendingApproval: flags.pending, RegistrationSrc: &registration,
			Locale: "de", SessionGeneration: 3,
		}
		if !reflect.DeepEqual(user, want) {
			t.Fatalf("incorrect sign-in fields for %+v", flags)
		}
	}
}
