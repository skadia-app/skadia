package osm

import (
	"context"
	"maps"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// TestTileServerOSMTablesMatchMartinConfig keeps the import grants in step
// with the table sources the tile server publishes. Only osm_pois stays
// readable without being one.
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
	want := map[string]bool{"osm_pois": true}
	for _, src := range cfg.Postgres.Tables {
		if strings.HasPrefix(src.Table, "osm_") {
			want[src.Table] = true
		}
	}
	got := make(map[string]bool)
	for _, table := range osmtables.All() {
		if table.TileServer {
			got[table.Name] = true
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("tile server tables = %v, want %v", got, want)
	}
}

// Exercise the actual repair statements with all three reader roles after
// losing their grants. The transaction rolls every change back.
func TestOSMTableGrantStmtsRestoreReaders(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())

	db := pool.Config().ConnConfig.Database
	readonly := dbrole.ForDatabase(dbrole.Readonly, db)
	tiles := dbrole.ForDatabase(dbrole.Tiles, db)
	agent := dbrole.ForDatabase(dbrole.SQLAgent, db)
	roles := strings.Join([]string{readonly, tiles, agent}, ", ")
	tables := append(osmtables.All(), osmtables.Table{Name: "osm_import_regions", SQLAgent: true})
	for _, table := range tables {
		if _, err := tx.Exec(ctx, "REVOKE SELECT ON "+table.Name+" FROM "+roles); err != nil {
			t.Fatal(err)
		}
		for _, stmt := range osmTableGrantStmts(table.Name, db) {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				t.Fatalf("exec %q: %v", stmt, err)
			}
		}
		// All existing import tables and the region log have always restored
		// the general reader, independently of their initial migration grants.
		for role, want := range map[string]bool{readonly: true, tiles: table.TileServer, agent: table.SQLAgent} {
			// Effective access alone can mask a missing direct grant.
			var effective, direct bool
			if err := tx.QueryRow(ctx, `
				SELECT has_table_privilege($1::name, $2::text, 'SELECT'),
				       EXISTS (SELECT FROM pg_class c, aclexplode(c.relacl) a
				               WHERE c.oid = $2::text::regclass AND a.grantee = $1::name::regrole
				                 AND a.privilege_type = 'SELECT')`, role, table.Name).Scan(&effective, &direct); err != nil {
				t.Fatal(err)
			}
			if effective != want || direct != want {
				t.Errorf("%s SELECT on %s after repair: effective=%v, direct=%v, want %v", role, table.Name, effective, direct, want)
			}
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

func TestOSMTableGrantStmtsUnknownTable(t *testing.T) {
	for _, name := range []string{"osm_unlisted", "staging_example.osm_pois"} {
		if got := osmTableGrantStmts(name, "example"); len(got) != 0 {
			t.Errorf("unexpected grants for %s: %v", name, got)
		}
	}
}
