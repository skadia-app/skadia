package auth

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestSocialCreationRequiresVerifiedRegistrationPolicy(t *testing.T) {
	for _, policy := range []settings.CachedSetting{
		{},
		{Value: "invite", Source: "default", Unavailable: true},
		{Value: "invite", Source: "env", Locked: true, Invalid: true},
		{Value: "approval", Source: "db", Invalid: true},
		{Value: "unknown", Source: "db"},
	} {
		called := false
		active, seed := socialUserCreationPolicy(policy, func(context.Context, pgx.Tx, string) error { called = true; return nil })
		if active || seed(t.Context(), nil, "synthetic-user") == nil || called {
			t.Fatalf("unverified policy authorized account creation: %+v", policy)
		}
	}
}

func TestSocialCreationHonorsKnownRegistrationPolicy(t *testing.T) {
	for _, source := range []string{"env", "db", "default"} {
		for _, mode := range []string{"invite", "open", "approval"} {
			called := false
			active, seed := socialUserCreationPolicy(settings.CachedSetting{Value: mode, Source: source},
				func(context.Context, pgx.Tx, string) error { called = true; return nil })
			if active != (mode != "approval") {
				t.Errorf("source=%s mode=%s active=%v", source, mode, active)
			}
			if err := seed(t.Context(), nil, "synthetic-user"); err != nil || !called {
				t.Fatalf("known policy refused seeding: %v", err)
			}
		}
	}
}
