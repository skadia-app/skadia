package strict

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// List fixture access separately from the service connections. A new
// fixture caller must also open a checked connection for program work.
func TestFixtureCallers(t *testing.T) {
	paths, err := filepath.Glob("../../../pmc/*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, "../../../../cmd/api/request_routes_test.go", "../../../auth/account_routes_test.go", "../../../auth/initial_locale_test.go",
		"../../../handler/account_directory_test.go", "../../../handler/public_error_test.go", "../../account_objects_test.go", "../../gdpr_purge_completeness_test.go", "../../checkpoint_match_test.go")
	var sites []string
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if filepath.Base(path) == "initial_locale_test.go" && fn.Name.Name != "socialCallbackResult" {
				continue
			}
			pmc := filepath.Base(filepath.Dir(path)) == "pmc"
			if filepath.Base(path) == "checkpoint_match_test.go" && fn.Name.Name != "TestInsertCheckpointMatchedEffortsTxIsIdempotentWithEvidence" {
				continue
			}
			fixture, program := false, false
			for n := range ast.Preorder(fn) {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if name, ok := x.X.(*ast.Ident); ok && name.Name == "strict" {
						program = true
						if x.Sel.Name == "OpenFresh" {
							fixture = true
						}
					}
					if name, ok := x.X.(*ast.Ident); ok && name.Name == "testdb" && strings.HasPrefix(x.Sel.Name, "Open") {
						fixture = true
					}
				case *ast.CallExpr:
					if id, ok := x.Fun.(*ast.Ident); ok {
						switch id.Name {
						case "strictDB", "routeDB":
							program = true
						case "newEffortCountingFixture", "segmentPRTestDB", "activitiesParentTestDB":
							fixture = true
						}
					}
				case *ast.KeyValueExpr:
					if key, ok := x.Key.(*ast.Ident); ok && key.Name == "Pool" && fn.Name.Name != "strictDB" && (pmc || !program) {
						t.Errorf("%s: construct program connections through strictDB", fn.Name)
					}
				}
			}
			if fixture {
				if !program {
					t.Errorf("%s: missing strict program connection", fn.Name)
				}
				sites = append(sites, filepath.Base(path)+" "+fn.Name.Name)
			}
		}
	}
	slices.Sort(sites)
	allowed, err := os.ReadFile("testdata/fixtures.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(sites, "\n") != strings.TrimSpace(string(allowed)) {
		t.Errorf("review fixture callers:\n%s", strings.Join(sites, "\n"))
	}
}
