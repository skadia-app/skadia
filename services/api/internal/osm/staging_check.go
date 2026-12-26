package osm

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// Categories control inserts only. Every run creates all Lua tables, even
// the ones with no rows. Derive their shape from the embedded definitions
// so a missing nullable column cannot silently disappear in the intersection
// with the destination. The importer's implicit ID columns vary by shorthand.
var (
	luaTable  = regexp.MustCompile(`osm2pgsql\.define_(\w*?)table\(\s*(?:\{[^'"]*?\bname\s*=\s*)?['"](\w+)['"]`)
	luaColumn = regexp.MustCompile(`\b(?:id_)?column\s*=\s*['"](\w+)['"]`)
)

func stagingColumns() map[string][]string {
	script := string(LuaScript)
	defs := luaTable.FindAllStringSubmatchIndex(script, -1)
	columns := make(map[string][]string, len(defs))
	for i, def := range defs {
		name := script[def[4]:def[5]]
		if kind := script[def[2]:def[3]]; kind != "" {
			columns[name] = append(columns[name], kind+"id")
		}
		end := len(script)
		if i+1 < len(defs) {
			end = defs[i+1][0]
		}
		for _, match := range luaColumn.FindAllStringSubmatch(script[def[1]:end], -1) {
			columns[name] = append(columns[name], match[1])
		}
	}
	return columns
}

// lockStaging runs before the first delete. SHARE also fences truncation,
// cleanup and concurrent writes until this transaction ends.
func lockStaging(ctx context.Context, tx pgx.Tx, schema string) error {
	if !validSchemaRe.MatchString(schema) {
		return fmt.Errorf("invalid staging schema name: %q", schema)
	}
	columns := stagingColumns()
	var names, checks []string
	for _, table := range osmtables.All() {
		if table.Region == osmtables.Junction {
			continue
		}
		cols := columns[table.Name]
		if len(cols) == 0 {
			return fmt.Errorf("no staging definition for %s", table.Name)
		}
		name := schema + "." + table.Name
		names = append(names, name)
		checks = append(checks, "SELECT "+strings.Join(cols, ",")+" FROM "+name+" LIMIT 0")
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE "+strings.Join(names, ",")+" IN SHARE MODE;"+strings.Join(checks, ";")); err != nil {
		return fmt.Errorf("check staging tables: %w", err)
	}
	return nil
}
