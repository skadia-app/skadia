package settings

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// newTestStore creates a SettingsStore without a DB connection by building the
// cache directly from env vars and defaults.  This is safe for testing
// Get/GetAll and all Validate functions.
func newTestStore(t *testing.T) *SettingsStore {
	t.Helper()
	s := &SettingsStore{
		db:    nil,
		cache: make(map[string]CachedSetting, len(AllKeys)),
	}

	// Build cache from env > default (no DB rows).
	emptyDBRows := map[string]struct {
		raw       string
		encrypted bool
	}{}

	for _, kd := range AllKeys {
		cs, err := s.buildCachedSetting(kd, emptyDBRows)
		if err != nil {
			// Encrypted key with no encryption key configured — use default.
			cs = CachedSetting{
				Value:     kd.Default,
				Source:    "default",
				Encrypted: kd.Encrypted,
			}
		}
		s.cache[kd.Key] = cs
	}
	return s
}

// TestGet_DefaultValue verifies that an unset key returns its Default value
// with Source="default" and Locked=false.
func TestGet_DefaultValue(t *testing.T) {
	s := newTestStore(t)

	got := s.Get("smtp.host")
	if got.Value != "" {
		t.Errorf("expected empty default, got %q", got.Value)
	}
	if got.Source != "default" {
		t.Errorf("expected source=default, got %q", got.Source)
	}
	if got.Locked {
		t.Error("expected Locked=false for default value")
	}
}

// TestGet_EnvOverride verifies that setting the env var causes Get to return
// the env value with Source="env" and Locked=true.
func TestGet_EnvOverride(t *testing.T) {
	t.Setenv("SMTP_HOST", "mail.example.com")
	s := newTestStore(t)

	got := s.Get("smtp.host")
	if got.Value != "mail.example.com" {
		t.Errorf("expected env value, got %q", got.Value)
	}
	if got.Source != "env" {
		t.Errorf("expected source=env, got %q", got.Source)
	}
	if !got.Locked {
		t.Error("expected Locked=true for env override")
	}
}

// TestGet_UnknownKey verifies that Get for an unregistered key returns a zero
// CachedSetting (empty value, empty source) rather than panicking.
func TestGet_UnknownKey(t *testing.T) {
	s := newTestStore(t)

	got := s.Get("nonexistent.key")
	if got.Value != "" {
		t.Errorf("expected empty value for unknown key, got %q", got.Value)
	}
	if got.Locked {
		t.Error("unknown key should not be locked")
	}
}

// TestGetAll_GroupedBySection verifies that GetAll returns all expected top-level
// section keys.
func TestGetAll_GroupedBySection(t *testing.T) {
	s := newTestStore(t)

	result := s.GetAll(t.Context())

	expectedSections := []string{
		"smtp",
		"registration",
		"auth",
		"app",
		"social",
		"limits",
		"library",
		"hotfolder",
		"timescale",
		"tasks",
		"geodata",
		"speech",
		"workshop",
	}

	for _, section := range expectedSections {
		if _, ok := result[section]; !ok {
			t.Errorf("expected section %q to be present in GetAll result", section)
		}
	}

	// Verify no unexpected extra sections beyond what AllKeys defines.
	for section := range result {
		found := slices.Contains(expectedSections, section)
		if !found {
			t.Errorf("unexpected section %q in GetAll result", section)
		}
	}
}

// TestValidation_InvalidPort verifies that smtp.port rejects invalid values.
func TestValidation_InvalidPort(t *testing.T) {
	kd := KeysByKey["smtp.port"]
	if kd.Validate == nil {
		t.Fatal("smtp.port has no Validate function")
	}
	for _, value := range []string{"abc", "0", "-1", "65536"} {
		if err := kd.Validate(value); err == nil {
			t.Errorf("expected error for invalid port %q, got nil", value)
		}
	}
}

