package osm

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

var update = flag.Bool("update", false, "rewrite required_indexes.sql from the registry")

// TestRequiredIndexesSQLFile keeps the committed psql script that
// scripts/import-osm.sh runs in step with the registry.
func TestRequiredIndexesSQLFile(t *testing.T) {
	const path = "required_indexes.sql"
	want := RequiredIndexesSQL()
	if *update {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != want {
		t.Errorf("%s is out of date; regenerate with: go test ./internal/osm -run TestRequiredIndexesSQLFile -update", path)
	}
}

// TestRequiredIndexesSQL_NoOpOnMigratedSchema runs the import script's SQL
// against the migrated schema, where every entry is satisfied.
func TestRequiredIndexesSQL_NoOpOnMigratedSchema(t *testing.T) {
	pool := testdb.Open(t)
	if _, err := pool.Exec(context.Background(), RequiredIndexesSQL()); err != nil {
		t.Fatalf("required_indexes.sql failed on the migrated schema: %v", err)
	}
}

func TestRequiredIndexesSQL_BuildsMissingIndexes(t *testing.T) {
	ctx, pool, schema := requiredIndexTestSchema(t)
	if _, err := pool.Exec(ctx, "CREATE INDEX osm_things_geom_idx ON "+schema+".osm_things USING gist (geom) WITH (fillfactor = 100)"); err != nil {
		t.Fatal(err)
	}
	// Duplicate names: the unique entry below warns instead of failing.
	if _, err := pool.Exec(ctx, "INSERT INTO "+schema+".osm_things VALUES (3, 'a', NULL)"); err != nil {
		t.Fatal(err)
	}
	uniqueName := RequiredIndex{Name: "osm_things_name_key", Table: "osm_things", Unique: true, Body: "USING btree (name)"}
	badColumn := RequiredIndex{Name: "osm_things_missing_col_idx", Table: "osm_things", Body: "USING btree (no_such_column)"}
	absent := RequiredIndex{Name: "osm_absent_name_idx", Table: "osm_absent", Body: "USING btree (name)"}
	script := renderRequiredIndexesSQL(schema, []RequiredIndex{testNameIdx, testGeomIdx, testIDIdx, uniqueName, badColumn, absent})
	for range 2 {
		if _, err := pool.Exec(ctx, script); err != nil {
			t.Fatalf("script failed: %v", err)
		}
	}
	for _, ix := range []RequiredIndex{testNameIdx, testIDIdx} {
		if st := testIndexByName(t, ctx, pool, schema, ix.Name); !st.exists || !st.valid {
			t.Errorf("index %s = %+v, want built", ix.Name, st)
		}
	}
	if st := testIndexByName(t, ctx, pool, schema, testGeomIdx.Name); st.exists {
		t.Error("script built a duplicate geometry index")
	}
	if n := testIndexCount(t, ctx, pool, schema, "osm_things"); n != 3 {
		t.Errorf("osm_things has %d indexes, want 3", n)
	}
}

func TestRequiredIndexes_ImportScriptHoldsMaintenanceLock(t *testing.T) {
	raw, err := os.ReadFile("../../../../scripts/import-osm.sh")
	if err != nil {
		t.Fatal(err)
	}
	want := "OSM_INDEX_LOCK_KEY=" + strconv.FormatInt(OSMRequiredIndexesLockKey, 10)
	if !strings.Contains(string(raw), want) {
		t.Errorf("scripts/import-osm.sh does not set %s", want)
	}
}

// TestRequiredIndexesSQL_ThroughPsql runs the generated script the way
// scripts/import-osm.sh does, with ON_ERROR_STOP.
func TestRequiredIndexesSQL_ThroughPsql(t *testing.T) {
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql not available")
	}
	url := testdb.RequireSafeDSN(t)
	ctx, pool, schema := requiredIndexTestSchema(t)
	if _, err := pool.Exec(ctx, "INSERT INTO "+schema+".osm_things VALUES (1, 'dup', NULL)"); err != nil {
		t.Fatal(err)
	}
	noColumn := RequiredIndex{Name: "osm_things_nocol_idx", Table: "osm_things", Body: "USING btree (no_such_column)"}
	trgm := RequiredIndex{Name: "osm_things_name_trgm", Table: "osm_things", Body: "USING gin (name gin_trgm_ops) WHERE (name IS NOT NULL)"}
	file := filepath.Join(t.TempDir(), "required_indexes.sql")
	if err := os.WriteFile(file, []byte(renderRequiredIndexesSQL(schema, []RequiredIndex{testNameIdx, testIDIdx, noColumn, trgm})), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, psql, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-d", url, "-f", file)
	cmd.Env = append(os.Environ(), "PGOPTIONS=-c search_path=pg_catalog")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("psql failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "duplicate values") || !strings.Contains(string(out), "column, type or operator class is missing") {
		t.Errorf("psql output lacks the duplicate warning or the missing-column notice:\n%s", out)
	}
	for _, ix := range []RequiredIndex{testNameIdx, trgm} {
		if st := testIndexByName(t, ctx, pool, schema, ix.Name); !st.exists || !st.valid || st.body != ix.Body {
			t.Errorf("index %s = %+v, want built with body %q", ix.Name, st, ix.Body)
		}
	}
	if st := testIndexByName(t, ctx, pool, schema, testIDIdx.Name); st.exists {
		t.Errorf("unique index over duplicates exists: %+v", st)
	}
}
