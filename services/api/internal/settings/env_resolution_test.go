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
			if err := validateKeys(map[string]*string{"app.url": &v}, func(key string) bool { return store.cache[key].Locked }, ""); !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), name) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}