// TestValidation_ValidPort verifies that smtp.port accepts a valid port number.
func TestValidation_ValidPort(t *testing.T) {
	kd := KeysByKey["smtp.port"]
	if kd.Validate == nil {
		t.Fatal("smtp.port has no Validate function")
	}
	if err := kd.Validate("587"); err != nil {
		t.Errorf("expected nil for valid port, got: %v", err)
	}
}

// TestValidation_InvalidTLSMode verifies that smtp.tls rejects unknown modes.
func TestValidation_InvalidTLSMode(t *testing.T) {
	kd := KeysByKey["smtp.tls"]
	if kd.Validate == nil {
		t.Fatal("smtp.tls has no Validate function")
	}
	if err := kd.Validate("xxx"); err == nil {
		t.Error("expected error for invalid TLS mode, got nil")
	}
}

func TestSMTPDeliveryConfigTrimsWhitespaceCredentials(t *testing.T) {
	s := NewStoreForTest(map[string]string{
		"smtp.host":     " smtp.example.test ",
		"smtp.port":     " 25 ",
		"smtp.from":     " noreply@example.test ",
		"smtp.username": "   ",
		"smtp.password": "",
		"smtp.tls":      " none ",
	})

	cfg, ok := s.EmailDeliveryConfig()
	if !ok {
		t.Fatal("expected whitespace-padded relay settings to be configured")
	}
	if cfg.Host != "smtp.example.test" || cfg.From != "noreply@example.test" || cfg.Port != 25 || cfg.TLSMode != "none" {
		t.Fatalf("normalized config = %#v", cfg)
	}
	if cfg.HasAuth {
		t.Fatalf("whitespace-only username must not enable SMTP auth: %#v", cfg)
	}
}

// A sign-in without TLS that nobody allowed sends nothing, so mail does not count as configured.
func TestEmailDeliveryWithoutTLS(t *testing.T) {
	for _, tc := range []struct {
		name       string
		values     map[string]string
		configured bool
		warning    string // part of the message at the start
	}{
		{"not allowed", nil, false, "no emails are sent"},
		{"allowed", map[string]string{"smtp.allow_unencrypted_auth": "true"}, true, "the password and the emails are sent unencrypted"},
		{"without sign-in", map[string]string{"smtp.username": "", "smtp.password": ""}, true, "the emails are sent unencrypted"},
		{"on this machine", map[string]string{"smtp.host": " localhost "}, true, ""},
		{"STARTTLS", map[string]string{"smtp.tls": "starttls"}, true, ""},
		{"STARTTLS on port 25", map[string]string{"smtp.tls": "starttls", "smtp.port": "25"}, true, "587"},
		{"incomplete", map[string]string{"smtp.from": ""}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{"smtp.host": "smtp.example.test", "smtp.port": "587", "smtp.from": "noreply@example.test",
				"smtp.username": "sender", "smtp.password": "invented-password", "smtp.tls": "none"}
			maps.Copy(values, tc.values)
			s := NewStoreForTest(values)
			if got := s.EmailDeliveryConfigured(); got != tc.configured {
				t.Errorf("configured = %t, want %t", got, tc.configured)
			}
			if got := s.EmailDeliveryWarning(); (got == "") != (tc.warning == "") || !strings.Contains(got, tc.warning) {
				t.Errorf("warning = %q, want %q", got, tc.warning)
			}
		})
	}
}

// The mail settings come from one state of the cache.
func TestEmailDeliveryConfigIsReadTogether(t *testing.T) {
	states := make([]map[string]CachedSetting, 2)
	for i, name := range []string{"one", "two"} {
		states[i] = NewStoreForTest(map[string]string{"smtp.host": name + ".example.test", "smtp.port": "587",
			"smtp.from": name + "@example.test", "smtp.username": name, "smtp.password": "invented-" + name}).cache
	}
	s := &SettingsStore{cache: states[0]}
	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				s.mu.Lock()
				s.cache = states[i%2]
				s.mu.Unlock()
			}
		}
	})
	defer writer.Wait()
	defer close(stop)
	for range 20_000 {
		cfg, _ := s.EmailDeliveryConfig()
		if cfg.Host != cfg.Username+".example.test" || cfg.Password != "invented-"+cfg.Username {
			t.Fatalf("host %s with the account %s", cfg.Host, cfg.Username)
		}
	}
}

