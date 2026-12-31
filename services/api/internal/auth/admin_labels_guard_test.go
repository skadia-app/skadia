package auth

// The admin pages name registration sources, audit events and background jobs
// from lists of the frontend. These tests read what the server writes and
// compare, so that a new code cannot reach the pages without a name.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

const labelFrontend = "../../../../frontend/src/"

func TestAuditEventsHaveNames(t *testing.T) {
	written := writtenAuditEvents(t)
	listed := frontendList(t, "pages/admin/AdminAuditLogPage.tsx", `(?s)const EVENT_TYPES = \[(.*?)\]`, `'([^']+)'`)
	sameCodes(t, "audit event", written, listed)
	textsInEveryLanguage(t, written, func(code string) string { return "adminAuditLog.events." + code })
}

func TestRegistrationSourcesHaveNames(t *testing.T) {
	written := writtenRegistrationSources(t)
	listed := frontendList(t, "pages/admin/users/AdminUsersTable.tsx",
		`(?s)REGISTRATION_SOURCE_KEYS = new Set\(\[(.*?)\]\)`, `'([^']+)'`)
	sameCodes(t, "registration source", written, listed)
	textsInEveryLanguage(t, written, func(code string) string { return "adminUsers.registrationSources." + code })
}

func TestJobKindsHaveNames(t *testing.T) {
	listed := frontendList(t, "lib/jobLabels.ts",
		`(?s)JOB_TYPE_LABEL_KEYS: Record<string, string> = \{(.*?)\n\}`, `(?m)^\s*'?([a-z_.]+)'?:`)
	for _, kind := range database.JobKinds() {
		if !slices.Contains(listed, kind) {
			t.Errorf("job kind %s has no name in JOB_TYPE_LABEL_KEYS", kind)
		}
	}
}

func TestMaintenanceTasksHaveTexts(t *testing.T) {
	raw, err := os.ReadFile("../../cmd/api/tasks_wiring.go")
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`"maintenance\.([a-z_]+)"`).FindAllStringSubmatch(string(raw), -1)
	if len(keys) == 0 {
		t.Fatal("no maintenance task keys found")
	}
	for _, key := range keys {
		for _, text := range []string{"label", "description"} {
			textsInEveryLanguage(t, []string{key[1]}, func(code string) string {
				return "tasks.catalog.maintenance_" + code + "." + text
			})
		}
	}
}

func sameCodes(t *testing.T, what string, written, listed []string) {
	t.Helper()
	for _, code := range written {
		if !slices.Contains(listed, code) {
			t.Errorf("the server writes %s %q, the frontend does not know it", what, code)
		}
	}
	for _, code := range listed {
		if !slices.Contains(written, code) {
			t.Errorf("the frontend lists %s %q, the server does not write it", what, code)
		}
	}
}

func frontendList(t *testing.T, file, block, entry string) []string {
	t.Helper()
	raw, err := os.ReadFile(labelFrontend + file)
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(block).FindSubmatch(raw)
	if found == nil {
		t.Fatalf("%s: list not found", file)
	}
	var codes []string
	for _, m := range regexp.MustCompile(entry).FindAllSubmatch(found[1], -1) {
		codes = append(codes, string(m[1]))
	}
	return codes
}

func textsInEveryLanguage(t *testing.T, codes []string, path func(string) string) {
	t.Helper()
	files, err := filepath.Glob(labelFrontend + "i18n/locales/*.json")
	if err != nil || len(files) != 5 {
		t.Fatalf("locale files = %v, %v; want 5", files, err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]any
		if err := json.Unmarshal(raw, &catalog); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, code := range codes {
			var node any = catalog
			for part := range strings.SplitSeq(path(code), ".") {
				object, _ := node.(map[string]any)
				node = object[part]
			}
			if text, _ := node.(string); text == "" {
				t.Errorf("%s: no text for %s", filepath.Base(file), path(code))
			}
		}
	}
}

// serverFunctions returns every function of the server, outside of tests. A
// declaration outside of functions, a query held in a constant for example, is
// returned as a function of its own.
func serverFunctions(t *testing.T) []*ast.FuncDecl {
	t.Helper()
	var functions []*ast.FuncDecl
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" || entry.Name() == "testdb" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				switch decl := decl.(type) {
				case *ast.FuncDecl:
					if decl.Body != nil {
						functions = append(functions, decl)
					}
				case *ast.GenDecl:
					functions = append(functions, &ast.FuncDecl{
						Name: ast.NewIdent("declaration in " + path),
						Type: &ast.FuncType{Params: &ast.FieldList{}},
						Body: &ast.BlockStmt{List: []ast.Stmt{&ast.DeclStmt{Decl: decl}}},
					})
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return functions
}

// calledName is the name of the called function or method.
func calledName(call *ast.CallExpr) string {
	if name, ok := call.Fun.(*ast.Ident); ok {
		return name.Name
	}
	return mailPreflightCallName(call)
}

// paramIndex is the position of a named parameter, or -1.
func paramIndex(function *ast.FuncDecl, name string) int {
	index := 0
	for _, field := range function.Type.Params.List {
		for _, param := range field.Names {
			if param.Name == name {
				return index
			}
			index++
		}
	}
	return -1
}

