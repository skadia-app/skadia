package database

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The rows of heatmap_lines hold the full track of an activity, also inside
// the owner's privacy zones and for a map that is hidden from others. Every
// place that reaches them therefore has to limit the rows to the account that
// asks, and must not feed anything others see. The masked track_public alone is
// no replacement: it is NULL without a zone and knows nothing of a hidden map or
// of what the owner shares.
//
// heatmapLinesObjects are the database objects that read the rows, directly or
// through each other. A name found in the database but not here is a new way to
// the lines.
var heatmapLinesObjects = map[string]string{
	"function skadia_map_matches":        "checks line availability within the requested account when choosing a device",
	"function skadia_filtered_map_lines": "does not limit the account: every caller has to add user_id = ...",
	"function skadia_map_shared_matches": "names which of the account's trips on its map are released",
	"function skadia_map_tile":           "limits the rows to the account it is asked for; only the account itself may ask. For the view of others it leaves out private zones and trips that are not released",
	"function heatmap_lines_mvt":         "limits the rows to user_id of the parameters, which the tile proxy sets to the signed-in account",
}

// heatmapLinesPlaces are the places in the program that name the table or one
// of those objects: file and declaration, for SQL files the file alone.
var heatmapLinesPlaces = map[string]string{
	"services/api/internal/auth/gdpr_registry.go:GDPRRegistry":                   "names the table for deletion",
	"services/api/internal/database/heatmap_db.go:StaleHeatmapActivities":        "checks for rows of the account's activities",
	"services/api/internal/database/heatmap_db.go:RebuildActivityHeatmapAtomic":  "writer",
	"services/api/internal/database/heatmap_db.go:insertHeatmapLinesTx":          "writer",
	"services/api/internal/database/terra_incognita.go:terraCoverage":            "explored area of the account, shown to its owner",
	"services/api/internal/database/terra_incognita.go:terraLinesSQL":            "explored area of the account, shown to its owner",
	"services/api/internal/database/track_previews_db.go:loadTrackPreviewBBoxes": "extent of the owner's activities in the map's inspector",
	"services/api/internal/database/map_search.sql":                              "the owner searches the map",
	"services/api/internal/database/map_search_allowed.sql":                      "the owner searches the map",
	"services/api/internal/database/map_passage_source.sql":                      "the owner compares passages on the map",
	"services/api/internal/database/shared_map_db.go:sharedMapSummarySQL":        "counts the account's own trips and the released ones",
	"services/api/internal/database/shared_map_db.go:SharedMapTile":              "the owner looks at the own map without what others do not see",
	"services/martin/config.yaml":                                                "tile source behind the tile proxy",
	"scripts/cleanup_heatmap_teleport.sql":                                       "removes rows by hand",
	"frontend/src/lib/mapHeatmap.ts":                                             "address of the tiles for the signed-in account",
	"frontend/src/hooks/useZonePreview.ts":                                       "the owner draws a zone over the own trips",
	"frontend/src/pages/map/activityLayers.ts":                                   "name of the layer in those tiles",
}

