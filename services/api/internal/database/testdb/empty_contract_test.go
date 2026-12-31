package testdb

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Check the cleanup contract without connecting to a database or dropping
// anything. The shell collector and the Go helper must use the same scope.
func TestEmptyDSNCleanupContract(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "empty.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	type query struct {
		call *ast.CallExpr
		sql  string
	}
	var roleQueries []query
	var dropDatabase, dropRole token.Pos
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		receiver, ok := selector.X.(*ast.Ident)
		if !ok || receiver.Name != "admin" {
			return true
		}
		sql := strings.Join(strings.Fields(emptySQLPrefix(t, call.Args[1])), " ")
		switch {
		case selector.Sel.Name == "Query" && strings.Contains(sql, "FROM pg_roles"):
			roleQueries = append(roleQueries, query{call, sql})
		case selector.Sel.Name == "Exec" && sql == "DROP DATABASE IF EXISTS":
			dropDatabase = call.Pos()
		case selector.Sel.Name == "Exec" && sql == "DROP ROLE":
			dropRole = call.Pos()
		}
		return true
	})
	if len(roleQueries) != 2 {
		t.Fatalf("cleanup needs a role-identity snapshot and a separate name lookup; got %d queries", len(roleQueries))
	}
	capture, resolve := roleQueries[0], roleQueries[1]
	if capture.call.Pos() >= dropDatabase || dropDatabase >= resolve.call.Pos() || resolve.call.Pos() >= dropRole {
		t.Fatal("capture role identities before dropping the database, then resolve and remove only those roles")
	}
	for _, required := range []string{
		"SELECT oid FROM pg_roles",
		"shobj_description(oid, 'pg_authid') = 'Skadia database role for ' || $1",
		"AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)",
	} {
		if !strings.Contains(capture.sql, required) {
			t.Errorf("role snapshot is missing %q", required)
		}
	}
	for _, required := range []string{
		"SELECT rolname FROM pg_roles",
		"oid = ANY($1::oid[])",
		"NOT EXISTS (SELECT FROM pg_database WHERE datname = $2)",
	} {
		if !strings.Contains(resolve.sql, required) {
			t.Errorf("role lookup is missing %q", required)
		}
	}
	if len(resolve.call.Args) != 4 {
		t.Fatal("role lookup must bind the captured identities and database name")
	}
	for i, want := range []string{"roleOIDs", "name"} {
		arg, ok := resolve.call.Args[i+2].(*ast.Ident)
		if !ok || arg.Name != want {
			t.Errorf("role lookup argument %d must be %s", i+1, want)
		}
	}
	shell, err := os.ReadFile("../../../../../scripts/test_db_internal/lib.sh")
	if err != nil {
		t.Fatal(err)
	}
	protected := "AND NOT (rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls)"
	if !strings.Contains(strings.ReplaceAll(string(shell), "r.", ""), protected) {
		t.Fatal("Go cleanup's protected-role exclusion differs from the shell collector")
	}
}

func emptySQLPrefix(t *testing.T, expr ast.Expr) string {
	t.Helper()
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			if err != nil {
				t.Fatal(err)
			}
			return text
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return emptySQLPrefix(t, expr.X)
		}
	}
	return ""
}
