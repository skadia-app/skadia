package osm

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Never copy an importer row ID over a sequence or identity default.
// The way version is generated even on older installations.
func commonColumns(ctx context.Context, q querier, schema, table string) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT quote_ident(s.attname)
		FROM pg_attribute s
		JOIN pg_attribute p ON p.attrelid = to_regclass('public.' || $2) AND p.attname = s.attname
		LEFT JOIN pg_attrdef d ON d.adrelid=p.attrelid AND d.adnum=p.attnum
		WHERE s.attrelid=to_regclass(quote_ident($1) || '.' || $2)
		  AND s.attnum>0 AND NOT s.attisdropped AND NOT p.attisdropped
		  AND NOT ($2='osm_ways' AND s.attname='way_id')
		  AND COALESCE(pg_get_expr(d.adbin,d.adrelid),'') NOT LIKE 'nextval(%'
		  AND p.attidentity = ''
		ORDER BY s.attnum`, schema, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// A merge leaves nonmembers at their column defaults. Only precompute
// flags on tables with the same defaults as the projection.
func routeDefaultsMatch(columns []importColumn) bool {
	expected := map[string]string{"is_cycleroute": "false", "is_hikeroute": "false", "cycleroute_network": "", "hikeroute_network": ""}
	for _, col := range columns {
		if def, ok := expected[col.name]; ok && def == col.def {
			delete(expected, col.name)
		}
	}
	return len(expected) == 0
}

// chosenWays selects one row for each way of the file: the ferry before the
// road, otherwise the row read last. It leaves out the ways listed in the
// table same, if any. columns can refer to the row as s.
func chosenWays(schema, columns, same string) string {
	return fmt.Sprintf(`SELECT DISTINCT ON (osm_id) %s FROM %s.osm_ways s
		WHERE %s ORDER BY osm_id, (highway = 'ferry') DESC, ctid DESC`, columns, schema, changedWay("s", same))
}

// changedWay is the condition that the table same, if any, does not list a
// way.
func changedWay(alias, same string) string {
	if same == "" {
		return "true"
	}
	return "NOT EXISTS (SELECT FROM " + same + " k WHERE k.osm_id = " + alias + ".osm_id)"
}

// Keep the target column order with the SELECT used by both load paths. The
// ways listed in the table same are left out.
func wayRows(schema, cols, same string, enrich bool) (string, []string) {
	derived := []string{"length_m"}
	var flags, join string
	if enrich {
		derived = append(derived, "is_cycleroute", "cycleroute_network", "is_hikeroute", "hikeroute_network")
		flags = `, COALESCE(f.cycle,false) AS is_cycleroute, f.cycle_net AS cycleroute_network,
			COALESCE(f.hike,false) AS is_hikeroute, f.hike_net AS hikeroute_network`
		join = " LEFT JOIN (" + routeFlags(schema, "") + ") f ON f.way_osm_id = latest.osm_id"
	}
	return fmt.Sprintf(`SELECT latest.*, ST_Length(latest.geom::geography) AS length_m%s
		FROM (%s) latest%s
		ORDER BY latest.geom`, flags, chosenWays(schema, cols, same), join), derived
}

func regionRows(schema, table string) string {
	return "SELECT DISTINCT osm_id, $1::text AS region_id FROM " + schema + "." + table
}

const (
	invalidArea   = "NOT ST_IsValid(geom)"
	makeValidArea = "ST_MakeValid(geom)"
)

func sourceRows(schema, table string, cols []string, validate bool) string {
	values := make([]string, len(cols))
	for i, col := range cols {
		values[i] = col
		if validate && col == "geom" {
			values[i] = "CASE WHEN " + invalidArea + " THEN " + makeValidArea + " ELSE geom END AS geom"
		}
	}
	projection := "SELECT "
	from := schema + "." + table
	if table == "osm_route_members" {
		// Keep distinct roles even for absent ways. A member must have
		// a route in this file, regardless of what other regions own.
		projection += "DISTINCT "
		from += " m WHERE EXISTS (SELECT FROM " + schema + ".osm_routes r WHERE r.osm_id=m.route_osm_id)"
	}
	return projection + strings.Join(values, ",") + ", $1::text AS source_region FROM " + from
}
