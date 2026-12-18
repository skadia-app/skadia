package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestAuthURLConsumersUseValidatedAccessor(t *testing.T) {
	for _, name := range []string{"mail.go", "handler_social.go"} {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Get" {
				return true
			}
			key, ok := call.Args[0].(*ast.BasicLit)
			if !ok {
				return true
			}
			value, _ := strconv.Unquote(key.Value)
			if value == "app.url" {
				t.Errorf("%s must resolve destinations through AppURL", name)
			}
			return true
		})
	}
}
