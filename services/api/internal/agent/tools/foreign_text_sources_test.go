package tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// thirdPartyTextSources matches SQL that reads a table whose rows carry text
// written by third parties: names from map data and activity geo tags,
// segments (public segments of other users), document and photo content,
// stored weather and reverse-geocoding results, notices about places.
var thirdPartyTextSources = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+(?:public\.)?(activity_geo_tags|osm_[a-z_]+|segments|segment_[a-z_]+|reverse_geocode_cache|heatmap_trail_matches|gear_documents|activity_photos|route_photos|activity_weather|target_places|target_regions|geo_name_gender_cache|geo_notice[a-z_]*|route_course_publications)\b`)

// noneToolSourceReviews lists, per read tool that can return "none", the
// third-party tables its code reaches with the reviewed reason why the
// result still carries no third-party text from them.
var noneToolSourceReviews = map[string]map[string]string{
	"workshop_parts":  {"gear_documents": "only the costs branch checks receipts, parts return confirmed inventory only"},
	"workshop_mounts": {"gear_documents": "only the costs branch checks receipts, intervals return positions and counters"},
	"workshop_costs":  {"gear_documents": "only receipt IDs and existence flags leave the workshop reader"},
	"workshop_places": {"gear_documents": "the costs branch and the trial plan only check receipts, places return holders, positions and the parts there"},
	"gear_service_events": {
		"gear_documents": "not read: currentWorkshop, which loads the history, fills the type WorkshopView, and the walk also follows the function of that name with its photo IDs and receipt titles; the result has only the user's own entries and the item's name and type",
	},
	"get_activity_detail": {
		"activity_geo_tags": "only COUNT(*) as geo_tag_count, no names",
		"activity_photos":   "only COUNT(*) as photo_count, no content",
		"activity_weather":  "reads temperature, wind and precipitation (numbers), allowlisted reading type and condition; condition is returned only when it equals a label of enrichment.WeatherConditionLabels (the fixed set mapWeatherCode produces), otherwise NULL, because the column also takes arbitrary text from data imports; the free-text columns label, tags and model are not read",
	},
	"query_gear_maintenance": {
		"gear_documents": "the workshop view behind it reads only photo document IDs (loadWorkshopPhotos), no file names or extracted text",
	},
	"resolve_entity": {
		"segments": "read only for entity_type segment, which ForeignTextFor classifies external",
	},
}

// TestNoneToolsDoNotReadThirdPartyText pins the "none" classification to the
// code: it walks every function and package-level value reachable by name
// from a read tool's ExecuteRead (in this package and in internal/database)
// and collects the third-party tables its SQL reads. A tool that can return
// "none" and reaches such a table fails until it is classified external or
// the reach is reviewed in noneToolSourceReviews. The walk over-approximates
// (same-named declarations are all followed), so it can ask for a review
// that is not needed, but it does not miss SQL written as string literals in
// these two packages.
func TestNoneToolsDoNotReadThirdPartyText(t *testing.T) {
	graph := loadCallGraph(t, ".", "../../database")
	reg := NewRegistry()
	RegisterAll(reg)

	// Control: the walk finds the geo-tag names of a known external tool.
	control, _ := reg.Get("query_activity_geo_context")
	if hits := graph.reachableTables(funcDeclName(control.ExecuteRead), thirdPartyTextSources); !slices.Contains(hits, "activity_geo_tags") {
		t.Fatalf("call-graph walk misses activity_geo_tags for query_activity_geo_context (got %v)", hits)
	}

	reviewed := map[string]bool{}
	for _, name := range reg.Names() {
		tool, _ := reg.Get(name)
		if tool.Permission != PermissionRead || tool.ExecuteRead == nil {
			continue
		}
		if tool.ForeignText == ForeignTextExternal && tool.ForeignTextFor == nil {
			continue
		}
		reviewed[name] = true
		reviews := noneToolSourceReviews[name]
		hits := graph.reachableTables(funcDeclName(tool.ExecuteRead), thirdPartyTextSources)
		for _, table := range hits {
			if reviews[table] == "" {
				t.Errorf("read tool %s can return %q but reaches %s; classify it %q or review the reach in noneToolSourceReviews", name, ForeignTextNone, table, ForeignTextExternal)
			}
		}
		for table := range reviews {
			if !slices.Contains(hits, table) {
				t.Errorf("noneToolSourceReviews[%s] reviews %s, which the tool no longer reaches", name, table)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(noneToolSourceReviews)) {
		if !reviewed[name] {
			t.Errorf("noneToolSourceReviews names %s, which is not a read tool that can return %q", name, ForeignTextNone)
		}
	}
}

// funcDeclName returns the name of the declaration a func value belongs to;
// a closure maps to the function that declares it.
func funcDeclName(fn any) string {
	full := runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()
	parts := strings.Split(full[strings.LastIndex(full, "/")+1:], ".")
	for len(parts) > 2 && strings.HasPrefix(parts[len(parts)-1], "func") {
		parts = parts[:len(parts)-1]
	}
	return parts[len(parts)-1]
}

type callGraph struct {
	// decls holds every function and method body and every package-level
	// constant or variable value by bare name. Declarations with one name in
	// several receivers or packages share an entry.
	decls map[string][]ast.Node
}

func loadCallGraph(t *testing.T, dirs ...string) callGraph {
	t.Helper()
	g := callGraph{decls: map[string][]ast.Node{}}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Body != nil {
						g.decls[d.Name.Name] = append(g.decls[d.Name.Name], d.Body)
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for i, ident := range vs.Names {
							if i < len(vs.Values) {
								g.decls[ident.Name] = append(g.decls[ident.Name], vs.Values[i])
							}
						}
					}
				}
			}
		}
	}
	return g
}

// reachableTables walks every declaration reachable from start by name
// (calls, method calls, function values, constants) and returns the table
// names re captures in their string literals.
func (g callGraph) reachableTables(start string, re *regexp.Regexp) []string {
	seen := map[string]bool{}
	queue := []string{start}
	found := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		for _, decl := range g.decls[name] {
			ast.Inspect(decl, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.BasicLit:
					if node.Kind != token.STRING {
						return true
					}
					if value, err := strconv.Unquote(node.Value); err == nil {
						for _, m := range re.FindAllStringSubmatch(value, -1) {
							found[strings.ToLower(m[1])] = true
						}
					}
				case *ast.Ident:
					if _, ok := g.decls[node.Name]; ok && !seen[node.Name] {
						queue = append(queue, node.Name)
					}
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found))
}
