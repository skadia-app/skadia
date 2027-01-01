package main

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/handler"
)

func TestCommandExitCodesWithoutDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"migrate-storage", []string{"-help"}, 0},
		{"migrate-storage", []string{"-target=unknown"}, 1},
		{"migrate-storage", []string{"-target=s3", "-batch-size=0"}, 1},
		{"migrate-storage", []string{"-target=local", "-workers=-1"}, 1},
		{"repair-registry", nil, 1},
		{"ensure-osm-indexes", []string{"-print-sql"}, 0},
		{"ensure-osm-indexes", []string{"-unknown"}, 2},
		{"repair-activity-formats", []string{"-user=invalid"}, 1},
		{"geodata-adopt", nil, 2},
		{"build-coverage", []string{"-workers=invalid"}, 2},
		{"brouter-segments", []string{"-help"}, 0},
		{"brouter-segments", nil, 2},
		{"brouter-segments", []string{"nowhere"}, 2},
		{"brouter-segments", []string{"alps", "dach"}, 2},
		{"brouter-segments", []string{"alps"}, 1},
		{"import", nil, 1},
		{"setup", []string{"-help"}, 0},
		{"setup", []string{"now"}, 2},
		{"setup", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Both an unknown command and a recognized command with
			// invalid flags can return status 2.
			if apiCommands[tc.name] == nil {
				t.Fatal("missing command handler")
			}
			args := append([]string{tc.name}, tc.args...)
			got := runAPI(args, func() { t.Fatal("command started the server") })
			if got != tc.want {
				t.Fatalf("exit code = %d, want %d", got, tc.want)
			}
		})
	}
}

// Trying again does not help in a container that only has the logins of the server.
func TestEnsureOSMIndexesWithoutSetupLogin(t *testing.T) {
	const server = "postgres://skadia_api_synthetic:synthetic@127.0.0.1:1/synthetic"
	t.Setenv("DATABASE_URL", server)
	t.Setenv("API_DATABASE_URL", server)
	t.Setenv("MAPWORK_DATABASE_URL", "postgres://skadia_mapwork_synthetic:synthetic@127.0.0.1:1/synthetic")
	t.Setenv("ML_DATABASE_URL", "")
	t.Setenv("SKADIA_ACCOUNT_MODE", "strict")
	if out := storageCLIRejection(t, runEnsureOSMIndexesCLI, nil); !strings.Contains(out, database.ErrNoSetupLogin.Error()) {
		t.Error(out)
	}
}

func TestOnlyBareInvocationStartsServer(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantCode   int
		wantStarts int
	}{
		{nil, 0, 1},
		{[]string{""}, 2, 0},
		{[]string{"repair-regsitry", "-dry-run"}, 2, 0},
		{[]string{"--unknown"}, 2, 0},
		{[]string{"--help"}, 0, 0},
		{[]string{"-h"}, 0, 0},
	} {
		starts := 0
		code := runAPI(tc.args, func() { starts++ })
		if code != tc.wantCode || starts != tc.wantStarts {
			t.Errorf("args %q: exit code %d, server starts %d, want %d and %d", tc.args, code, starts, tc.wantCode, tc.wantStarts)
		}
	}
}

func TestStorageBackendsKeepOptionalStorageAndBucketRouting(t *testing.T) {
	cfg := &config.Config{
		LibraryBasePath:  t.TempDir(),
		S3Bucket:         "default",
		S3BucketActivity: "activities",
		S3BucketMedia:    "media",
	}
	backends := newStorageBackends(cfg)
	store := backends.store(nil, cfg, "local", nil)
	if backends.local == nil || backends.s3 != nil || store.S3Configured() {
		t.Fatal("local-only configuration must leave the remote backend nil")
	}
	for kind, want := range map[string]string{"activity": "activities", "document": "media", "route": "default"} {
		if got := store.BucketFor(kind); got != want {
			t.Errorf("bucket for %s = %q, want %q", kind, got, want)
		}
	}
}

func TestStorageReconcileOverride(t *testing.T) {
	for _, allow := range []bool{false, true} {
		cfg := &config.Config{LibraryBasePath: t.TempDir(), S3ExportsPrefix: "outgoing/files", S3ImportsPrefix: "incoming/files", AllowStorageMismatch: allow, StorageBackend: "local", MLCallbackSecret: "test", Database: config.DatabaseLogins{Maps: "postgres://maps"}}
		backends := newStorageBackends(cfg)
		store := backends.store(nil, cfg, "local", nil)
		h := &handler.Handler{DB: &database.DB{}, Config: newHandlerConfig(cfg, backends, store)}
		if h.Config.MapDatabaseURL != cfg.Database.Maps {
			t.Fatal("the map tools did not get their login")
		}
		if !store.LibraryDirs.Reserved("outgoing") || !store.LibraryDirs.Reserved("incoming") || store.AllowStorageMismatch != allow {
			t.Fatal("library cleanup did not inherit storage settings")
		}
		if h.NewStorageReconcileJob().KeepMissing != allow {
			t.Fatalf("reconcile did not inherit override %t", allow)
		}
	}
}