// TestValidation_InvalidRegMode verifies that registration.mode rejects unknown modes.
func TestValidation_InvalidRegMode(t *testing.T) {
	kd := KeysByKey["registration.mode"]
	if kd.Validate == nil {
		t.Fatal("registration.mode has no Validate function")
	}
	if err := kd.Validate("xxx"); err == nil {
		t.Error("expected error for invalid registration mode, got nil")
	}
}

// TestValidation_InvalidHotfolderMode verifies that hotfolder.mode rejects unknown modes.
func TestValidation_InvalidHotfolderMode(t *testing.T) {
	kd := KeysByKey["hotfolder.mode"]
	if kd.Validate == nil {
		t.Fatal("hotfolder.mode has no Validate function")
	}
	if err := kd.Validate("xxx"); err == nil {
		t.Error("expected error for invalid hotfolder mode, got nil")
	}
}

// TestValidation_ValidKeepVersions verifies library.keep_versions accepts -1/0/1
// and rejects any other value such as "2".
func TestValidation_ValidKeepVersions(t *testing.T) {
	kd := KeysByKey["library.keep_versions"]
	if kd.Validate == nil {
		t.Fatal("library.keep_versions has no Validate function")
	}

	validValues := []string{"-1", "0", "1"}
	for _, v := range validValues {
		if err := kd.Validate(v); err != nil {
			t.Errorf("expected nil for keep_versions=%q, got: %v", v, err)
		}
	}

	invalidValues := []string{"2", "-2", "10", "abc", "", "+1", "-0", "00"}
	for _, v := range invalidValues {
		if err := kd.Validate(v); err == nil {
			t.Errorf("expected error for keep_versions=%q, got nil", v)
		}
	}
}

func TestLimitSettingsAllowZeroAndRejectNegative(t *testing.T) {
	keys := []string{
		"limits.max_user_storage_bytes",
		"limits.max_activity_photos_per_activity",
		"limits.max_route_photos_per_route",
	}
	for _, key := range keys {
		kd, ok := KeysByKey[key]
		if !ok {
			t.Fatalf("missing settings key %s", key)
		}
		if kd.Validate == nil {
			t.Fatalf("%s has no validator", key)
		}
		if err := kd.Validate("0"); err != nil {
			t.Errorf("%s should allow 0=unlimited: %v", key, err)
		}
		if err := kd.Validate("-1"); err == nil {
			t.Errorf("%s should reject negative values", key)
		}
	}
}

func TestSettingsStoreInvalidRuntimeLimitValuesFallback(t *testing.T) {
	t.Setenv("MAX_USER_STORAGE_BYTES", "-1")
	s := newTestStore(t)
	got := s.Get("limits.max_user_storage_bytes")
	if got.Value != KeysByKey["limits.max_user_storage_bytes"].Default || got.Source != "default" || got.Locked {
		t.Fatalf("invalid env should fall back to unlocked default, got value=%q source=%q locked=%v", got.Value, got.Source, got.Locked)
	}

	pool := settingsTestPool(t)
	ctx := context.Background()
	setSetting(t, pool, "limits.max_activity_photos_per_activity", "-5")

	store := newTestSettingsStore(t, pool)
	if err := store.Reload(ctx); err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	got = store.Get("limits.max_activity_photos_per_activity")
	if got.Value != "100" || got.Source != "default" {
		t.Fatalf("invalid DB setting should fall back to default, got value=%q source=%q", got.Value, got.Source)
	}
}

