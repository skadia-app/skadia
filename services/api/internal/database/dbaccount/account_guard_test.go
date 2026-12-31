package dbaccount

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Names inside SQL string constants are data: a function signature given to
// a privilege check, or a relation name given to a catalog function.
var sqlString = regexp.MustCompile(`'(?:[^']|'')*'`)
var setConfigCall = regexp.MustCompile(`(?i)\bset_config\s*\(`)

// A constant that ends with the schema puts it in front of a name that the
// program appends.
var schemaPrefix = regexp.MustCompile(`(?i)\bpublic\s*\.\s*"?$`)

// databasePackages are the imports that make a package one with database access.
var databasePackages = regexp.MustCompile(`^"(?:database/sql|github\.com/jackc/pgx/v5(?:/.*)?|github\.com/skadia-app/skadia/services/api/internal/database(?:/dbaccount)?)"$`)

// accountUses lists where one file goes past the helpers of account
// binding: set_config calls, a fixed schema in front of a view of the bound
// search path, and, if work is set, work that is started or given a context
// of its own without the starter (Go, GoManaged, After, Detach). A start is
// a go statement, a timer, or a call of another starter: any method or
// function named Go, which hands its work no identity, and shutdown.Service.
func accountUses(path string, src []byte, work bool, views *regexp.Regexp) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, decl := range file.Decls {
		owner := "global"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			owner = fn.Name.Name
			if fn.Recv != nil {
				owner = types.ExprString(fn.Recv.List[0].Type) + "." + owner
			}
		}
		purposed := map[ast.Expr]bool{}
		for n := range ast.Preorder(decl) {
			switch e := n.(type) {
			case *ast.GoStmt:
				if work {
					counts[owner+":go"]++
				}
			case *ast.CallExpr:
				fun := types.ExprString(e.Fun)
				if sel, ok := e.Fun.(*ast.SelectorExpr); ok && work && fun != "dbaccount.Go" && (sel.Sel.Name == "Go" || fun == "shutdown.Service") {
					counts[owner+":start"]++
				}
				switch fun {
				case "dbaccount.System":
					// Work that names its purpose at once carries an identity.
					purposed[e.Args[0]] = true
				case "context.Background", "context.TODO":
					if work && !purposed[e] {
						counts[owner+":background"]++
					}
				case "time.AfterFunc":
					if work {
						counts[owner+":timer"]++
					}
				}
			case *ast.BasicLit:
				if e.Kind != token.STRING {
					continue
				}
				sql, _ := strconv.Unquote(e.Value)
				sql = sqlString.ReplaceAllString(sqlComment.ReplaceAllString(sql, " "), "''")
				counts[owner+":set_config"] += len(setConfigCall.FindAllString(sql, -1))
				if views != nil {
					for _, m := range views.FindAllStringSubmatch(sql, -1) {
						counts[owner+":schema:"+strings.ToLower(m[1])]++
					}
					if schemaPrefix.MatchString(sql) {
						counts[owner+":schema:(appended name)"]++
					}
				}
			}
		}
	}
	var uses []string
	for op, n := range counts {
		switch {
		case n == 1:
			uses = append(uses, op)
		case n > 1:
			uses = append(uses, fmt.Sprintf("%s x%d", op, n))
		}
	}
	slices.Sort(uses)
	return uses, nil
}

