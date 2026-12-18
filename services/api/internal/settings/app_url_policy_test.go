package settings

import "testing"

func TestAppURLCookiePolicyRequiresKnownHTTP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting CachedSetting
		want    bool
	}{
		{"verified http", CachedSetting{Value: "http://app.example.test", Source: "db"}, false},
		{"verified https", CachedSetting{Value: "https://app.example.test", Source: "db"}, true},
		{"healthy installation default", CachedSetting{Value: "http://localhost:5173", Source: "default"}, false},
		{"unavailable stored URL", CachedSetting{Value: "http://localhost:5173", Source: "default", Unavailable: true}, true},
		{"invalid override", CachedSetting{Value: "http://localhost:5173", Source: "env", Invalid: true, Locked: true}, true},
		{"missing snapshot", CachedSetting{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &SettingsStore{cache: map[string]CachedSetting{"app.url": tc.setting}}
			if got := store.AppURLRequiresSecureCookies(); got != tc.want {
				t.Errorf("requires secure=%v, want %v", got, tc.want)
			}
		})
	}
	var absent *SettingsStore
	if !absent.AppURLRequiresSecureCookies() {
		t.Fatal("absent store must not authorize plain HTTP cookies")
	}
}

func TestUnavailableURLAllowsOnlyValidExplicitHTTP(t *testing.T) {
	for _, tc := range []struct {
		env                         string
		wantUnavailable, wantSecure bool
	}{
		{"", true, true}, {"invalid", true, true}, {"http://localhost:8080", false, false}, {"https://app.example.test", false, true},
	} {
		setAppURLEnv(t, tc.env, "")
		store := &SettingsStore{}
		store.cache = store.resolveUnavailable()
		if got := store.cache["app.url"].Unavailable; got != tc.wantUnavailable {
			t.Errorf("env %q: unavailable=%v", tc.env, got)
		}
		if got := store.AppURLRequiresSecureCookies(); got != tc.wantSecure {
			t.Errorf("env %q: requires secure=%v", tc.env, got)
		}
	}
}

func TestInvalidStoredSettingsRemainConservative(t *testing.T) {
	setAppURLEnv(t, "", "")
	for _, key := range []string{"auth.api_keys_enabled", "library.user_can_edit_schemas"} {
		t.Setenv(KeysByKey[key].EnvVar, "")
		t.Setenv(KeysByKey[key].EnvVar+"_FILE", "")
	}
	store := &SettingsStore{}
	store.cache = store.resolveRows(map[string]struct {
		raw       string
		encrypted bool
	}{
		"app.url":                       {"https://", false},
		"auth.api_keys_enabled":         {"invalid", false},
		"library.user_can_edit_schemas": {"invalid", false},
	})
	for _, key := range []string{"auth.api_keys_enabled", "library.user_can_edit_schemas"} {
		got := store.cache[key]
		if got.Value != "false" || !got.Invalid {
			t.Errorf("invalid stored permission %s=%+v", key, got)
		}
	}
	url := store.cache["app.url"]
	if !url.Invalid || !url.Unavailable || !store.AppURLRequiresSecureCookies() {
		t.Fatalf("invalid stored URL treated as known HTTP: %+v", url)
	}
	store.cache = store.resolveRows(map[string]struct {
		raw       string
		encrypted bool
	}{"app.url": {"http://localhost:8080", false}})
	if store.AppURLRequiresSecureCookies() || store.cache["app.url"].Unavailable || store.cache["app.url"].Invalid {
		t.Fatal("valid stored HTTP did not recover")
	}
}