func TestSettingsStoreOpenRegistrationRequiresCompleteSMTP(t *testing.T) {
	pool := settingsTestPool(t)
	ctx := context.Background()
	keys := []string{"registration.mode", "smtp.host", "smtp.port", "smtp.username", "smtp.password", "smtp.from", "smtp.tls"}
	_, _ = pool.Exec(ctx, `DELETE FROM server_settings WHERE key = ANY($1)`, keys)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = ANY($1)`, keys)
	})

	store := newTestSettingsStore(t, pool)
	host := "smtp.example.test"
	open := "open"

	_, err := store.Put(ctx, map[string]*string{
		"smtp.host":         &host,
		"registration.mode": &open,
	}, "00000000-0000-0000-0000-000000000001")
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("expected validation error for open registration without smtp.from, got %v", err)
	}
	if !strings.Contains(err.Error(), "smtp.from") {
		t.Fatalf("expected smtp.from in error, got %v", err)
	}
}

// A rule over several settings applies to a write that changes one of them.
// A combination that exists already, here through the environment, does not
// block other settings.
func TestSettingsStoreCrossFieldRulesApplyToChangedValues(t *testing.T) {
	pool := settingsTestPool(t)
	clearWriteTestKeys(t, pool)
	ctx := t.Context()
	keys := []string{"registration.mode", "smtp.host", "smtp.port", "smtp.username", "smtp.password", "smtp.from", "smtp.tls", "smtp.allow_unencrypted_auth",
		"library.sync_enabled", "library.sync_auto_import", "hotfolder.mode"}
	for _, key := range keys {
		t.Setenv(KeysByKey[key].EnvVar, "")
		t.Setenv(KeysByKey[key].EnvVar+"_FILE", "")
	}
	t.Setenv("HOTFOLDER_PATH", "")
	clean := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = ANY($1)`, keys)
	}
	clean()
	t.Cleanup(clean)

	values := func(pairs ...string) map[string]*string {
		out := map[string]*string{}
		for i := 0; i < len(pairs); i += 2 {
			out[pairs[i]] = &pairs[i+1]
			if pairs[i+1] == "" {
				out[pairs[i]] = nil // removes the stored value
			}
		}
		return out
	}
	completeMail := []string{"smtp.host", "smtp.example.test", "smtp.from", "noreply@example.test"}
	signInWithoutTLS := map[string]string{"REGISTRATION_MODE": "open", "SMTP_HOST": "smtp.example.test", "SMTP_FROM": "noreply@example.test",
		"SMTP_USERNAME": "sender", "SMTP_PASSWORD": "invented-password", "SMTP_TLS": "none"}
	for _, tc := range []struct {
		name    string
		env     map[string]string
		stored  []string
		updates []string
		refused string // part of the message, "" when the write is accepted
	}{
		{"open registration without mail, other setting", map[string]string{"REGISTRATION_MODE": "open"}, nil, []string{writeTestKeyA, "7"}, ""},
		{"open registration without mail, unchanged mail value named too", map[string]string{"REGISTRATION_MODE": "open"}, nil, []string{writeTestKeyA, "7", "smtp.port", "587"}, ""},
		{"open registration without mail, incomplete mail", map[string]string{"REGISTRATION_MODE": "open"}, nil, []string{"smtp.host", "smtp.example.test"}, "smtp.from"},
		{"open registration without mail, complete mail", map[string]string{"REGISTRATION_MODE": "open"}, nil, completeMail, ""},
		{"open registration, mail value removed", map[string]string{"REGISTRATION_MODE": "open"}, completeMail, []string{"smtp.from", ""}, "smtp.from"},
		{"open registration, sign-in without TLS not allowed, other setting", signInWithoutTLS, nil, []string{writeTestKeyA, "7"}, ""},
		{"open registration, sign-in without TLS allowed", signInWithoutTLS, nil, []string{"smtp.allow_unencrypted_auth", "true"}, ""},
		{"open registration, permission withdrawn", signInWithoutTLS, []string{"smtp.allow_unencrypted_auth", "true"}, []string{"smtp.allow_unencrypted_auth", "false"}, "smtp.allow_unencrypted_auth"},
		{"registration opened without mail", nil, nil, []string{"registration.mode", "open"}, "smtp.host"},
		{"auto-import without sync, other setting", map[string]string{"LIBRARY_SYNC_AUTO_IMPORT": "true"}, nil, []string{writeTestKeyA, "7"}, ""},
		{"sync switched off under auto-import", nil, []string{"library.sync_enabled", "true", "library.sync_auto_import", "true"}, []string{"library.sync_enabled", "false"}, "library.sync_auto_import"},
		{"hot folder without path, other setting", map[string]string{"HOTFOLDER_MODE": "admin-only"}, nil, []string{writeTestKeyA, "7"}, ""},
		{"hot folder switched on without path", nil, nil, []string{"hotfolder.mode", "admin-only"}, "HOTFOLDER_PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clean()
			for name, value := range tc.env {
				t.Setenv(name, value)
			}
			for i := 0; i < len(tc.stored); i += 2 {
				setSetting(t, pool, tc.stored[i], tc.stored[i+1])
			}
			_, err := newTestSettingsStore(t, pool).Put(ctx, values(tc.updates...), "")
			if tc.refused == "" && err != nil {
				t.Errorf("refused: %v", err)
			}
			if tc.refused != "" && (!errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("error = %v, want a refusal that names %s", err, tc.refused)
			}
		})
	}
}

