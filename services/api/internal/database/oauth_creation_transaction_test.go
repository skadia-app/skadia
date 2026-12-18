package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// Keep stale-link cleanup inside the new-account transaction so every denied
// creation rolls back cleanup as well. This guard never opens a database.
func TestOAuthCreationCleanupUsesCreationTransaction(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "user.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "GetOrCreateUserByOAuthSeeded" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sql, ok := call.Args[1].(*ast.BasicLit)
			if !ok || !strings.Contains(sql.Value, "DELETE FROM oauth_connections") {
				return true
			}
			found = true
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				t.Fatal("cleanup must use the creation transaction")
			}
			receiver, ok := selector.X.(*ast.Ident)
			if !ok || receiver.Name != "tx" || selector.Sel.Name != "Exec" {
				t.Error("cleanup must use the creation transaction")
			}
			return true
		})
	}
	if !found {
		t.Fatal("expected transactional stale-link cleanup")
	}
}
