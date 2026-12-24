package settings

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func clearPolicyEnv(t *testing.T) {
	t.Helper()
	setAppURLEnv(t, "", "")
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	for _, key := range []string{"registration.mode", "auth.api_keys_enabled", "library.user_can_edit_schemas"} {
		kd := KeysByKey[key]
		t.Setenv(kd.EnvVar, "")
		t.Setenv(kd.EnvVar+"_FILE", "")
	}
}

func TestLocalWriteRequiresPolicyReload(t *testing.T) {
	clearPolicyEnv(t)
	store := &SettingsStore{lastLoad: time.Now()}
	store.cache = store.resolveRows(nil)
	changed := map[string]string{"app.url": "https://app.example.test", "auth.api_keys_enabled": "false", "registration.mode": "approval"}
	store.invalidateCache(changed)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := store.loadCacheFrom(ctx, fixedLoad("unused")); !errors.Is(err, context.Canceled) {
		t.Fatalf("reload error=%v", err)
	}
	if !store.AppURLRequiresSecureCookies() || store.Get("auth.api_keys_enabled").Value != "false" || !store.Get("registration.mode").Unavailable {
		t.Fatal("locally written policies must remain conservative until reloaded")
	}
	if store.Get("library.user_can_edit_schemas").Unavailable || store.Get("smtp.host").Unavailable {
		t.Fatal("unrelated cached values were invalidated")
	}
	// An older read cannot publish across either of two local write notifications.
	store.afterLoadReadForTest = func() { store.invalidateCache(map[string]string{"auth.api_keys_enabled": "true"}) }
	if err := store.loadCacheFrom(t.Context(), fixedLoad("unused")); err == nil {
		t.Fatal("superseded read published")
	}
	if store.Get("auth.api_keys_enabled").Value != "false" || !store.AppURLRequiresSecureCookies() {
		t.Fatal("a superseded read restored trust")
	}
	store.afterLoadReadForTest = nil
	if err := store.loadCacheFrom(t.Context(), fixedLoad("current")); err != nil {
		t.Fatal(err)
	}
	if store.AppURLRequiresSecureCookies() || store.Get("auth.api_keys_enabled").Value != "true" || store.Get("registration.mode").Unavailable {
		t.Fatal("successful current snapshot did not restore healthy installation defaults")
	}
}

func TestLocalWriteInvalidationKeepsExplicitEnvPolicy(t *testing.T) {
	clearPolicyEnv(t)
	t.Setenv("APP_URL", "http://localhost:8080")
	t.Setenv("AUTH_API_KEYS_ENABLED", "true")
	t.Setenv("REGISTRATION_MODE", "approval")
	store := &SettingsStore{}
	store.cache = store.resolveRows(nil)
	store.invalidateCache(map[string]string{"app.url": "", "auth.api_keys_enabled": "", "registration.mode": ""})
	if store.AppURLRequiresSecureCookies() || store.Get("auth.api_keys_enabled").Value != "true" || store.Get("registration.mode").Unavailable {
		t.Fatal("valid explicit environment policy must remain authoritative")
	}
}

func TestLoadFailureDoesNotAgeNewerGeneration(t *testing.T) {
	store := &SettingsStore{}
	store.cache = store.resolveRows(nil)
	currentTime := time.Now()
	// Model a newer publication before an older load's error bookkeeping runs.
	q := loadQuery{query: func(context.Context) (pgx.Rows, error) {
		store.mu.Lock()
		store.loadGeneration++
		store.lastLoad = currentTime
		store.lastFailure.Store(0)
		store.mu.Unlock()
		return nil, context.Canceled
	}}
	if err := store.loadCacheFrom(t.Context(), q); err == nil {
		t.Fatal("expected canceled load")
	}
	if store.lastLoad != currentTime || store.lastFailure.Load() != 0 {
		t.Fatal("old failure aged a newer cache generation")
	}
}

func TestLockedValidationUsesSnapshotProvenance(t *testing.T) {
	setAppURLEnv(t, "https://app.example.test", "")
	snapshot := map[string]CachedSetting{"app.url": {Locked: true, EnvVar: "APP_URL_FILE"}}
	value := "http://localhost:8080"
	err := validateKeys(map[string]*string{"app.url": &value}, snapshot, false)
	if err == nil || !errors.Is(err, ErrValidation) {
		t.Fatalf("error=%v", err)
	}
	if got := err.Error(); got != "setting \"app.url\" is locked by environment variable \"APP_URL_FILE\" and cannot be changed via the API: settings validation error" {
		t.Fatalf("diagnostic did not use snapshot: %s", got)
	}
}
