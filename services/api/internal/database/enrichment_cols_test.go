package database

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/rules"
)

// enrichmentWriterMethods are the DB methods that route a column→value map
// through the validEnrichmentCols allowlist.
var enrichmentWriterMethods = map[string]bool{
	"UpdateEnrichmentFields":     true,
	"UpdateEnrichmentFieldsSafe": true,
	"UpdateEnrichmentFieldsTx":   true,
}

func TestValidEnrichmentColsIncludeCountryColumns(t *testing.T) {
	// Stage-1 reverse geocoding writes these for the start and end point.
	for _, col := range []string{
		"start_country", "start_country_code",
		"end_country", "end_country_code",
	} {
		if !validEnrichmentCols[col] {
			t.Errorf("validEnrichmentCols is missing %q", col)
		}
	}
}

// TestValidEnrichmentColsExcludeGovernedTotals keeps the governed totals and
// their source mirrors out of the generic enrichment writer: only the totals
// write path (ApplyActivityTotalsTx) may write them. Together with
// TestValidEnrichmentColsCoverEnrichmentWriters a caller that still passes
// one of them fails the build's tests instead of being dropped at runtime.
func TestValidEnrichmentColsExcludeGovernedTotals(t *testing.T) {
	for _, col := range governedTotalsColumns {
		if validEnrichmentCols[col] {
			t.Errorf("validEnrichmentCols allows governed column %q; write it through ApplyActivityTotals", col)
		}
	}
}

// TestRuleBoolColumnsExcludeGovernedTotals keeps the governed totals out of
// the columns set_field and set_counting write by name (ApplyRuleChange).
func TestRuleBoolColumnsExcludeGovernedTotals(t *testing.T) {
	for _, col := range governedTotalsColumns {
		if _, ok := rules.AllowedSetFieldBoolColumns[col]; ok {
			t.Errorf("rules.AllowedSetFieldBoolColumns allows governed column %q; write it through ApplyActivityTotals", col)
		}
	}
	counting, ok := rules.NewCountingChange(model.CountingAreas[:], false)
	if !ok {
		t.Fatal("cannot build a rule targeting every counting area")
	}
	for _, change := range counting.Fields() {
		if slices.Contains(governedTotalsColumns, change.Field) {
			t.Errorf("set_counting allows governed column %q", change.Field)
		}
	}
}

// TestValidEnrichmentColsCoverEnrichmentWriters scans the API source for
// column maps passed to UpdateEnrichmentFields* and asserts that every
// string-literal column key is allowlisted. Without this, a new enrichment
// column is silently dropped at runtime with an "unknown column skipped"
// warning.
//
// Collected keys per file:
//   - keys of a map literal passed directly to an UpdateEnrichmentFields* call;
//   - for a map variable passed to such a call, every `name["col"] = …`
//     assignment and every map literal assigned to `name` in the same file.
func TestValidEnrichmentColsCoverEnrichmentWriters(t *testing.T) {
	keys := collectEnrichmentWriterKeys(t, "..")

	// Guard against the scanner silently finding nothing (e.g. a renamed
	// method): stage-1 geocoding keys must be discovered.
	for _, want := range []string{"start_country_code", "end_country", "end_country_code", "timezone"} {
		if _, ok := keys[want]; !ok {
			t.Fatalf("scanner did not find enrichment key %q; found %d keys — update the scanner", want, len(keys))
		}
	}

	var missing []string
	for col, where := range keys {
		if !validEnrichmentCols[col] {
			missing = append(missing, col+" ("+strings.Join(where, ", ")+")")
		}
	}
	slices.Sort(missing)
	if len(missing) > 0 {
		t.Errorf("enrichment writers use columns missing from validEnrichmentCols:\n  %s", strings.Join(missing, "\n  "))
	}
}

func TestValidEnrichmentColsExistOnActivities(t *testing.T) {
	pool := testdb.Open(t)
	rows, err := pool.Query(context.Background(), `
		SELECT column_name
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'activities'`)
	if err != nil {
		t.Fatalf("load activities columns: %v", err)
	}
	defer rows.Close()
	existing := map[string]bool{}
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		existing[col] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate columns: %v", err)
	}
	for col := range validEnrichmentCols {
		if !existing[col] {
			t.Errorf("validEnrichmentCols contains %q, which is not a column of activities", col)
		}
	}
}

// collectEnrichmentWriterKeys returns column key → source locations for every
// non-test Go file below root that calls an UpdateEnrichmentFields* method.
func collectEnrichmentWriterKeys(t *testing.T, root string) map[string][]string {
	t.Helper()
	keys := map[string][]string{}
	add := func(fset *token.FileSet, lit *ast.BasicLit) {
		if lit == nil || lit.Kind != token.STRING {
			return
		}
		col, err := strconv.Unquote(lit.Value)
		if err != nil {
			return
		}
		pos := fset.Position(lit.Pos())
		keys[col] = append(keys[col], filepath.ToSlash(pos.Filename)+":"+strconv.Itoa(pos.Line))
	}
	mapLiteralKeys := func(fset *token.FileSet, expr ast.Expr) {
		cl, ok := expr.(*ast.CompositeLit)
		if !ok {
			return
		}
		if _, isMap := cl.Type.(*ast.MapType); !isMap {
			return
		}
		for _, elt := range cl.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				lit, _ := kv.Key.(*ast.BasicLit)
				add(fset, lit)
			}
		}
	}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(src), "UpdateEnrichmentFields") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}

		// Pass 1: map arguments of UpdateEnrichmentFields* calls.
		mapVars := map[string]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !enrichmentWriterMethods[sel.Sel.Name] {
				return true
			}
			switch arg := call.Args[len(call.Args)-1].(type) {
			case *ast.CompositeLit:
				mapLiteralKeys(fset, arg)
			case *ast.Ident:
				mapVars[arg.Name] = true
			}
			return true
		})
		if len(mapVars) == 0 {
			return nil
		}

		// Pass 2: writes into those map variables anywhere in the file.
		ast.Inspect(file, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, lhs := range assign.Lhs {
				switch l := lhs.(type) {
				case *ast.IndexExpr:
					if id, ok := l.X.(*ast.Ident); ok && mapVars[id.Name] {
						lit, _ := l.Index.(*ast.BasicLit)
						add(fset, lit)
					}
				case *ast.Ident:
					if mapVars[l.Name] && i < len(assign.Rhs) {
						mapLiteralKeys(fset, assign.Rhs[i])
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scan enrichment writers: %v", err)
	}
	return keys
}