func TestHeatmapLinesReaders(t *testing.T) {
	names := []string{"heatmap_lines"}
	for object := range heatmapLinesObjects {
		names = append(names, object[strings.LastIndex(object, " ")+1:])
	}
	re := regexp.MustCompile(`(?i)\b(` + strings.Join(names, "|") + `)\b`)

	got := map[string]bool{}
	const repo = "../../../.."
	for _, root := range []string{"services", "scripts", "frontend", "config", "postgres", "docker-compose.yml"} {
		err := filepath.WalkDir(filepath.Join(repo, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(repo, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				// Migrations define the objects that the second part finds in
				// the database.
				if slices.Contains([]string{"testdata", "node_modules", "migrations", "tests", "__tests__", "dist", "coverage"}, d.Name()) ||
					strings.HasPrefix(d.Name(), ".") || isTestOnlyDir(filepath.Join(repo, "services/api"), path) {
					return filepath.SkipDir
				}
				return nil
			}
			if !slices.Contains([]string{".go", ".sql", ".py", ".sh", ".ts", ".tsx", ".yaml", ".yml", ".lua", ".mjs", ".mts", ".js", ".json", ".txt", ".toml", ".conf", ".template"}, filepath.Ext(path)) ||
				strings.HasSuffix(path, "_test.go") || strings.Contains(d.Name(), ".test.") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !re.Match(src) {
				return nil
			}
			if filepath.Ext(path) != ".go" {
				got[rel] = true
				return nil
			}
			return heatmapLinesInGo(path, src, re, func(decl string) { got[rel+":"+decl] = true })
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, place := range slices.Sorted(maps.Keys(got)) {
		if heatmapLinesPlaces[place] == "" {
			t.Errorf("%s reaches heatmap_lines: they hold the full track, also inside privacy zones. "+
				"Limit the rows to the account that asks and add the place with a reason. Never show them to others", place)
		}
	}
	for place := range heatmapLinesPlaces {
		if !got[place] {
			t.Errorf("%s no longer reaches heatmap_lines: remove it from the list", place)
		}
	}
}

// heatmapLinesInGo reports the declarations with a string that names one of
// the objects. Comments do not count.
func heatmapLinesInGo(path string, src []byte, re *regexp.Regexp, found func(decl string)) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, decl := range file.Decls {
		nodes := map[string]ast.Node{}
		switch d := decl.(type) {
		case *ast.FuncDecl:
			nodes[d.Name.Name] = d
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					nodes[v.Names[0].Name] = v
				}
			}
		}
		for name, node := range nodes {
			for n := range ast.Preorder(node) {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if text, err := strconv.Unquote(lit.Value); err != nil {
						return err
					} else if re.MatchString(text) {
						found(name)
					}
				}
			}
		}
	}
	return nil
}

// A function, view, rule, trigger or policy that reads heatmap_lines, or one
// that reads such an object, is another way to the full lines.
func TestHeatmapLinesReadersInDatabase(t *testing.T) {
	tx, err := testdb.Open(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context())) //nolint:errcheck
	check := func(step string, more ...string) {
		t.Helper()
		var got []string
		if err := tx.QueryRow(t.Context(), heatmapLinesObjectsSQL).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := slices.Sorted(maps.Keys(heatmapLinesObjects)); !slices.Equal(got, slices.Sorted(slices.Values(append(want, more...)))) {
			t.Errorf("%s: heatmap_lines are read by %q, want %q and %q: they hold the full track, also inside privacy zones", step, got, want, more)
		}
	}
	check("installed")
	if _, err := tx.Exec(t.Context(), `
		CREATE VIEW sample_lines AS SELECT activity_id, geom FROM heatmap_lines;
		CREATE FUNCTION sample_extent() RETURNS geometry LANGUAGE sql AS 'SELECT ST_Collect(geom) FROM public.sample_lines'`); err != nil {
		t.Fatal(err)
	}
	check("another view and a function on it", "view sample_lines", "function sample_extent")
}

// heatmapLinesObjectsSQL follows the names through the sources of functions
// and the definitions of views, rules, triggers and policies. Objects of
// extensions are left out.
const heatmapLinesObjectsSQL = `
WITH RECURSIVE source AS MATERIALIZED (
	SELECT 'function' AS kind, p.proname::text COLLATE "C" AS name, p.prosrc || ' ' || COALESCE(pg_get_function_sqlbody(p.oid), '') AS body
	FROM pg_proc p WHERE p.prokind <> 'a'
	  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
	UNION ALL
	SELECT 'view', c.relname::text, pg_get_viewdef(c.oid) FROM pg_class c WHERE c.relkind IN ('v', 'm')
	  AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
	UNION ALL
	SELECT 'rule', r.rulename::text, pg_get_ruledef(r.oid) FROM pg_rewrite r WHERE r.rulename <> '_RETURN'
	UNION ALL
	SELECT 'trigger on', t.tgrelid::regclass::text, pg_get_triggerdef(t.oid) FROM pg_trigger t WHERE NOT t.tgisinternal
	UNION ALL
	SELECT 'policy on', p.polrelid::regclass::text, concat_ws(' ', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid))
	FROM pg_policy p WHERE p.polrelid <> 'public.heatmap_lines'::regclass
), found(kind, name) AS (
	SELECT 'table', 'heatmap_lines'::text COLLATE "C"
	UNION
	SELECT s.kind, s.name FROM found f JOIN source s ON s.body ~* ('\m' || f.name || '\M')
)
SELECT COALESCE(array_agg(DISTINCT kind || ' ' || name ORDER BY kind || ' ' || name), '{}') FROM found WHERE kind <> 'table'`
