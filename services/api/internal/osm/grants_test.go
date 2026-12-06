package osm

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestPostImportStatementsRestoreTileServerGrant(t *testing.T) {
	flat := func(categories ...string) []string {
		var out []string
		for _, group := range buildParallelIndexGroups(categories) {
			out = append(out, group...)
		}
		return out
	}
	hasTilesGrant := func(stmts []string, table string) bool {
		return slices.ContainsFunc(stmts, func(s string) bool {
			return strings.Contains(s, "GRANT SELECT ON "+table+" TO "+database.TilesRoleName)
		})
	}

	summits := flat("summits")
	if !slices.Contains(summits, "GRANT SELECT ON osm_pois TO skadia_readonly") {
		t.Errorf("summits import does not restore the readonly grant on osm_pois: %v", summits)
	}
	if !hasTilesGrant(summits, "osm_pois") {
		t.Errorf("summits import does not restore the tile server grant on osm_pois: %v", summits)
	}
	if ways := flat("ways"); hasTilesGrant(ways, "osm_ways") {
		t.Errorf("ways import grants the tile server osm_ways, which is no tile source: %v", ways)
	}
}

// TestTileServerOSMTablesMatchMartinConfig keeps tileServerOSMTables in step
// with the table sources the tile server publishes.
func TestTileServerOSMTablesMatchMartinConfig(t *testing.T) {
	const martinConfig = "../../../martin/config.yaml"
	raw, err := os.ReadFile(martinConfig)
	if err != nil {
		t.Fatalf("read %s: %v", martinConfig, err)
	}
	var cfg struct {
		Postgres struct {
			Tables map[string]struct {
				Table string `yaml:"table"`
			} `yaml:"tables"`
		} `yaml:"postgres"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse %s: %v", martinConfig, err)
	}
	configured := map[string]bool{}
	for _, src := range cfg.Postgres.Tables {
		configured[src.Table] = true
	}
	for table := range configured {
		if strings.HasPrefix(table, "osm_") && !tileServerOSMTables[table] {
			t.Errorf("tile source table %s is missing from tileServerOSMTables", table)
		}
	}
	for table := range tileServerOSMTables {
		if !configured[table] {
			t.Errorf("tileServerOSMTables lists %s, which is no tile source", table)
		}
	}
}

// TestOSMTableGrantStmtsRestoreTileServerGrant runs the post-import grant
// statements for osm_pois after its grants were lost, inside a rolled-back
// transaction.
func TestOSMTableGrantStmtsRestoreTileServerGrant(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "REVOKE SELECT ON osm_pois FROM skadia_readonly, "+database.TilesRoleName); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for _, stmt := range osmTableGrantStmts("osm_pois") {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	for _, role := range []string{"skadia_readonly", database.TilesRoleName} {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, 'osm_pois', 'SELECT')`, role).Scan(&ok); err != nil {
			t.Fatalf("check %s: %v", role, err)
		}
		if !ok {
			t.Errorf("%s has no SELECT on osm_pois after the post-import grants", role)
		}
	}
}

// TestTableGrantStmtsSurviveDropAndRecreate covers the DROP + RENAME repair
// fallback: grants read before the drop are applied to the new table.
func TestTableGrantStmtsSurviveDropAndRecreate(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const table = "osm_grant_probe"
	for _, stmt := range []string{
		"CREATE TABLE " + table + " (id bigint)",
		"GRANT SELECT ON " + table + " TO skadia_readonly",
		"GRANT SELECT ON " + table + " TO " + database.TilesRoleName,
		"CREATE TABLE " + table + "_repair AS SELECT * FROM " + table,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	grants, err := tableGrantStmts(ctx, tx, table)
	if err != nil {
		t.Fatalf("tableGrantStmts: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("grants = %v, want the two SELECT grants", grants)
	}
	for _, stmt := range []string{"DROP TABLE " + table, "ALTER TABLE " + table + "_repair RENAME TO " + table} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	applyGrantStmts(ctx, tx, table, grants)

	for _, role := range []string{"skadia_readonly", database.TilesRoleName} {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, $2::text, 'SELECT')`, role, table).Scan(&ok); err != nil {
			t.Fatalf("check %s: %v", role, err)
		}
		if !ok {
			t.Errorf("%s lost SELECT on %s after drop and rename", role, table)
		}
	}
}