func TestSettingsStoreTTLRefresh(t *testing.T) {
	pool := settingsTestPool(t)
	ctx := context.Background()

	store := newTestSettingsStore(t, pool)

	// Ensure key exists with initial value
	_, _ = pool.Exec(ctx,
		`INSERT INTO server_settings (key, value, encrypted, updated_at) VALUES ($1, $2, false, NOW())
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		"library.user_can_edit_schemas", "true")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM server_settings WHERE key = $1`, "library.user_can_edit_schemas")
	})

	// Force cache rebuild
	_ = store.Reload(ctx)
	if got := store.Get("library.user_can_edit_schemas").Value; got != "true" {
		t.Fatalf("initial: got %q", got)
	}

	// Bypass store.Put: modify DB directly (simulates another replica)
	_, _ = pool.Exec(ctx,
		`UPDATE server_settings SET value = 'false' WHERE key = 'library.user_can_edit_schemas'`)

	// Within TTL: old cache value
	if got := store.Get("library.user_can_edit_schemas").Value; got != "true" {
		t.Errorf("within TTL: got %q, want cached 'true'", got)
	}

	// Force expiry by setting lastLoad backward
	store.setLastLoadForTest(time.Now().Add(-35 * time.Second))

	// Next Get triggers rebuild (fire-and-forget). Wait for it to complete.
	baseline := store.rebuildCountForTest()
	_ = store.Get("library.user_can_edit_schemas")
	if err := store.waitForRebuildDoneAfterForTest(baseline, 2*time.Second); err != nil {
		t.Fatalf("wait for rebuild: %v", err)
	}
	if got := store.Get("library.user_can_edit_schemas").Value; got != "false" {
		t.Errorf("after TTL expiry: got %q, want refreshed 'false'", got)
	}
}

// TestSettingsStoreStartupRecoversFromLoadCacheFailure verifies that a fresh
// store where initial loadCache never succeeded (lastLoad is zero) still
// triggers a TTL rebuild on the next Get. Previously an IsZero-guard blocked
// ALL future rebuilds in that scenario (regression guard).
func TestSettingsStoreStartupRecoversFromLoadCacheFailure(t *testing.T) {
	pool := settingsTestPool(t)
	ctx := context.Background()

	// Create store — simulate "DB works now".
	store := newTestSettingsStore(t, pool)

	// Nuke lastLoad to simulate "initial loadCache failed" scenario.
	store.setLastLoadForTest(time.Time{}) // zero

	// Baseline: constructor-driven loadCache counts as 0 rebuilds (rebuildCount
	// only increments inside triggerRebuild). The relevant invariant for this
	// test is the delta after the Get below.
	baseline := store.rebuildCountForTest()
	_ = ctx

	// Get should see stale=true (IsZero would've been guard) and trigger rebuild.
	_ = store.Get("smtp.host")

	if err := store.waitForRebuildAfterForTest(baseline, 2*time.Second); err != nil {
		t.Fatalf("rebuild never triggered despite zero lastLoad: %v", err)
	}
}

