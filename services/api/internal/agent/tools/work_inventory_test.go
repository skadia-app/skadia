package tools

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Count direct call sites, including the callback invoked by the starter.
// This says nothing about the origin of arguments or captured values.
// Callbacks are recognized only as the value of a range loop.
func TestToolWorkInventory(t *testing.T) {
	fset := token.NewFileSet()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-export", "-f", "{{.ImportPath}} {{.Export}}", ".", "..").Output()
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		path, file, _ := strings.Cut(line, " ")
		exports[path] = file
	}
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	var got []string
	for _, dir := range []string{"..", "."} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		var files []*ast.File
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		lines, err := toolCallSites(fset, files, imp)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, lines...)
	}
	want, err := os.ReadFile("testdata/tool-work.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkToolSites(got, strings.Split(strings.TrimSpace(string(want)), "\n")); err != nil {
		t.Fatal(err)
	}
}

func checkToolSites(got, want []string) error {
	for _, line := range got {
		if !slices.Contains(want, line) {
			return fmt.Errorf("unexpected site: %s", line)
		}
	}
	for _, line := range want {
		if !slices.Contains(got, line) {
			return fmt.Errorf("missing site: %s", line)
		}
	}
	return nil
}

func toolCallSites(fset *token.FileSet, files []*ast.File, imp types.Importer) ([]string, error) {
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
	config := types.Config{Importer: imp}
	pkg, err := config.Check(files[0].Name.Name, fset, files, info)
	if err != nil {
		return nil, err
	}
	name := func(p *types.Package) string { return p.Name() }
	counts := map[string]int{}
	for _, file := range files {
		for _, decl := range file.Decls {
			owner := pkg.Name() + ".global"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner = info.Defs[fn.Name].(*types.Func).FullName()
			}
			direct := map[*ast.Ident]*ast.CallExpr{}
			hooks := map[types.Object]bool{}
			nilChecks := map[ast.Expr]bool{}
			for n := range ast.Preorder(decl) {
				switch x := n.(type) {
				case *ast.CallExpr:
					switch f := x.Fun.(type) {
					case *ast.SelectorExpr:
						direct[f.Sel] = x
					case *ast.Ident:
						direct[f] = x
					}
				case *ast.BinaryExpr:
					if x.Op == token.NEQ || x.Op == token.EQL {
						if info.Types[x.Y].IsNil() {
							nilChecks[x.X] = true
						}
						if info.Types[x.X].IsNil() {
							nilChecks[x.Y] = true
						}
					}
				case *ast.RangeStmt:
					sel, ok := x.X.(*ast.SelectorExpr)
					id, isVar := x.Value.(*ast.Ident)
					if ok && isVar && sel.Sel.Name == "hooks" && types.TypeString(info.TypeOf(sel.X), name) == "tools.savedActions" {
						hooks[info.ObjectOf(id)] = true
					}
				}
			}
			for n := range ast.Preorder(decl) {
				id, ok := n.(*ast.Ident)
				if !ok {
					continue
				}
				obj := info.Uses[id]
				target := "callback"
				if hooks[obj] && nilChecks[id] {
					continue
				}
				if !hooks[obj] {
					fn, ok := obj.(*types.Func)
					if !ok || fn.Signature().Recv() == nil {
						continue
					}
					target = types.TypeString(fn.Signature().Recv().Type(), name) + "." + fn.Name()
					switch target {
					case "tools.savedActions.start", "*dbaccount.Switch.InAgent", "*dbaccount.Switch.SavedWork", "*database.DB.BeginAuditSlot":
					default:
						continue
					}
				}
				call := direct[id]
				if call == nil {
					return nil, fmt.Errorf("%s: indirect use of %s", owner, target)
				}
				if target == "*database.DB.BeginAuditSlot" {
					target += " lock=" + types.ExprString(call.Args[len(call.Args)-1])
				}
				counts[owner+" -> "+target]++
			}
		}
	}
	var lines []string
	for site, count := range counts {
		lines = append(lines, fmt.Sprintf("%s x%d", site, count))
	}
	slices.Sort(lines)
	return lines, nil
}

func TestToolWorkInventoryControls(t *testing.T) {
	const audit = "package database; type DB struct{};func (*DB) BeginAuditSlot(bool){};func open(d *DB){"
	const saved = "package tools; type savedActions struct{hooks []func()};func (a savedActions) start(){"
	for _, tc := range []struct{ source, expected string }{
		{audit + "f:=d.BeginAuditSlot; f(true)", "database.open: indirect use of *database.DB.BeginAuditSlot"},
		{audit + "d.BeginAuditSlot(false)", "unexpected site: database.open -> *database.DB.BeginAuditSlot lock=false x1"},
		{audit + "d.BeginAuditSlot(true);d.BeginAuditSlot(true)", "unexpected site: database.open -> *database.DB.BeginAuditSlot lock=true x2"},
		{saved + "f:=a.start;f()", "(tools.savedActions).start: indirect use of tools.savedActions.start"},
		{saved + "for _,h:=range a.hooks{f:=h;f()}", "(tools.savedActions).start: indirect use of callback"},
		{saved + "for _,h:=range a.hooks{h();h()}", "unexpected site: (tools.savedActions).start -> callback x2"},
	} {
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, "control.go", tc.source+"}", parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := toolCallSites(fs, []*ast.File{file}, nil)
		if err == nil {
			err = checkToolSites(lines, []string{"database.open -> *database.DB.BeginAuditSlot lock=true x1", "(tools.savedActions).start -> callback x1"})
		}
		if err == nil || err.Error() != tc.expected {
			t.Errorf("%s: got %v, want %q", tc.source, err, tc.expected)
		}
	}
}
