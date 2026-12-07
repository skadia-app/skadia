package osm

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
)

// tileServerOSMTables are the OSM tables the tile server reads directly as
// table sources (postgres.tables in services/martin/config.yaml). Its role
// gets SELECT on them from the tile-server-role migration and needs it again
// whenever the table is rebuilt.
var tileServerOSMTables = map[string]bool{
	"osm_pois": true,
}

// sqlAgentOSMTables are the public OSM tables whitelisted for the SQL Agent
// (skadia_sql_agent). Their SELECT grants must also be restored after an OSM
// table rebuild so TableWhitelist and DB privileges stay in sync.
var sqlAgentOSMTables = map[string]bool{
	"osm_pois":           true,
	"osm_ways":           true,
	"osm_pistes":         true,
	"osm_glaciers":       true,
	"osm_wetlands":       true,
	"osm_routes":         true,
	"osm_import_regions": true,
}

// osmTableGrantStmts returns the statements that restore the read grants of
// an OSM table after it was recreated (osm2pgsql in create mode, or the
// DROP + RENAME repair fallback), which drops all of its grants. The tile
// server grant is skipped when its role does not exist, for example after the
// tile-server-role migration was rolled back.
func osmTableGrantStmts(table string) []string {
	stmts := []string{"GRANT SELECT ON " + table + " TO skadia_readonly"}
	if tileServerOSMTables[table] {
		stmts = append(stmts, "DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '"+
			dbrole.Tiles+"') THEN GRANT SELECT ON "+table+" TO "+dbrole.Tiles+
			"; END IF; END $$")
	}
	if sqlAgentOSMTables[table] {
		stmts = append(stmts, "DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '"+
			dbrole.SQLAgent+"') THEN GRANT SELECT ON "+table+" TO "+dbrole.SQLAgent+
			"; END IF; END $$")
	}
	return stmts
}

type sqlQueryExecer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// tableGrantStmts returns GRANT statements that reproduce the privileges
// other roles hold on table (its owner's own privileges are implicit). The
// repair fallback reads them before it drops the table and applies them to
// the renamed copy, so every role keeps exactly the access it had.
func tableGrantStmts(ctx context.Context, db sqlQueryExecer, table string) ([]string, error) {
	rows, err := db.Query(ctx, `
		SELECT format('GRANT %s ON %s TO %s%s',
		              a.privilege_type,
		              c.oid::regclass,
		              CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END,
		              CASE WHEN a.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END)
		FROM pg_class c, aclexplode(c.relacl) a
		WHERE c.oid = $1::text::regclass AND a.grantee <> c.relowner
		ORDER BY 1`, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// applyGrantStmts runs grant statements. Failures are logged and do not
// abort the caller, like the other post-import steps.
func applyGrantStmts(ctx context.Context, db sqlQueryExecer, table string, stmts []string) {
	for _, stmt := range stmts {
		if _, err := db.Exec(ctx, stmt); err != nil {
			slog.Warn("osm: restoring table grant failed", "table", table, "stmt", stmt, "error", err)
		}
	}
}
