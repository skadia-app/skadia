package settings

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvFileProvenanceWithIdenticalValue(t *testing.T) {
	setAppURLEnv(t, "https://app.example.test", "")
	path := filepath.Join(t.TempDir(), "app-url")
	if err := os.WriteFile(path, []byte("https://app.example.test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_URL_FILE", path)
	got := (&SettingsStore{}).resolveRows(nil)["app.url"]
	if got.EnvVar != "APP_URL_FILE" || !got.Locked {
		t.Fatalf("provenance=%+v", got)
	}
	// Empty or unreadable files retain the documented direct-variable fallback.
	for _, path := range []string{filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "empty")} {
		if strings.HasSuffix(path, "empty") {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("APP_URL_FILE", path)
		if name, _ := envOverride(KeysByKey["app.url"]); name != "APP_URL" {
			t.Fatalf("fallback=%q", name)
		}
	}
}

func TestInvalidAppURLEnvStaysLocked(t *testing.T) {
	for _, name := range []string{"APP_URL", "FRONTEND_URL", "APP_URL_FILE"} {
		t.Run(name, func(t *testing.T) {
			setAppURLEnv(t, "", "")
			if name == "APP_URL_FILE" {
				path := filepath.Join(t.TempDir(), "app-url")
				if err := os.WriteFile(path, []byte("not-a-url"), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv(name, path)
			} else {
				t.Setenv(name, "not-a-url")
			}
			store := &SettingsStore{}
			store.cache = store.resolveRows(nil)
			got := store.Get("app.url")
			if !got.Locked || !got.Invalid || got.Source != "env" || got.EnvVar != name {
				t.Fatalf("metadata=%+v", got)
			}
			v := "http://localhost:8080"
			if err := validateKeys(map[string]*string{"app.url": &v}, store.cache, false); !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), name) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestUnresolvedEnvFileDoesNotBecomeInstallationDefault(t *testing.T) {
	for _, key := range []string{"app.url", "auth.api_keys_enabled", "registration.mode"} {
		t.Run(key, func(t *testing.T) {
			kd := KeysByKey[key]
			t.Setenv(kd.EnvVar, "")
			t.Setenv("FRONTEND_URL", "")
			for _, empty := range []bool{false, true} {
				path := filepath.Join(t.TempDir(), "setting")
				if empty {
					if err := os.WriteFile(path, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv(kd.EnvVar+"_FILE", path)
				store := &SettingsStore{}
				store.cache = store.resolveRows(nil)
				got := store.Get(key)
				if !got.Invalid || !got.Locked || got.EnvVar != kd.EnvVar+"_FILE" {
					t.Fatalf("unresolved override was trusted: %+v", got)
				}
				if key == "app.url" && !store.AppURLRequiresSecureCookies() {
					t.Fatal("unresolved URL must require secure cookies")
				}
				if key == "auth.api_keys_enabled" && got.Value != "false" {
					t.Fatal("unresolved permission must stay disabled")
				}
			}
			t.Setenv(kd.EnvVar, kd.Default)
			got := (&SettingsStore{}).resolveRows(nil)[key]
			if got.Invalid || got.EnvVar != kd.EnvVar || got.Value != kd.Default {
				t.Fatalf("valid direct fallback not preserved: %+v", got)
			}
		})
	}
}
