package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

func TestPasswordRegistrationCapturesPolicyOnce(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "handler_register.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Register" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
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
			if value == "registration.mode" {
				reads++
			}
			return true
		})
	}
	if reads != 1 {
		t.Fatalf("registration must use one policy snapshot, got %d reads", reads)
	}
}
