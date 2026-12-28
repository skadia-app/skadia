package settings

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestKeepVersionsUnreadableDoesNotUseCachedChoice(t *testing.T) {
	t.Setenv("LIBRARY_KEEP_VERSIONS", "")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	pool := testdb.OpenOwn(t)
	setSetting(t, settingsTestPool(t), keepVersionsKey, "0")
	s := newTestSettingsStore(t, pool)
	if got := s.Get(keepVersionsKey); got.Value != "0" {
		t.Fatal(got)
	}
	pool.Close()
	for _, store := range []*SettingsStore{s, NewSettingsStore(&database.DB{Pool: pool}, nil, "local")} {
		for _, got := range []CachedSetting{store.Get(keepVersionsKey), store.GetAll(t.Context())["library"]["keep_versions"]} {
			if !got.Unavailable || got.Value != "" || got.Locked {
				t.Errorf("unknown setting: %+v", got)
			}
		}
	}
}

func TestKeepVersionsStrictOverride(t *testing.T) {
	t.Setenv("LIBRARY_KEEP_VERSIONS", "0")
	path := filepath.Join(t.TempDir(), "choice")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", path)
	for _, v := range []string{"missing", "", "invalid", "-1\n"} {
		if v != "missing" {
			if err := os.WriteFile(path, []byte(v), 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, got := range []CachedSetting{StoredKeepVersions(t.Context(), nil), (&SettingsStore{}).resolveRows(nil)[keepVersionsKey]} {
			if !got.Locked || got.EnvVar != "LIBRARY_KEEP_VERSIONS_FILE" || got.Source != "env" {
				t.Fatalf("file %q: %+v", v, got)
			}
			if v == "-1\n" {
				if got.Value != "-1" || got.Invalid {
					t.Errorf("valid override: %+v", got)
				}
			} else if !got.Invalid || got.Value != "" {
				t.Errorf("invalid file %q fell through: %+v", v, got)
			}
		}
	}
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	t.Setenv("LIBRARY_KEEP_VERSIONS", "bad")
	if got := StoredKeepVersions(t.Context(), nil); !got.Invalid || !got.Locked || got.Value != "" {
		t.Errorf("invalid variable: %+v", got)
	}
}

func TestKeepVersionsReportsCauseWithoutValues(t *testing.T) {
	var log strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	for _, tc := range []struct {
		override, source, reason string
		err                      error
	}{
		{"private-value", "LIBRARY_KEEP_VERSIONS", "invalid value", nil},
		{"", "db", "invalid value", nil},
		{"", "db", "read failed", errors.New("private-error")},
		{"", "db", "deadline exceeded", context.DeadlineExceeded},
	} {
		t.Setenv("LIBRARY_KEEP_VERSIONS", tc.override)
		log.Reset()
		resolveKeepVersions(KeysByKey[keepVersionsKey], func() (string, bool, error) { return "private-value", false, tc.err })
		msg := log.String()
		if !strings.Contains(msg, keepVersionsKey) || !strings.Contains(msg, tc.source) || !strings.Contains(msg, tc.reason) || strings.Contains(msg, "private-") {
			t.Errorf("expected a safe warning for %s (%s), got %q", tc.source, tc.reason, msg)
		}
	}
}

func TestKeepVersionsMalformedRowCanBeCorrected(t *testing.T) {
	t.Setenv("LIBRARY_KEEP_VERSIONS", "")
	t.Setenv("LIBRARY_KEEP_VERSIONS_FILE", "")
	t.Setenv("MAX_ROUTE_PHOTOS_PER_ROUTE", "")
	t.Setenv("MAX_ROUTE_PHOTOS_PER_ROUTE_FILE", "")
	pool := settingsTestPool(t)
	const limit = "limits.max_route_photos_per_route"
	setSetting(t, pool, limit, "10")
	setSetting(t, pool, keepVersionsKey, "0")
	if _, err := pool.Exec(t.Context(), `UPDATE server_settings SET encrypted=true WHERE key=$1`, keepVersionsKey); err != nil {
		t.Fatal(err)
	}
	s := newTestSettingsStore(t, pool)
	if got := s.Get(keepVersionsKey); got.Value != "" || !got.Invalid || got.Locked {
		t.Fatalf("malformed row: %+v", got)
	}
	if _, err := s.Put(t.Context(), map[string]*string{limit: new("11")}, ""); err != nil {
		t.Fatal(err)
	}
	if s.Get(limit).Value != "11" || !s.Get(keepVersionsKey).Invalid {
		t.Fatal("saving a photo limit must leave the malformed setting unchanged")
	}
	if _, err := s.Put(t.Context(), map[string]*string{keepVersionsKey: new("-1")}, ""); err != nil {
		t.Fatal(err)
	}
	if got := s.Get(keepVersionsKey); got.Value != "-1" || got.Invalid {
		t.Fatal(got)
	}
	t.Setenv("LIBRARY_KEEP_VERSIONS", "1")
	if _, err := s.Put(context.Background(), map[string]*string{keepVersionsKey: nil}, ""); !errors.Is(err, ErrValidation) {
		t.Fatalf("reset despite override: %v", err)
	}
}
