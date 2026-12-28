package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// compressedTableDMLRE matches SQL that deletes from a compressed hypertable
// or from users, which cascades to one, or updates activity_streams in place.
// Deleting activities reaches activity_streams through a trigger function that
// sets custom plans itself.
var compressedTableDMLRE = regexp.MustCompile(
	`(?is)\b(DELETE\s+FROM\s+(ONLY\s+)?(public\.)?(users|activity_streams|health_monitoring_samples)\b|UPDATE\s+(ONLY\s+)?(public\.)?activity_streams\b)`)

// compressedDMLHelpers configure a transaction for DML on compressed tables
// (see forceCustomPlanTx).
var compressedDMLHelpers = map[string]bool{
	"forceCustomPlanTx":       true,
	"ConfigureStreamUpdateTx": true,
	"configureAccountPurgeTx": true,
}

// compressedDMLGuardAllowlist names scopes ("<path from services/api>:<func
// or package-level name>") whose SQL matches compressedTableDMLRE without a
// helper call in the same function, with the reason it is safe.
var compressedDMLGuardAllowlist = map[string]string{
	"internal/database/activity_streams.go:deleteStreams": "statement helper; its callers DeleteStreamsLocked and " +
		"ReplaceStreamsTx call forceCustomPlanTx on the transaction first",
	"internal/database/dev_user.go:reconcileDevUserDisabledSQL": "deletes the dev user only when no table " +
		"references it, once per server start, so the cascade never reaches stream rows and never runs " +
		"often enough on one connection to move to a generic plan",
	"internal/database/testdb/compressed.go:insertUser": "test fixture cleanup; sets plan_cache_mode and the " +
		"decompression limit with SET LOCAL itself because testdb cannot import package database",
	"internal/database/testdb/outings.go:CleanupAccountsWithoutStreams": "test fixture cleanup of accounts whose activities have no " +
		"stream rows; testdb cannot import package database",
}

// findUnguardedCompressedDML returns one entry per scope in file whose string
// literals match compressedTableDMLRE while the scope calls none of
// compressedDMLHelpers. Scopes are top-level functions (including their
// function literals) and package-level declarations, keyed as
// "<path>:<name>"; an entry ends with the offending line.
func findUnguardedCompressedDML(fset *token.FileSet, file *ast.File, path string) map[string]string {
	found := map[string]string{}
	check := func(scope string, node ast.Node) {
		var hit token.Pos
		guarded := false
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind != token.STRING || hit.IsValid() {
					return true
				}
				if s, err := strconv.Unquote(x.Value); err == nil && compressedTableDMLRE.MatchString(s) {
					hit = x.Pos()
				}
			case *ast.CallExpr:
				switch fn := x.Fun.(type) {
				case *ast.Ident:
					guarded = guarded || compressedDMLHelpers[fn.Name]
				case *ast.SelectorExpr:
					guarded = guarded || compressedDMLHelpers[fn.Sel.Name]
				}
			}
			return true
		})
		if hit.IsValid() && !guarded {
			found[path+":"+scope] = fset.Position(hit).String()
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			check(d.Name.Name, d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, v := range vs.Values {
					name := "_"
					if len(vs.Names) > 0 {
						name = vs.Names[0].Name
					}
					check(name, v)
				}
			}
		}
	}
	return found
}

// TestCompressedTableDMLGuard requires every non-test function in the API
// that deletes users, activity_streams or health_monitoring_samples, or updates
// activity_streams, to configure its transaction with one of
// compressedDMLHelpers. Without it, the sixth such statement on a pooled
// connection may run with a generic plan and decompress nearly every compressed
// chunk (see forceCustomPlanTx). SQL built only from format placeholders (e.g.
// "DELETE FROM %s") is not detected.
func TestCompressedTableDMLGuard(t *testing.T) {
	root := filepath.Join("..", "..") // services/api
	fset := token.NewFileSet()
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		maps.Copy(found, findUnguardedCompressedDML(fset, file, filepath.ToSlash(rel)))
		return nil
	})
	if err != nil {
		t.Fatalf("scan sources: %v", err)
	}

	var unguarded []string
	for scope, where := range found {
		if _, ok := compressedDMLGuardAllowlist[scope]; !ok {
			unguarded = append(unguarded, scope+" ("+where+")")
		}
	}
	slices.Sort(unguarded)
	if len(unguarded) > 0 {
		t.Errorf("DML on compressed tables without forceCustomPlanTx, ConfigureStreamUpdateTx or "+
			"configureAccountPurgeTx in the same function:\n  %s\nCall the helper on the transaction, or add the scope "+
			"to compressedDMLGuardAllowlist with a reason.", strings.Join(unguarded, "\n  "))
	}
	for scope := range compressedDMLGuardAllowlist {
		if _, ok := found[scope]; !ok {
			t.Errorf("compressedDMLGuardAllowlist entry %q matches no unguarded scope; remove it", scope)
		}
	}
}

// TestCompressedTableDMLGuard_DetectsUnguardedStatements checks the scanner
// on synthetic source: unguarded statements are reported, guarded ones and
// unrelated tables are not.
func TestCompressedTableDMLGuard_DetectsUnguardedStatements(t *testing.T) {
	const src = `package x

const purgeSQL = "delete from health_monitoring_samples where user_id = $1"

func unguardedDelete(tx T) {
	tx.Exec(ctx, ` + "`DELETE FROM activity_streams WHERE activity_id = $1`" + `, id)
}

func unguardedUpdate(tx T) {
	tx.Exec(ctx, "UPDATE activity_streams t\n SET " + col + " = 1 WHERE activity_id = $1", id)
}

func unguardedClosure(db D) {
	db.WithTx(func(tx T) error {
		_, err := tx.Exec(ctx, "DELETE FROM ONLY users WHERE id = $1", id)
		return err
	})
}

func guardedDelete(tx T) {
	if err := forceCustomPlanTx(ctx, tx); err != nil {
		return
	}
	tx.Exec(ctx, "DELETE FROM activity_streams WHERE activity_id = $1", id)
}

func guardedUpdate(tx T) {
	_ = database.ConfigureStreamUpdateTx(ctx, tx)
	tx.Exec(ctx, "UPDATE activity_streams SET heart_rate = $1", hr)
}

func otherTables(tx T) {
	tx.Exec(ctx, "DELETE FROM activity_tags WHERE activity_id = $1; UPDATE activities SET title = $2", id, title)
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "synthetic.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse synthetic source: %v", err)
	}
	found := findUnguardedCompressedDML(fset, file, "synthetic.go")
	var got []string
	for scope := range found {
		got = append(got, scope)
	}
	slices.Sort(got)
	want := []string{
		"synthetic.go:purgeSQL",
		"synthetic.go:unguardedClosure",
		"synthetic.go:unguardedDelete",
		"synthetic.go:unguardedUpdate",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("unguarded scopes = %v, want %v", got, want)
	}
}
