package settings

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"testing"
)

// A missing database is not an empty database: only explicit, valid
// environment permission grants may override the unavailable-state defaults.
func TestStartupFallbackKeepsPermissionsClosed(t *testing.T) {
	// A closed pool fails locally without ever dialing a database.
	pool, err := pgxpool.New(t.Context(), "postgres://unused:unused@127.0.0.1:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()

	for _, key := range []string{"auth.api_keys_enabled", "library.user_can_edit_schemas"} {
		t.Run(key, func(t *testing.T) {
			kd := KeysByKey[key]
			t.Setenv(kd.EnvVar+"_FILE", "")
			for _, value := range []string{"", "invalid", "false", "true"} {
				t.Setenv(kd.EnvVar, value)
				store := NewSettingsStore(&database.DB{Pool: pool}, nil, "local")
				got := store.cache[key]
				if !store.lastLoad.IsZero() || store.lastFailure.Load() == 0 {
					t.Fatal("failed startup must remain stale with backoff")
				}
				want := "false"
				if value == "true" {
					want = "true"
				}
				if got.Value != want {
					t.Errorf("env %q: got %q, want %q", value, got.Value, want)
				}
				if value == "true" && (!got.Locked || got.Source != "env") {
					t.Errorf("explicit grant lost: %+v", got)
				}
			}
			t.Setenv(kd.EnvVar, "")
			if got := (&SettingsStore{}).resolveRows(nil)[key]; got.Value != kd.Default {
				t.Errorf("healthy empty database changed its default: %+v", got)
			}
		})
	}
}
