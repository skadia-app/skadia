package osm

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// A missing or unfamiliar property opts the installation out of replacement.
// Compare logical column order, including types and typmods, not the physical
// gaps left by dropped columns. Compare grants independently of grant order.
// pg_attver is a per-creation version, different even for identical columns.
type importCatalog struct {
	tables  map[string]string
	indexes map[string]string
}

func importNames(schema string) []string {
	var names []string
	for _, t := range osmtables.All() {
		if schema == "" {
			names = append(names, t.Name)
		} else {
			names = append(names, schema+"."+t.Name)
		}
	}
	return names
}

func readImportCatalog(ctx context.Context, tx pgx.Tx, schema string) (importCatalog, error) {
	c := importCatalog{make(map[string]string), make(map[string]string)}
	names := importNames("")
	rows, err := tx.Query(ctx, `
		SELECT t.relname, jsonb_build_array(
		    t.relowner,t.relpersistence,t.reloptions,t.reltablespace,t.relam,obj_description(t.oid,'pg_class'),
		    ARRAY(SELECT a::text FROM aclexplode(coalesce(t.relacl,acldefault('r',t.relowner))) a ORDER BY 1),
		    (SELECT jsonb_agg(jsonb_build_array(a.attname,a.atttypid,a.atttypmod,a.attnotnull,a.attcollation,
		                 a.attstorage,a.attcompression,a.attstattarget,ARRAY(SELECT opt FROM unnest(a.attoptions) opt WHERE NOT starts_with(opt,'pg_attver=') ORDER BY 1),a.attndims,
		                 pg_get_expr(d.adbin,d.adrelid),col_description(t.oid,a.attnum),
		                 ARRAY(SELECT g::text FROM aclexplode(a.attacl) g ORDER BY 1)) ORDER BY a.attnum)
		       FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=t.oid AND d.adnum=a.attnum
		      WHERE a.attrelid=t.oid AND a.attnum>0 AND NOT a.attisdropped),
		    (SELECT jsonb_agg(jsonb_build_array(k.conname,pg_get_constraintdef(k.oid),k.convalidated,
		                 obj_description(k.oid,'pg_constraint')) ORDER BY k.conname)
		       FROM pg_constraint k WHERE k.conrelid=t.oid)
		)::text
		FROM pg_class t
		WHERE t.relnamespace=$1::text::regnamespace AND t.relname=ANY($2)
		  AND t.relkind='r' AND t.relpersistence='p' AND t.relreplident='d'
		  AND NOT (t.relrowsecurity OR t.relforcerowsecurity OR t.relispartition OR t.relhasrules)
		  AND NOT EXISTS (SELECT FROM pg_attribute WHERE attrelid=t.oid AND NOT attisdropped
		      AND (attidentity<>'' OR attgenerated<>'' OR (atttypmod>=0 AND atttypid NOT IN ('geometry'::regtype,'geography'::regtype))))
		  AND NOT EXISTS (SELECT FROM pg_class toast WHERE toast.oid=t.reltoastrelid AND toast.reloptions IS NOT NULL)
		  AND NOT EXISTS (SELECT FROM pg_index i JOIN pg_attribute a ON a.attrelid=i.indexrelid
		                  WHERE i.indrelid=t.oid AND a.attstattarget IS NOT NULL)
		  AND NOT EXISTS (SELECT FROM pg_policy WHERE polrelid=t.oid)
		  AND NOT EXISTS (SELECT FROM pg_trigger WHERE tgrelid=t.oid)
		  AND NOT EXISTS (SELECT FROM pg_constraint WHERE contype='f' AND (conrelid=t.oid OR confrelid=t.oid))
		  AND NOT EXISTS (SELECT FROM pg_depend WHERE refclassid='pg_class'::regclass
		                 AND refobjid=t.oid AND classid='pg_rewrite'::regclass)
		  AND NOT EXISTS (SELECT FROM pg_inherits WHERE inhrelid=t.oid OR inhparent=t.oid)
		  AND NOT EXISTS (SELECT FROM pg_statistic_ext WHERE stxrelid=t.oid)
		  AND NOT EXISTS (SELECT FROM pg_publication_tables WHERE schemaname=$1::text AND tablename=t.relname)
		  AND NOT EXISTS (SELECT FROM pg_index i WHERE i.indrelid=t.oid
		            AND (NOT i.indisvalid OR NOT i.indisready OR i.indisclustered OR i.indisreplident))`, schema, names)
	if err != nil {
		return c, err
	}
	var name, def string
	if _, err = pgx.ForEachRow(rows, []any{&name, &def}, func() error { c.tables[name] = def; return nil }); err != nil {
		return c, err
	}
	if len(c.tables) != len(names) {
		return c, fmt.Errorf("%w: missing or unsupported tables in %s", errUseMerge, schema)
	}

	rows, err = tx.Query(ctx, `
		SELECT i.relname, pg_get_indexdef(i.oid),obj_description(i.oid,'pg_class'), i.reltablespace
		FROM pg_index x JOIN pg_class i ON i.oid=x.indexrelid JOIN pg_class t ON t.oid=x.indrelid
		WHERE t.relnamespace=$1::text::regnamespace AND t.relname=ANY($2)`, schema, names)
	if err != nil {
		return c, err
	}
	var comment *string
	var space uint32
	_, err = pgx.ForEachRow(rows, []any{&name, &def, &comment, &space}, func() error {
		if comment != nil || space != 0 {
			return fmt.Errorf("%w: custom comment or tablespace on index %s", errUseMerge, name)
		}
		c.indexes[name] = strings.Replace(def, " ON "+schema+".", " ON public.", 1)
		return nil
	})
	return c, err
}

