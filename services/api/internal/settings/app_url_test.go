package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setAppURLEnv sets APP_URL and FRONTEND_URL ("" reads as not set) and
// empties APP_URL_FILE, so that the environment of the test run cannot leak
// in.
func setAppURLEnv(t *testing.T, appURL, frontendURL string) {
	t.Helper()
	t.Setenv("APP_URL", appURL)
	t.Setenv("APP_URL_FILE", "")
	t.Setenv("FRONTEND_URL", frontendURL)
}

// TestAppURLResolution pins how app.url is resolved from APP_URL, the legacy
// FRONTEND_URL, the stored row and the default.
func TestAppURLResolution(t *testing.T) {
	cases := []struct {
		name        string
		appURL      string
		frontendURL string
		stored      string // "" = no row
		wantValue   string
		wantSource  string
		wantLocked  bool
	}{
		{"default", "", "", "", "http://localhost:5173", "default", false},
		{"stored row", "", "", "https://stored.example.test", "https://stored.example.test", "db", false},
		{"APP_URL", "https://env.example.test", "", "", "https://env.example.test", "env", true},
		{"APP_URL over stored row", "https://env.example.test", "", "http://stored.example.test", "https://env.example.test", "env", true},
		{"FRONTEND_URL without APP_URL", "", "https://legacy.example.test", "", "https://legacy.example.test", "env", true},
		{"FRONTEND_URL over stored row", "", "https://legacy.example.test", "http://stored.example.test", "https://legacy.example.test", "env", true},
		{"APP_URL over FRONTEND_URL", "http://env.example.test", "https://legacy.example.test", "", "http://env.example.test", "env", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setAppURLEnv(t, tc.appURL, tc.frontendURL)
			rows := map[string]struct {
				raw       string
				encrypted bool
			}{}
			if tc.stored != "" {
				rows["app.url"] = struct {
					raw       string
					encrypted bool
				}{tc.stored, false}
			}
			got, err := (&SettingsStore{}).buildCachedSetting(KeysByKey["app.url"], rows)
			if err != nil {
				t.Fatalf("buildCachedSetting: %v", err)
			}
			if got.Value != tc.wantValue || got.Source != tc.wantSource || got.Locked != tc.wantLocked {
				t.Errorf("got value=%q source=%q locked=%v, want %q %q %v",
					got.Value, got.Source, got.Locked, tc.wantValue, tc.wantSource, tc.wantLocked)
			}
		})
	}
}

// TestAppURLFrontendURLFileIgnored pins that the legacy name has no _FILE
// variant: FRONTEND_URL_FILE does not set app.url.
func TestAppURLFrontendURLFileIgnored(t *testing.T) {
	setAppURLEnv(t, "", "")
	path := filepath.Join(t.TempDir(), "frontend_url")
	if err := os.WriteFile(path, []byte("https://file.example.test"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FRONTEND_URL_FILE", path)
	got, err := (&SettingsStore{}).buildCachedSetting(KeysByKey["app.url"], nil)
	if err != nil {
		t.Fatalf("buildCachedSetting: %v", err)
	}
	if got.Value != "http://localhost:5173" || got.Source != "default" {
		t.Errorf("got value=%q source=%q, want the default", got.Value, got.Source)
	}
}

// TestAppURLInvalidEnvValue pins that an invalid FRONTEND_URL is treated
// like an invalid APP_URL: the key does not resolve, even with a stored row.
func TestAppURLInvalidEnvValue(t *testing.T) {
	rows := map[string]struct {
		raw       string
		encrypted bool
	}{"app.url": {"https://stored.example.test", false}}
	for _, tc := range []struct{ name, appURL, frontendURL string }{
		{"APP_URL without scheme", "app.example.test", ""},
		{"FRONTEND_URL without scheme", "", "app.example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAppURLEnv(t, tc.appURL, tc.frontendURL)
			if got, err := (&SettingsStore{}).buildCachedSetting(KeysByKey["app.url"], rows); err == nil {
				t.Errorf("resolved to value=%q source=%q, want a validation error", got.Value, got.Source)
			}
		})
	}
}

// TestEnvOverrideLegacyOnly checks that legacy names are read even for a key
// without a current EnvVar.
func TestEnvOverrideLegacyOnly(t *testing.T) {
	t.Setenv("SKADIA_TEST_LEGACY_ONLY", "legacy-value")
	name, value := envOverride(KeyDef{Key: "test.legacy", LegacyEnvVars: []string{"SKADIA_TEST_LEGACY_ONLY"}})
	if name != "SKADIA_TEST_LEGACY_ONLY" || value != "legacy-value" {
		t.Errorf("envOverride = %q, %q", name, value)
	}
}

// TestEnvOverrideNamesFileVariant checks that a value read from the _FILE
// variant is reported under that name, and the plain name otherwise.
func TestEnvOverrideNamesFileVariant(t *testing.T) {
	kd := KeyDef{Key: "test.secret", EnvVar: "SKADIA_TEST_SECRET"}
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SKADIA_TEST_SECRET", "plain")
	t.Setenv("SKADIA_TEST_SECRET_FILE", "")
	if name, value := envOverride(kd); name != "SKADIA_TEST_SECRET" || value != "plain" {
		t.Errorf("plain: envOverride = %q, %q", name, value)
	}

	t.Setenv("SKADIA_TEST_SECRET_FILE", path)
	if name, value := envOverride(kd); name != "SKADIA_TEST_SECRET_FILE" || value != "from-file" {
		t.Errorf("file: envOverride = %q, %q", name, value)
	}
}

// TestAppURLLockNamesAppURL checks that the refusal names APP_URL whenever
// it is set, also next to FRONTEND_URL.
func TestAppURLLockNamesAppURL(t *testing.T) {
	for _, frontendURL := range []string{"", "https://legacy.example.test"} {
		t.Run("FRONTEND_URL="+frontendURL, func(t *testing.T) {
			setAppURLEnv(t, "https://env.example.test", frontendURL)
			v := "https://other.example.test"
			_, err := newTestStore(t).Put(t.Context(), map[string]*string{"app.url": &v}, "")
			if err == nil || !strings.Contains(err.Error(), `"APP_URL"`) {
				t.Errorf("error %v does not name APP_URL", err)
			}
		})
	}
}

// TestAppURLLockedByFrontendURL checks that an admin cannot change app.url
// while FRONTEND_URL sets it, and that the refusal names that variable.
func TestAppURLLockedByFrontendURL(t *testing.T) {
	setAppURLEnv(t, "", "https://legacy.example.test")
	s := newTestStore(t)
	v := "https://other.example.test"
	_, err := s.Put(t.Context(), map[string]*string{"app.url": &v}, "")
	if err == nil {
		t.Fatal("Put succeeded on a setting locked by FRONTEND_URL")
	}
	if !strings.Contains(err.Error(), `"FRONTEND_URL"`) {
		t.Errorf("error %q does not name FRONTEND_URL", err)
	}
}

func TestAppURLIsHTTPS(t *testing.T) {
	cases := []struct {
		name  string
		store *SettingsStore
		want  bool
	}{
		{"https", NewStoreForTest(map[string]string{"app.url": "https://app.example.test"}), true},
		{"http", NewStoreForTest(map[string]string{"app.url": "http://app.example.test"}), false},
		{"https only in the host part", NewStoreForTest(map[string]string{"app.url": "http://https.example.test"}), false},
		{"no store", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.store.AppURLIsHTTPS(); got != tc.want {
				t.Errorf("AppURLIsHTTPS = %v, want %v", got, tc.want)
			}
		})
	}
}
