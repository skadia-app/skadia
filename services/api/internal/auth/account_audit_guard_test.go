package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"
)

// The database also cleans events from older writers. Inspect the arguments
// at the call sites so that this rule cannot mask a regression in the API.
func TestAccountAuditDetailKeys(t *testing.T) {
	for _, tc := range []struct {
		file, event string
		keys        []string
	}{
		{"../../cmd/api/bootstrap_admin.go", "bootstrap_admin_created", nil},
		{"handler_change_email.go", "email_changed", nil},
		{"handler_admin.go", "admin_delete_user", []string{"target_user_id"}},
		{"handler_admin_create.go", "admin_create_user", []string{"method", "target_user_id"}},
	} {
		t.Run(tc.event, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), tc.file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for node := range ast.Preorder(file) {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					continue
				}
				// logEvent is LogAuthEvent without the context.
				args := call.Args
				if mailPreflightCallName(call) == "LogAuthEvent" && len(args) == 6 {
					args = args[1:]
				} else if mailPreflightCallName(call) != "logEvent" || len(args) != 5 {
					continue
				}
				event, ok := args[1].(*ast.BasicLit)
				if !ok || event.Value != strconv.Quote(tc.event) {
					continue
				}
				found = true
				if got := accountAuditKeys(t, args[4]); !slices.Equal(got, tc.keys) {
					t.Errorf("detail keys = %v, want %v", got, tc.keys)
				}
			}
			if !found {
				t.Fatal("missing audit writer")
			}
		})
	}
}

func accountAuditKeys(t *testing.T, details ast.Expr) []string {
	t.Helper()
	if id, ok := details.(*ast.Ident); ok && id.Name == "nil" {
		return nil
	}
	fields, ok := details.(*ast.CompositeLit)
	if !ok {
		t.Fatal("expected explicit audit fields")
	}
	var keys []string
	for _, field := range fields.Elts {
		pair, ok := field.(*ast.KeyValueExpr)
		if !ok {
			t.Fatal("expected an audit key and value")
		}
		key, err := strconv.Unquote(mailPreflightSource(t, pair.Key))
		if err != nil {
			t.Fatal("expected a literal audit key")
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