func (c importCatalog) matches(other importCatalog) bool {
	return maps.Equal(c.tables, other.tables) && maps.Equal(c.indexes, other.indexes)
}

type importColumn struct {
	name, typ, def, compression string
	comment                     *string
}

type buildTable struct {
	osmtables.Table
	tableSnapshot
	columns   []importColumn
	common    []string
	missing   []RequiredIndex
	sequences []importSequence
	load      string
	args      []any
	rows      int64
}

// Read and release the public definitions in a short transaction. No LIKE,
// catalog lookup on a public table or public sequence call in the bulk load.
func readBuildTable(ctx context.Context, tx pgx.Tx, table osmtables.Table, staging, schema string) (buildTable, error) {
	b := buildTable{Table: table}
	var err error
	b.tableSnapshot, err = readTableSnapshot(ctx, tx, "public", table.Name)
	if err != nil {
		return b, err
	}
	src := "public." + table.Name
	b.grants, err = replacementGrants(ctx, tx, src, schema+"."+table.Name)
	if err != nil {
		return b, err
	}
	b.common, err = commonColumns(ctx, tx, staging, table.Name)
	if err != nil {
		return b, err
	}
	b.columns, err = readImportColumns(ctx, tx, src)
	if err != nil {
		return b, err
	}
	// The repair's LIKE copies CHECK and NOT NULL. A CTAS needs both.
	rows, err := tx.Query(ctx, `SELECT quote_ident(conname),pg_get_constraintdef(oid)
		FROM pg_constraint WHERE conrelid=$1::text::regclass AND contype IN ('n','c')`, src)
	if err != nil {
		return b, err
	}
	var rowConstraints []tableConstraint
	var k tableConstraint
	_, err = pgx.ForEachRow(rows, []any{&k.name, &k.def}, func() error {
		rowConstraints = append(rowConstraints, k)
		return nil
	})
	if err != nil {
		return b, err
	}
	// Install named NOT NULL constraints before the primary key can
	// create its own with a different name on a renamed table.
	b.constraints = append(rowConstraints, b.constraints...)
	existing, err := tableIndexes(ctx, tx, "public", table.Name)
	if err != nil {
		return b, err
	}
	for _, ix := range requiredIndexesFor(requiredIndexes, table.Name) {
		if !slices.ContainsFunc(existing, func(e existingIndex) bool { return e.satisfies(ix) }) {
			b.missing = append(b.missing, ix)
		}
	}
	for _, col := range b.columns {
		if !strings.HasPrefix(col.def, "nextval(") {
			continue
		}
		i := slices.IndexFunc(b.owned, func(o ownedSequence) bool { return o.col == col.name })
		if i < 0 || col.def != "nextval("+quoteLiteral(b.owned[i].seq)+"::regclass)" {
			return b, fmt.Errorf("%w: unfamiliar sequence for %s.%s", errUseMerge, src, col.name)
		}
		seq, err := readImportSequence(ctx, tx, b.owned[i])
		if err != nil {
			return b, err
		}
		b.sequences = append(b.sequences, seq)
	}
	if len(b.sequences) != len(b.owned) {
		return b, fmt.Errorf("%w: unexpected sequence ownership on %s", errUseMerge, src)
	}
	return b, nil
}

func readImportColumns(ctx context.Context, q querier, src string) ([]importColumn, error) {
	rows, err := q.Query(ctx, `
		SELECT quote_ident(a.attname),format_type(a.atttypid,a.atttypmod),
		       coalesce(pg_get_expr(d.adbin,d.adrelid),''),a.attcompression::text,col_description(a.attrelid,a.attnum)
		FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum
		WHERE a.attrelid=$1::text::regclass AND a.attnum>0 AND NOT a.attisdropped ORDER BY a.attnum`, src)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (importColumn, error) {
		var c importColumn
		err := row.Scan(&c.name, &c.typ, &c.def, &c.compression, &c.comment)
		return c, err
	})
}
