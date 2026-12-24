package handler

import (
	"context"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/secretstore"
	"github.com/skadia-app/skadia/services/api/internal/secretstore/secretstoretest"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// Every encrypted setting can be read with its key and in its own row only. One
// that cannot be read has no value and does not affect the others.
func TestEncryptedSettings(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	updates := map[string]*string{}
	var keys []string
	for _, kd := range settings.AllKeys {
		if kd.Encrypted {
			t.Setenv(kd.EnvVar, "")
			t.Setenv(kd.EnvVar+"_FILE", "")
			updates[kd.Key], keys = new("value of "+kd.Key), append(keys, kd.Key)
		}
	}
	if len(keys) < 2 {
		t.Fatalf("encrypted settings: %q", keys)
	}
	clear := func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = ANY($1)`, keys); err != nil {
			t.Error(err)
		}
	}
	clear()
	t.Cleanup(clear)
	if _, err := settings.NewSettingsStore(db, testSecrets, "local").Update(t.Context(), "", func(settings.Current) (map[string]*string, error) { return updates, nil }); err != nil {
		t.Fatal(err)
	}

	check := func(name string, secrets *secretstore.Ring, unreadable ...string) {
		t.Helper()
		store := settings.NewSettingsStore(db, secrets, "local")
		if err := store.Reload(t.Context()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, key := range keys {
			want := "value of " + key
			if slices.Contains(unreadable, key) {
				want = ""
			}
			if got := store.Get(key); got.Value != want || got.Invalid != (want == "") {
				t.Errorf("%s: %s is %q, invalid %t", name, key, got.Value, got.Invalid)
			}
		}
	}
	check("same key", testSecrets)
	check("other key", secretstoretest.Ring(2), keys...)
	check("no key", nil, keys...)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE server_settings SET value = (SELECT value FROM server_settings WHERE key = $1) WHERE key = $2`, keys[0], keys[1]); err != nil {
		t.Fatal(err)
	}
	check("copied to another row", testSecrets, keys[1])
}
