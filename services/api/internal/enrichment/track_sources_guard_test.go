package enrichment

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every track analysis uses the readers of the process that runs it. The
// sources reach it as a parameter, handed on from caller to caller; they can
// only begin where code names their type outside of a parameter list: in a
// literal, a variable, a result or a field. Such a place could hand the
// analysis sources without the readers of the process, so each one is listed
// here with what it does.
func TestTrackSourcesBeginOnlyWhereListed(t *testing.T) {
	allowed := map[string]struct {
		uses   int
		reason string
	}{
		"internal/handler/track_sources.go Handler.TrackSources":                {2, "fills the sources with the readers of the process"},
		"internal/importer/service.go Service":                                  {1, "holds the function that asks the process for its sources"},
		"internal/importer/service.go Service.trackSources":                     {2, "asks that function; empty sources for a service that was given none"},
		"internal/enrichment/stage1.go RunImportStage1":                         {1, "the stage 1 of an import leaves the track analysis to its caller"},
		"internal/enrichment/stage1.go RunFusionStage1":                         {1, "the stage 1 of a fusion leaves the track analysis to its caller"},
		"internal/handler/manual_activity.go Handler.createManualActivityInner": {1, "creating an activity by hand runs no track analysis"},
	}
	root := filepath.Join("..", "..")
	found := map[string]int{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			for decl, n := range trackSourcesOrigins(file) {
				found[filepath.ToSlash(rel)+" "+decl] = n
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for place, n := range found {
		if want := allowed[place]; n != want.uses {
			t.Errorf("%s names TrackSources outside of a parameter list %d times, listed: %d. Take the sources from the caller or from the process (Handler.TrackSources), or list the place with its reason.",
				place, n, want.uses)
		}
	}
	for place, want := range allowed {
		if _, ok := found[place]; !ok {
			t.Errorf("%s is listed (%s) but does not name TrackSources any more", place, want.reason)
		}
	}
}

// trackSourcesOrigins counts, per top-level declaration of a file, the places
// that name the type TrackSources outside of a parameter list. The
// declaration of the type itself does not count.
func trackSourcesOrigins(file *ast.File) map[string]int {
	const typeName = "TrackSources"
	// The name under which the file reaches the type: bare inside this
	// package, else through the name of its import.
	qualifier, inPackage := "", file.Name.Name == "enrichment"
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); strings.HasSuffix(path, "/internal/enrichment") {
			qualifier = "enrichment"
			if imp.Name != nil {
				qualifier = imp.Name.Name
			}
		}
	}
	if qualifier == "" && !inPackage {
		return nil
	}

	// Identifiers that are names, not uses of a type, and the types of
	// parameters, which only hand sources on.
	skip := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			skip[n.Name] = true
		case *ast.FuncDecl:
			skip[n.Name] = true
		case *ast.Field:
			for _, name := range n.Names {
				skip[name] = true
			}
		case *ast.KeyValueExpr:
			skip[n.Key] = true
		case *ast.FuncType:
			if n.Params != nil {
				for _, param := range n.Params.List {
					skip[param.Type] = true
				}
			}
		}
		return true
	})

	out := map[string]int{}
	for _, decl := range file.Decls {
		name := topLevelName(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			if n == nil || skip[n] {
				return false
			}
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && n.Sel.Name == typeName {
					if qualifier != "" && x.Name == qualifier {
						out[name]++
					}
					return false
				}
				// The selected name is a field or a method, not the type.
				skip[n.Sel] = true
			case *ast.Ident:
				if inPackage && n.Name == typeName {
					out[name]++
				}
			}
			return true
		})
	}
	return out
}

// topLevelName names a top-level declaration: Type.Method, a function, or the
// first type or variable of a declaration group.
func topLevelName(decl ast.Decl) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name
		}
		recv := d.Recv.List[0].Type
		if star, ok := recv.(*ast.StarExpr); ok {
			recv = star.X
		}
		if id, ok := recv.(*ast.Ident); ok {
			return id.Name + "." + d.Name.Name
		}
		return d.Name.Name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				return s.Name.Name
			case *ast.ValueSpec:
				if len(s.Names) > 0 {
					return s.Names[0].Name
				}
			}
		}
	}
	return "declaration"
}
