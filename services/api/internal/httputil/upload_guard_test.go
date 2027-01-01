package httputil

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// ordinaryUploads read a form with files in the ordinary time of a request.
var ordinaryUploads = map[string]string{
	"HandleImportProfiles":       "profiles are small text files",
	"HandleUploadBrouterProfile": "profiles are small text files",
}

func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

// requestParams returns the names of the *http.Request parameters of fn.
func requestParams(fn *ast.FuncDecl) map[string]bool {
	names := map[string]bool{}
	for _, field := range fn.Type.Params.List {
		ptr, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		if sel, ok := ptr.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Request" {
			for _, name := range field.Names {
				names[name.Name] = true
			}
		}
	}
	return names
}

// copiesBody reports whether call copies the raw body of a request to
// somewhere else. Small bodies are decoded or read instead.
func copiesBody(call *ast.CallExpr, requests map[string]bool) bool {
	switch calledName(call) {
	case "Copy", "CopyN", "CopyBuffer", "ReadFrom":
	default:
		return false
	}
	found := false
	for _, arg := range call.Args {
		ast.Inspect(arg, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Body" {
				if x, ok := sel.X.(*ast.Ident); ok && requests[x.Name] {
					found = true
				}
			}
			return true
		})
	}
	return found
}

// uploadCalls describes how a function deals with uploaded files.
type uploadCalls struct {
	read     token.Pos // the first call that reads a file, or token.NoPos
	accepted token.Pos // the first AcceptUpload, or token.NoPos
	answered bool      // it knows the answer to a stalled upload
	removed  token.Pos // the first removeFormFiles, or token.NoPos
}

func findUploadCalls(fn *ast.FuncDecl) uploadCalls {
	var calls uploadCalls
	requests := requestParams(fn)
	first := func(pos *token.Pos, call *ast.CallExpr) {
		if *pos == token.NoPos || call.Pos() < *pos {
			*pos = call.Pos()
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch calledName(call) {
		case "ParseMultipartForm", "MultipartReader":
			first(&calls.read, call)
		case "AcceptUpload":
			first(&calls.accepted, call)
		case "removeFormFiles":
			first(&calls.removed, call)
		case "WriteUploadStalled", "writeImportUploadEnded":
			calls.answered = true
		default:
			if copiesBody(call, requests) {
				first(&calls.read, call)
			}
		}
		return true
	})
	return calls
}

// A handler that takes files without AcceptUpload loses every file that takes
// longer than the read timeout of the server.
func TestEveryFileUploadIsAccepted(t *testing.T) {
	t.Parallel()
	found := map[string]bool{}
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				calls := findUploadCalls(fn)
				if calls.read == token.NoPos {
					continue
				}
				found[fn.Name.Name] = true
				if ordinaryUploads[fn.Name.Name] != "" {
					continue
				}
				if calls.accepted == token.NoPos || calls.accepted > calls.read {
					t.Errorf("%s: %s reads a file without httputil.AcceptUpload before it", files.Position(calls.read), fn.Name.Name)
				}
				if calls.removed > calls.read {
					t.Errorf("%s: %s must defer removeFormFiles before it reads the form", files.Position(calls.removed), fn.Name.Name)
				}
				if !calls.answered {
					t.Errorf("%s: %s does not answer a stalled upload with httputil.WriteUploadStalled", files.Position(calls.read), fn.Name.Name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// One example for each way to read a file, and no exception without use.
	for _, name := range []string{"Upload", "DataImport", "DataImportMultipartPart"} {
		if !found[name] {
			t.Errorf("did not recognize %s as a handler that takes files", name)
		}
	}
	for name := range ordinaryUploads {
		if !found[name] {
			t.Errorf("%s no longer reads a form, remove the exception", name)
		}
	}
}