// programSources reads the Go sources of the program without its tests and
// test helpers, by path below services/api.
func programSources(t *testing.T) map[string][]byte {
	t.Helper()
	root := os.DirFS("../../..")
	sources := map[string][]byte{}
	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "internal/database/testdb" || path == "internal/osm/osmtest" || d.Name() == "vendor" || d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			sources[path], err = fs.ReadFile(root, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

// accountExceptions reads testdata/account-exceptions.txt.
func accountExceptions(t *testing.T, schema bool) map[string]bool {
	t.Helper()
	listed, err := os.ReadFile("testdata/account-exceptions.txt")
	if err != nil {
		t.Fatal(err)
	}
	sites, err := listedExceptions(string(listed), schema)
	if err != nil {
		t.Fatal(err)
	}
	return sites
}

// listedExceptions reads the list of exceptions: each line names one site
// and, after " # ", the reason of that site. A reason is a sentence, not a
// mark: a line without one of its own is refused.
func listedExceptions(listed string, schema bool) (map[string]bool, error) {
	sites := map[string]bool{}
	for line := range strings.SplitSeq(listed, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		site, reason, _ := strings.Cut(line, " # ")
		switch {
		case len(strings.Fields(reason)) < 4:
			return nil, fmt.Errorf("%s: give the reason of this site after \" # \" on its line", site)
		case sites[site]:
			return nil, fmt.Errorf("%s: listed twice", site)
		case strings.Contains(site, ":schema:") == schema:
			sites[site] = true
		}
	}
	return sites, nil
}

func checkAccountUses(t *testing.T, allowed map[string]bool, path string, uses []string, hint string) {
	t.Helper()
	for _, op := range uses {
		site := path + " " + op
		if !allowed[site] {
			t.Errorf("%s: %s. Review any necessary exception, with its reason, in testdata/account-exceptions.txt", site, hint)
		}
		delete(allowed, site)
	}
}

// Settings go through SetLocal, because the account role may not call
// set_config. Work that outlives its caller starts through Go, GoManaged or
// After, which keep the identity of the caller and count the work; a context
// of its own comes from Detach.
func TestAccountBoundaries(t *testing.T) {
	sources := programSources(t)
	withDatabase := map[string]bool{}
	for path, src := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		// Command-line tools other than the server have no requests.
		if dir := filepath.Dir(path); strings.HasPrefix(dir, "internal/") || dir == "cmd/api" {
			for _, imp := range file.Imports {
				withDatabase[dir] = withDatabase[dir] || databasePackages.MatchString(imp.Path.Value)
			}
		}
	}
	allowed := accountExceptions(t, false)
	for path, src := range sources {
		dir := filepath.Dir(path)
		if dir == "internal/database/dbaccount" {
			continue
		}
		uses, err := accountUses(path, src, withDatabase[dir], nil)
		if err != nil {
			t.Fatal(err)
		}
		checkAccountUses(t, allowed, path, uses, "use dbaccount.SetLocal for settings, and dbaccount.Go, GoManaged, After and Detach for work that outlives its caller")
	}
	for site := range allowed {
		t.Errorf("%s: remove obsolete exception from testdata/account-exceptions.txt", site)
	}
}

// A statement that names the schema of a table reads past the view that the
// bound search path puts in front of it, and is refused for an account. That
// holds for every session, bound or not: a name without a schema resolves to
// the same table where no view stands in front of it.
func TestFixedSchemaNames(t *testing.T) {
	rows, err := testdb.Open(t).Query(t.Context(), `SELECT DISTINCT c.relname::text FROM pg_class c
		WHERE c.relnamespace IN ('skadia_account'::regnamespace, 'skadia_task'::regnamespace) AND c.relkind = 'v'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, regexp.QuoteMeta(name))
	}
	if err := rows.Err(); err != nil || len(names) < 40 {
		t.Fatalf("views of the bound search path: %d, %v", len(names), err)
	}
	views := regexp.MustCompile(`(?i)\bpublic\s*\.\s*"?(` + strings.Join(names, "|") + `)\b`)
	allowed := accountExceptions(t, true)
	for path, src := range programSources(t) {
		uses, err := accountUses(path, src, false, views)
		if err != nil {
			t.Fatal(err)
		}
		uses = slices.DeleteFunc(uses, func(op string) bool { return !strings.Contains(op, ":schema:") })
		checkAccountUses(t, allowed, path, uses, "leave the schema to the search path")
	}
	for site := range allowed {
		t.Errorf("%s: remove obsolete exception from testdata/account-exceptions.txt", site)
	}
}

func TestAccountUses(t *testing.T) {
	src := []byte(`package sample
 func (a A) f(){ go run(); go run(); _ = context.Background(); _ = dbaccount.System(context.Background(), dbaccount.Jobs)
 time.AfterFunc(d, run); wg.Go(run); shutdown.Service("loop", run); dbaccount.Go(ctx, run); dbaccount.GoManaged(ctx, "id", run)
 _ = context.WithoutCancel(ctx) }
 func settings(){ _ = "SELECT set_config('lock_timeout', $1, true)"; _ = "PERFORM set_config ('a','b',true) -- set_config("
 _ = "SELECT has_function_privilege('pg_catalog.set_config(text,text,boolean)', 'EXECUTE')" }
 func schema(){ _ = "SELECT 1 FROM public.health_snapshots JOIN Public.Segments s ON true JOIN public.activities a ON true"
 _ = "SELECT to_regclass('public.segments'), show_chunks('public.health_snapshots')" }
 func prefix(tx T) string { if bound(tx) { return "" }; return "public." }`)
	views := regexp.MustCompile(`(?i)\bpublic\s*\.\s*"?(health_snapshots|segments)\b`)
	got, err := accountUses("sample.go", src, true, views)
	want := "A.f:background, A.f:go x2, A.f:start x2, A.f:timer, prefix:schema:(appended name), schema:schema:health_snapshots, schema:schema:segments, settings:set_config x2"
	if err != nil || strings.Join(got, ", ") != want {
		t.Fatalf("got %q: %v", strings.Join(got, ", "), err)
	}
	if got, err = accountUses("sample.go", src, false, nil); err != nil || strings.Join(got, ", ") != "settings:set_config x2" {
		t.Fatalf("without work: %q, %v", strings.Join(got, ", "), err)
	}

	list := "# heading\na.go f:go # Joined before the function returns.\nb.go g:schema:segments # Reads the table of the login on purpose.\n"
	if sites, err := listedExceptions(list, false); err != nil || len(sites) != 1 || !sites["a.go f:go"] {
		t.Fatalf("listed sites: %v, %v", sites, err)
	}
	for _, bad := range []string{"c.go h:go\n", "c.go h:go # see above\n", "a.go f:go # Listed a second time here.\n"} {
		if _, err := listedExceptions(list+bad, false); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