// argumentCodes reads the codes an argument can hold: a literal, a local
// variable that only gets literals, or the parameter a forwarder passes on.
func argumentCodes(t *testing.T, function *ast.FuncDecl, arg ast.Expr, forwarders map[string]int) []string {
	t.Helper()
	if code, ok := stringLiteral(arg); ok {
		return []string{code}
	}
	name, ok := arg.(*ast.Ident)
	if !ok {
		t.Errorf("%s: a code this test cannot read", function.Name.Name)
		return nil
	}
	if index, forwarder := forwarders[function.Name.Name]; forwarder && paramIndex(function, name.Name) == index {
		return nil
	}
	var codes []string
	assigned, unreadable := false, false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		assignment, ok := node.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for i, left := range assignment.Lhs {
			if ident, ok := left.(*ast.Ident); !ok || ident.Name != name.Name {
				continue
			}
			assigned = true
			if i < len(assignment.Rhs) {
				if code, ok := stringLiteral(assignment.Rhs[i]); ok {
					codes = append(codes, code)
					continue
				}
			}
			unreadable = true
		}
		return true
	})
	if !assigned || unreadable {
		t.Errorf("%s: the codes of %q cannot be read", function.Name.Name, name.Name)
	}
	return codes
}

func stringLiteral(expr ast.Expr) (string, bool) {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

func writtenAuditEvents(t *testing.T) []string {
	t.Helper()
	// Position of the event code in the calls that write an audit entry.
	writers := map[string]int{
		"LogAuthEvent":          2,
		"LogAuthEventStrict":    2,
		"logEvent":              1,
		"auditAdminSettings":    2,
		"logEmailTemplateAudit": 3,
		"logAccessEvent":        2,
	}
	statement := regexp.MustCompile(`INSERT INTO auth_audit_log[^)]*\)\s*VALUES\s*\(\s*[^,]+,\s*(?:'([a-z_]+)'|\$\d+)`)
	codes := map[string]bool{}
	for _, function := range serverFunctions(t) {
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				index, writes := writers[calledName(node)]
				if writes && index < len(node.Args) {
					for _, code := range argumentCodes(t, function, node.Args[index], writers) {
						codes[code] = true
					}
				}
			case *ast.BasicLit:
				query, ok := stringLiteral(node)
				if !ok || !strings.Contains(query, "INSERT INTO auth_audit_log") {
					return true
				}
				found := statement.FindStringSubmatch(query)
				switch {
				case found != nil && found[1] != "":
					codes[found[1]] = true
				case found == nil || function.Name.Name != "LogAuthEventStrict":
					t.Errorf("%s: an audit statement this test cannot read", function.Name.Name)
				}
			}
			return true
		})
	}
	for _, code := range migrationAuditEvents(t) {
		codes[code] = true
	}
	return slices.Sorted(maps.Keys(codes))
}

// Migrations record what they changed in the audit log as well.
func migrationAuditEvents(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("../migrate/migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migrations = %d, %v", len(files), err)
	}
	statement := regexp.MustCompile(`INSERT INTO auth_audit_log\s*\([^)]*\)\s*(?:SELECT|VALUES\s*\()\s*NULL,\s*'([a-z_]+)'`)
	var codes []string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := statement.FindAllStringSubmatch(string(raw), -1)
		if len(found) != strings.Count(string(raw), "INSERT INTO auth_audit_log") {
			t.Errorf("%s: an audit statement this test cannot read", filepath.Base(file))
		}
		for _, m := range found {
			codes = append(codes, m[1])
		}
	}
	return codes
}

// A registration source is the literal of the statement that creates the
// account, the argument for its registrationSrc parameter, or the name of the
// sign-in provider.
func writtenRegistrationSources(t *testing.T) []string {
	t.Helper()
	functions := serverFunctions(t)
	creators := map[string]int{}
	for _, function := range functions {
		if index := paramIndex(function, "registrationSrc"); index >= 0 {
			creators[function.Name.Name] = index
		}
	}
	literal := regexp.MustCompile(`'([a-z_]+)'`)
	codes := map[string]bool{}
	for _, function := range functions {
		ast.Inspect(function.Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				index, creates := creators[calledName(node)]
				if creates && index < len(node.Args) {
					for _, code := range argumentCodes(t, function, node.Args[index], creators) {
						codes[code] = true
					}
				}
			case *ast.BasicLit:
				query, ok := stringLiteral(node)
				if !ok || !strings.Contains(query, "INSERT INTO users") || !strings.Contains(query, "registration_source") {
					return true
				}
				_, values, _ := strings.Cut(query, "VALUES")
				for _, m := range literal.FindAllStringSubmatch(values, -1) {
					codes[m[1]] = true
				}
			case *ast.SwitchStmt:
				if tag, ok := node.Tag.(*ast.Ident); !ok || tag.Name != "provider" || function.Name.Name != "SocialCallback" {
					return true
				}
				for _, clause := range node.Body.List {
					for _, expr := range clause.(*ast.CaseClause).List {
						if code, ok := stringLiteral(expr); ok {
							codes[code] = true
						}
					}
				}
			}
			return true
		})
	}
	return slices.Sorted(maps.Keys(codes))
}
