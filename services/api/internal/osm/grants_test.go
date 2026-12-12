package osm

import (
	"context"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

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

	database := pool.Config().ConnConfig.Database
	roles := []string{dbrole.ForDatabase(dbrole.Readonly, database), dbrole.ForDatabase(dbrole.Tiles, database), dbrole.ForDatabase(dbrole.SQLAgent, database)}
	if _, err := tx.Exec(ctx, "REVOKE SELECT ON osm_pois FROM "+strings.Join(roles, ", ")); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for _, stmt := range osmTableGrantStmts("osm_pois", database) {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	for _, role := range roles {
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
	database := pool.Config().ConnConfig.Database
	readonly := dbrole.ForDatabase(dbrole.Readonly, database)
	tiles := dbrole.ForDatabase(dbrole.Tiles, database)
	for _, stmt := range []string{
		"CREATE TABLE " + table + " (id bigint)",
		"GRANT SELECT ON " + table + " TO " + readonly,
		"GRANT SELECT ON " + table + " TO " + tiles,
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

	for _, role := range []string{readonly, tiles} {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT has_table_privilege($1::name, $2::text, 'SELECT')`, role, table).Scan(&ok); err != nil {
			t.Fatalf("check %s: %v", role, err)
		}
		if !ok {
			t.Errorf("%s lost SELECT on %s after drop and rename", role, table)
		}
	}
}