func TestSettingsStoreSingleFlightConcurrentGet(t *testing.T) {
	pool := settingsTestPool(t)
	store := newTestSettingsStore(t, pool)

	// Trigger TTL expiry
	store.setLastLoadForTest(time.Now().Add(-1 * time.Minute))
	baseline := store.rebuildCountForTest()

	// Fire 100 parallel Gets
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			_ = store.Get("smtp.host")
		})
	}
	wg.Wait()

	// Wait for the triggered rebuild to complete (it is fire-and-forget).
	// The baseline was captured before firing Gets, so this remains deterministic
	// even if the rebuild finishes before all goroutines join.
	if err := store.waitForRebuildAfterForTest(baseline, 2*time.Second); err != nil {
		t.Fatalf("wait for rebuild: %v", err)
	}

	got := store.rebuildCountForTest()
	// Allow 1-2: concurrent stale reads share one rebuild. If the Goroutine
	// scheduler had one straggler that arrived after rebuild 1 finished,
	// a second rebuild can legitimately fire. Upper bound is what matters —
	// not 100.
	if got < 1 || got > 2 {
		t.Errorf("expected 1-2 rebuilds (coalesced), got %d", got)
	}
}

// TestStoreGetInt verifies the typed GetInt wrapper for registered integer settings.
func TestStoreGetInt(t *testing.T) {
	// Default value "50" is parseable as int.
	s := newTestStore(t)
	got, err := s.GetInt("library.user_map_layer_limit")
	if err != nil {
		t.Fatalf("GetInt with default: unexpected error: %v", err)
	}
	if got != 50 {
		t.Errorf("GetInt with default: expected 50, got %d", got)
	}

	// Env override with non-integer value is rejected during cache build and falls back to default.
	t.Setenv("LIBRARY_USER_MAP_LAYER_LIMIT", "not-a-number")
	s2 := newTestStore(t)
	got, err = s2.GetInt("library.user_map_layer_limit")
	if err != nil {
		t.Fatalf("GetInt with invalid env fallback: unexpected error: %v", err)
	}
	if got != 50 {
		t.Errorf("GetInt with invalid env fallback: expected 50, got %d", got)
	}

	// Unknown key has empty value — must return an error.
	_, err = s.GetInt("nonexistent.key")
	if err == nil {
		t.Error("GetInt with unknown key: expected error, got nil")
	}
}

// TestNewStoreForTestNeverRefreshes pins that an in-memory test store never
// starts a background rebuild: it has no DB, so a rebuild would panic.
func TestNewStoreForTestNeverRefreshes(t *testing.T) {
	s := NewStoreForTest(map[string]string{"app.name": "Test"})
	s.setLastLoadForTest(time.Now().Add(-time.Hour))
	if got := s.Get("app.name").Value; got != "Test" {
		t.Fatalf("Get = %q, want Test", got)
	}
	time.Sleep(50 * time.Millisecond)
	if n := s.rebuildCountForTest(); n != 0 {
		t.Errorf("rebuilds = %d, want 0", n)
	}
}

// TestCachedSettingNamesLockingEnvVar checks that a locked setting carries
// the name of the variable that locks it, also for a legacy name, and that
// the admin settings JSON exposes it as env_var.
func TestCachedSettingNamesLockingEnvVar(t *testing.T) {
	for _, tc := range []struct{ name, appURL, frontendURL, want string }{
		{"APP_URL", "https://env.example.test", "", "APP_URL"},
		{"FRONTEND_URL", "", "https://legacy.example.test", "FRONTEND_URL"},
		{"both", "https://env.example.test", "https://legacy.example.test", "APP_URL"},
		{"none", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APP_URL", tc.appURL)
			t.Setenv("APP_URL_FILE", "")
			t.Setenv("FRONTEND_URL", tc.frontendURL)
			cs := newTestStore(t).Get("app.url")
			if cs.EnvVar != tc.want {
				t.Errorf("EnvVar = %q, want %q", cs.EnvVar, tc.want)
			}
			raw, err := json.Marshal(cs)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && !strings.Contains(string(raw), `"env_var":"`+tc.want+`"`) {
				t.Errorf("JSON %s, want env_var %q", raw, tc.want)
			}
			if tc.want == "" && strings.Contains(string(raw), "env_var") {
				t.Errorf("JSON %s has env_var for an unlocked setting", raw)
			}
		})
	}
}

