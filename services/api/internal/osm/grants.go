package osm

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// If repair cannot read the original grants, restore only the explicitly
// configured roles. The region log is readable but is not an import table.
func osmTableGrantStmts(table, database string) []string {
	grant := func(base string) string {
		return "GRANT SELECT ON " + table + " TO " + pgx.Identifier{dbrole.ForDatabase(base, database)}.Sanitize()
	}
	if table == "osm_import_regions" {
		return []string{grant(dbrole.Readonly), grant(dbrole.SQLAgent)}
	}
	var stmts []string
	for _, entry := range osmtables.All() {
		if entry.Name != table {
			continue
		}
		if entry.RepairReadonly {
			stmts = append(stmts, grant(dbrole.Readonly))
		}
		if entry.TileServer {
			stmts = append(stmts, grant(dbrole.Tiles))
		}
		if entry.SQLAgent {
			stmts = append(stmts, grant(dbrole.SQLAgent))
		}
		break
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
	return replacementGrants(ctx, db, table, table)
}

func replacementGrants(ctx context.Context, db sqlQueryExecer, table, replacement string) ([]string, error) {
	rows, err := db.Query(ctx, `
		WITH grants AS (
			SELECT c.relowner, '' AS col, c.relacl AS acl FROM pg_class c WHERE c.oid = $1::text::regclass
			UNION ALL
			SELECT c.relowner, format(' (%I)', att.attname), att.attacl
			FROM pg_class c JOIN pg_attribute att ON att.attrelid=c.oid
			WHERE c.oid=$1::text::regclass AND att.attacl IS NOT NULL AND NOT att.attisdropped
		)
		SELECT format('GRANT %s ON %s TO %s%s',
		              a.privilege_type || g.col, $2::text,
		              CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(pg_get_userbyid(a.grantee)) END,
		              CASE WHEN a.is_grantable THEN ' WITH GRANT OPTION' ELSE '' END)
		FROM grants g, aclexplode(g.acl) a
		WHERE a.grantee <> g.relowner
		ORDER BY 1`, table, replacement)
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
