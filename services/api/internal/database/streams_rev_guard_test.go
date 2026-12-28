package database

import (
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
)

// streamWriterBumps lists every function that writes activity_streams rows
// itself and must bump activities.streams_rev in the same function. Keys are
// "<path relative to services/api>:<function>". The guard checks that each
// listed function calls the bump helper.
var streamWriterBumps = map[string]bool{
	"internal/database/activity_streams.go:UpdateStreamSpeeds":  true,
	"internal/database/activity_streams.go:deleteStreams":       true,
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx": true,
	"internal/handler/editor.go:applyGPSEditsToStreams":         true,
	"internal/handler/editor.go:applyHREditsToStreams":          true,
	"internal/handler/fusion_streams.go:finalizeStreamsMerge":   true,
}

// streamWritersBumpedByCaller lists low-level copy primitives whose callers
// bump streams_rev.
// Each entry names the function that performs the bump.
var streamWritersBumpedByCaller = map[string]string{
	"internal/database/activity_streams.go:copyStreams": "InsertStreamsTx",
}

// streamWritersExempt lists writers that need no bump.
var streamWritersExempt = map[string]string{
	// Rows disappear together with the activity; there is no revision to count.
	"internal/database/gdpr_purge_table_cleanup.go:deleteUserDataPhase1": "user deletion",
}

var streamWriteMarkers = []string{
	"insert into activity_streams",
	"update activity_streams",
	"delete from activity_streams",
}

var bumpCallNames = map[string]bool{
	"bumpStreamsRevTx":           true,
	"BumpStreamsRevTx":           true,
	"bumpStreamsRevWidenTx":      true,
	"BumpStreamsRevWidenTx":      true,
	"bumpStreamsRevKeepTimesTx":  true,
	"BumpStreamsRevKeepTimesTx":  true,
	"bumpStreamsRevAllDeletedTx": true,
}

type streamWriteSite struct {
	where string // "<rel path>:<func>"
	pos   string
	bumps bool // function body calls the bump helper
}

// TestEveryActivityStreamsWriterBumpsStreamsRev walks the API source for code
// that writes activity_streams (INSERT/UPDATE/DELETE literals or a CopyFrom on
// the table) and requires every writer to be known: a new writer fails until
// it bumps streams_rev and is added to the lists above.
func TestEveryActivityStreamsWriterBumpsStreamsRev(t *testing.T) {
	sites := collectStreamWriteSites(t, "../..")

	if len(sites) == 0 {
		t.Fatal("scanner found no activity_streams writers; update the scanner")
	}
	for _, want := range []string{
		"internal/database/activity_streams.go:copyStreams",
		"internal/handler/fusion_streams.go:finalizeStreamsMerge",
	} {
		if _, ok := sites[want]; !ok {
			t.Fatalf("scanner did not find the writer %s; update the scanner", want)
		}
	}

	var problems []string
	for where, site := range sites {
		switch {
		case streamWriterBumps[where]:
			if !site.bumps {
				problems = append(problems, where+" ("+site.pos+"): writes activity_streams but does not call the streams_rev bump")
			}
		case streamWritersBumpedByCaller[where] != "":
			caller := streamWritersBumpedByCaller[where]
			file := where[:strings.LastIndex(where, ":")]
			if !funcCallsBump(t, "../../"+file, caller) {
				problems = append(problems, where+": caller "+caller+" does not bump streams_rev")
			}
		case streamWritersExempt[where] != "":
		default:
			problems = append(problems, where+" ("+site.pos+"): unknown activity_streams writer; bump streams_rev and register it in streams_rev_guard_test.go")
		}
	}
	// Stale allow-list entries hide a renamed or removed writer.
	for where := range streamWriterBumps {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": allow-listed writer no longer exists")
		}
	}
	for where := range streamWritersBumpedByCaller {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": allow-listed writer no longer exists")
		}
	}
	for where := range streamWritersExempt {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": exempt writer no longer exists")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("activity_streams writers out of sync with streams_rev:\n  %s", strings.Join(problems, "\n  "))
	}
}

// funcCallsBump reports whether the named function in path calls the bump helper.
func funcCallsBump(t *testing.T, path, fn string) bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if ok && fd.Name.Name == fn {
			return callsBump(fd)
		}
	}
	return false
}

func callsBump(fd *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fd, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := call.Fun.(type) {
		case *ast.Ident:
			found = found || bumpCallNames[f.Name]
		case *ast.SelectorExpr:
			found = found || bumpCallNames[f.Sel.Name]
		}
		return true
	})
	return found
}

func collectStreamWriteSites(t *testing.T, root string) map[string]streamWriteSite {
	t.Helper()
	sites := map[string]streamWriteSite{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "node_modules" || isTestOnlyDir(root, path) {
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
		if !strings.Contains(string(src), "activity_streams") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			hit := token.NoPos
			ast.Inspect(fd, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					s = strings.ToLower(strings.Join(strings.Fields(s), " "))
					for _, m := range streamWriteMarkers {
						if strings.Contains(s, m) && !hit.IsValid() {
							hit = x.Pos()
						}
					}
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "CopyFrom" || len(x.Args) < 2 {
						return true
					}
					if len(x.Args) == 5 {
						if lit, ok := x.Args[2].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if table, err := strconv.Unquote(lit.Value); err == nil && table == "activity_streams" && !hit.IsValid() {
								hit = x.Pos()
							}
						}
					}
					if cl, ok := x.Args[1].(*ast.CompositeLit); ok && len(cl.Elts) == 1 {
						if lit, ok := cl.Elts[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if s, err := strconv.Unquote(lit.Value); err == nil && s == "activity_streams" && !hit.IsValid() {
								hit = x.Pos()
							}
						}
					}
				}
				return true
			})
			if hit.IsValid() {
				pos := fset.Position(hit)
				sites[rel+":"+fd.Name.Name] = streamWriteSite{
					where: rel + ":" + fd.Name.Name,
					pos:   rel + ":" + strconv.Itoa(pos.Line),
					bumps: callsBump(fd),
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return sites
}