// TestSettingsStoreFallbackGivesWayToStoredValues checks that a store that
// started from env values and defaults (startup load failed) takes the
// stored value once a later load succeeds.
func TestSettingsStoreFallbackGivesWayToStoredValues(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	pool := settingsTestPool(t)
	store := newTestSettingsStore(t, pool)
	setSetting(t, pool, "smtp.host", "mail.example.test")

	// The state NewSettingsStore leaves after a failed startup load.
	fallback := store.resolveRows(nil)
	store.mu.Lock()
	store.cache = fallback
	store.lastLoad = time.Time{}
	store.mu.Unlock()
	if got := store.Get("smtp.host"); got.Source != "default" {
		t.Fatalf("before the load: smtp.host = %+v, want the default", got)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		got := store.Get("smtp.host")
		if got.Value == "mail.example.test" && got.Source == "db" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("smtp.host = %+v, want the stored value", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestNewSettingsStoreFallsBackToEnvWhenLoadFails checks that a failed
// startup load still applies environment values and defaults, and leaves
// lastLoad zero, so that the cache counts as stale.
func TestNewSettingsStoreFallsBackToEnvWhenLoadFails(t *testing.T) {
	t.Setenv("APP_URL", "https://env.example.test")
	t.Setenv("APP_URL_FILE", "")
	// Nothing listens on port 1: every query fails.
	pool, err := pgxpool.New(context.Background(), "postgres://unused:unused@127.0.0.1:1/unused?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	store := NewSettingsStore(&database.DB{Pool: pool}, nil, "local")
	store.mu.RLock()
	appURL, smtpPort, lastLoad := store.cache["app.url"], store.cache["smtp.port"], store.lastLoad
	store.mu.RUnlock()

	if appURL.Value != "https://env.example.test" || appURL.Source != "env" || !appURL.Locked {
		t.Errorf("app.url = %+v, want the APP_URL value, locked", appURL)
	}
	if smtpPort.Value != "587" || smtpPort.Source != "default" {
		t.Errorf("smtp.port = %+v, want the default", smtpPort)
	}
	if !lastLoad.IsZero() {
		t.Errorf("lastLoad = %v, want zero so that the cache counts as stale", lastLoad)
	}
}

// TestSettingsStoreStaleGetsStartOneRebuild checks that stale reads while a
// rebuild is in flight neither start another rebuild nor leave goroutines
// waiting for the running one. The rebuild is held in flight by a lock on
// server_settings.
func TestSettingsStoreStaleGetsStartOneRebuild(t *testing.T) {
	pool := settingsTestPool(t)
	ctx := context.Background()
	store := newTestSettingsStore(t, pool)
	// The rebuild has to outlast the whole test, however slow the runner.
	store.loadTimeout = time.Hour

	locker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = locker.Rollback(ctx)
		}
	}
	t.Cleanup(release)
	if _, err := locker.Exec(ctx, `LOCK TABLE server_settings IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	store.setLastLoadForTest(time.Now().Add(-time.Hour))
	baseline := store.rebuildCountForTest()
	_ = store.Get("smtp.host")
	if err := store.waitForRebuildAfterForTest(baseline, 2*time.Second); err != nil {
		t.Fatalf("rebuild did not start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE relation = 'server_settings'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rebuild never waited for the table lock")
		}
		time.Sleep(10 * time.Millisecond)
	}

	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() { _ = store.Get("smtp.host") })
	}
	wg.Wait()
	if grown := runtime.NumGoroutine() - before; grown > 20 {
		t.Errorf("%d goroutines left behind by 200 stale reads during a rebuild", grown)
	}

	release()
	deadline = time.Now().Add(5 * time.Second)
	for {
		store.mu.RLock()
		fresh := time.Since(store.lastLoad) < time.Minute
		store.mu.RUnlock()
		if fresh {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rebuild did not finish after the lock was released")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := store.rebuildCountForTest() - baseline; n != 1 {
		t.Errorf("rebuilds = %d, want 1", n)
	}
}

// TestSettingsStoreWaitsAfterFailedLoad checks that stale reads start no
// load within failedLoadBackoff after a failed one, and one load after it.
func TestSettingsStoreWaitsAfterFailedLoad(t *testing.T) {
	t.Setenv("LIBRARY_SETTINGS_TTL_SECONDS", "")
	// Nothing listens on port 1: every load fails at once.
	pool, err := pgxpool.New(context.Background(), "postgres://unused:unused@127.0.0.1:1/unused?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewSettingsStore(&database.DB{Pool: pool}, nil, "local")

	readFor := func(d time.Duration) {
		for end := time.Now().Add(d); time.Now().Before(end); {
			_ = store.Get("smtp.host")
			time.Sleep(time.Millisecond)
		}
	}

	// The failed startup load opened the backoff window.
	readFor(300 * time.Millisecond)
	if n := store.rebuildCountForTest(); n != 0 {
		t.Fatalf("%d rebuilds started within the backoff after the startup load failed, want 0", n)
	}

	// Once the window has passed, a stale read starts one load. It fails
	// too, and opens the next window.
	store.lastFailure.Store(time.Now().Add(-time.Minute).UnixNano())
	_ = store.Get("smtp.host")
	if err := store.waitForRebuildDoneAfterForTest(0, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	readFor(300 * time.Millisecond)
	if n := store.rebuildCountForTest(); n != 1 {
		t.Errorf("rebuilds = %d, want 1", n)
	}
}

// TestSettingsStoreRebuildDoesNotOverwriteNewerReload checks that a
// background rebuild that read the table before a Put committed cannot
// store its older rows over the reload that the Put started afterwards.
func TestSettingsStoreRebuildDoesNotOverwriteNewerReload(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_HOST_FILE", "")
	pool := settingsTestPool(t)
	ctx := context.Background()
	setSetting(t, pool, "smtp.host", "old.example.test")
	store := newTestSettingsStore(t, pool)

	// Hold the first load (the rebuild) after it has read the table.
	readDone, proceed := make(chan struct{}), make(chan struct{})
	var loads atomic.Int32
	store.afterLoadReadForTest = func() {
		if loads.Add(1) == 1 {
			close(readDone)
			<-proceed
		}
	}
	released := false
	release := func() {
		if !released {
			released = true
			close(proceed)
		}
	}
	t.Cleanup(release)

	store.setLastLoadForTest(time.Now().Add(-time.Hour))
	baseline := store.rebuildCountForTest()
	_ = store.Get("smtp.host")
	select {
	case <-readDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the rebuild did not read the table")
	}

	putDone := make(chan error, 1)
	go func() {
		v := "new.example.test"
		_, err := store.Put(ctx, map[string]*string{"smtp.host": &v}, "")
		putDone <- err
	}()
	// Without serialised loads the Put finishes here, reload included.
	var putErr error
	finished := false
	select {
	case putErr = <-putDone:
		finished = true
	case <-time.After(500 * time.Millisecond):
	}
	release()
	if !finished {
		select {
		case putErr = <-putDone:
		case <-time.After(5 * time.Second):
			t.Fatal("Put did not finish after the rebuild was released")
		}
	}
	if putErr != nil {
		t.Fatal(putErr)
	}
	if err := store.waitForRebuildDoneAfterForTest(baseline, 5*time.Second); err != nil {
		t.Fatal(err)
	}

	if got := store.Get("smtp.host").Value; got != "new.example.test" {
		t.Errorf("smtp.host = %q after Put, want new.example.test", got)
	}
}
