package main

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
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
		{"repair-registry", nil, 1},
		{"ensure-osm-indexes", []string{"-print-sql"}, 0},
		{"ensure-osm-indexes", []string{"-unknown"}, 2},
		{"repair-activity-formats", []string{"-user=invalid"}, 1},
		{"geodata-adopt", nil, 2},
		{"build-coverage", []string{"-workers=invalid"}, 2},
		{"import", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := lookupCommand(tc.name)
			if run == nil {
				t.Fatal("expected a registered command handler")
			}
			if got := run(tc.args); got != tc.want {
				t.Fatalf("exit code = %d, want %d", got, tc.want)
			}
		})
	}
	if lookupCommand("unknown") != nil {
		t.Fatal("unrecognized command resolved to a handler")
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
