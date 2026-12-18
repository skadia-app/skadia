package settings

import "testing"

func TestAppURLDestinationRequiresTrustedSnapshot(t *testing.T) {
	for _, cs := range []CachedSetting{
		{}, {Value: "http://localhost:5173", Source: "default", Unavailable: true},
		{Value: "https://app.example.test", Source: "db", Invalid: true},
		{Value: "http://localhost:5173", Source: "env", Invalid: true},
		{Value: "not-a-url", Source: "db"},
	} {
		s := &SettingsStore{cache: map[string]CachedSetting{"app.url": cs}}
		if got, err := s.AppURL(); err == nil || got != "" {
			t.Fatalf("untrusted destination returned: %q, %v", got, err)
		}
	}
}

func TestAppURLDestinationPreservesHealthyInstallations(t *testing.T) {
	for _, source := range []string{"env", "db", "default"} {
		for _, value := range []string{"http://localhost:5173", "http://app.example.test", "https://app.example.test"} {
			s := &SettingsStore{cache: map[string]CachedSetting{"app.url": {Value: value, Source: source}}}
			got, err := s.AppURL()
			if err != nil || got != value {
				t.Fatalf("healthy destination refused: %q, %v", got, err)
			}
		}
	}
}
