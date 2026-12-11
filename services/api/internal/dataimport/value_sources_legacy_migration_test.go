package dataimport

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The legacy-source conversion applies to archives written before the
// migration that converts the flags. finalize-migration.sh renumbers
// migration files but does not touch this constant, so pin it to the file.
func TestLegacyValueSourcesMaxMigrationMatchesMigrationFile(t *testing.T) {
	const suffix = "_value_plausibility_legacy_sources.up.sql"
	// The directory is the one embedded by internal/migrate (go:embed
	// migrations/*.up.sql); migrate exposes no exported listing.
	dir := filepath.Join("..", "migrate", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}
	var versions []int64
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, suffix) {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimSuffix(name, suffix), 10, 64)
		if err != nil {
			t.Fatalf("parse version of %s: %v", name, err)
		}
		versions = append(versions, v)
	}
	if len(versions) != 1 {
		t.Fatalf("want exactly one *%s, got %d", suffix, len(versions))
	}
	if want := versions[0] - 1; legacyValueSourcesMaxMigration != want {
		t.Fatalf("legacyValueSourcesMaxMigration = %d, want %d (migration %d minus 1)",
			legacyValueSourcesMaxMigration, want, versions[0])
	}
}
