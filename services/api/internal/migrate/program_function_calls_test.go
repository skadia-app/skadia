package migrate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// installation stands for the login that installs the schema. Its functions
// are open to no role.
const installation = "installation"

// ownLogin stands for the login of a server that has one of its own. It runs
// its function before it assumes a role, so no role has the right.
const ownLogin = "own login"

// purposeCalls lists the database functions that the program calls and an
// account may not run. Each names the purpose whose role runs it, the Go
// functions that call it, as "file: function", and why it is not work of
// one account. A function an account runs itself needs no entry: its right
// comes from the register of routines.
var purposeCalls = map[string]struct {
	purpose string
	callers []string
	reason  string
}{
	"public.skadia_analyze_country_boundaries()": {"maps", []string{"internal/osm/country_boundary_index.go: refreshCountryBoundaryIndexRows"},
		"refreshes the planner statistics of the country boundary index after its rows changed"},
	"public.skadia_analyze_imports()": {"upkeep", []string{"internal/database/activity_import_statistics.go: refreshActivityStatisticsTx"},
		"refreshes the planner statistics of whole tables after imports"},
	"public.skadia_cancel_worker_queries(text, interval)": {"jobs", []string{"cmd/api/server.go: cancelWorkerQueries"},
		"cancels what the database sessions of a stopping server process still run, whoever's work it is"},
	"public.skadia_document_source(uuid)": {"jobs", []string{"internal/handler/document_processed.go: Handler.HandleDocumentProcessedMessage"},
		"finds the account of a document for a notification that names only the document"},
	"public.skadia_reap_worker_sessions(double precision)": {"jobs", []string{"internal/tasks/reaper.go: Engine.reapWorkerRows"},
		"ends the database sessions of workers that stopped reporting"},
	"public.skadia_server_logins()": {installation, []string{"internal/migrate/switch_check.go: CheckSwitch"},
		"finds running services before an installation changes to its own logins"},
	"public.skadia_start_problems(bigint, boolean)": {ownLogin, []string{"internal/migrate/start_check.go: CheckServerLogin"},
		"tells a server that may read nothing whether the database is ready for it"},
	"public.skadia_writer_gone(text, inet)": {"jobs", []string{"internal/tasks/reaper.go: Engine.unstampedWriterGoneSQL"},
		"tells whether the writer of a job of any account has left the database"},
	"skadia_rules.apply_rules()": {installation, []string{"internal/migrate/migrate.go: registerTablesWithRules"},
		"applies the access rules to every table"},
	"skadia_rules.extras()": {installation, []string{"internal/migrate/migrate.go: registerTables"},
		"records the rights of registered functions after the limit of the free queries"},
	"skadia_rules.install_logins()": {installation, []string{"internal/migrate/server_logins.go: installServerLogins"},
		"creates the logins of the server processes"},
	"skadia_rules.register_tables(jsonb)": {installation, []string{"internal/migrate/migrate.go: registerTablesWithRules"},
		"records the visibility conditions of shared tables before the rules are applied"},
	"skadia_rules.start_problems(bigint)": {installation, []string{"internal/migrate/start_check.go: startProblems"},
		"checks the installed rules, roles and rights before a server opens its connections"},
	"skadia_task.configure_activity_streams(text)": {"admin", []string{
		"internal/handler/admin_settings.go: Handler.disableCompression", "internal/handler/admin_settings.go: Handler.enableCompression"},
		"changes how the stream table of all accounts is stored"},
	"skadia_task.database_size()": {"jobs", []string{"internal/geodata/steps_osm.go: DatabaseSizeFunc", "internal/tasks/run.go: Engine.diskGuard"},
		"measures the database of all accounts while a task runs, for an import under the purpose of the map data"},
	"skadia_task.decompress_streams(regclass)": {"admin", []string{"internal/handler/admin_settings.go: Handler.disableCompression"},
		"unpacks stored stream partitions of all accounts"},
}

var (
	sqlNotCode   = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*|'(?:[^']|'')*'`)
	sqlCallShape = regexp.MustCompile(`(?i)(?:\b([a-z_][a-z0-9_]*)\s*\.\s*)?\b([a-z_][a-z0-9_]*)\s*\(`)
)

// sqlCalls returns the functions a statement calls, with their schema. A
// name inside a quoted value, such as a signature that a statement looks up
// or a right it asks about, is no call. A name without a schema is looked
// up in public, where the search path of every program session finds it.
func sqlCalls(sql string) (calls []string) {
	for _, m := range sqlCallShape.FindAllStringSubmatch(sqlNotCode.ReplaceAllString(sql, " "), -1) {
		schema := strings.ToLower(m[1])
		if schema == "" {
			schema = "public"
		}
		calls = append(calls, schema+"."+strings.ToLower(m[2]))
	}
	return calls
}

func TestSQLCalls(t *testing.T) {
	got := sqlCalls(`SELECT public.first($1), second (a), skadia_task . third()
        -- fourth() in a comment
        /* fifth() */ FROM t WHERE has_function_privilege('sixth(uuid)', 'EXECUTE') AND x = 'it''s seventh()'`)
	want := []string{"public.first", "public.second", "skadia_task.third", "public.has_function_privilege"}
	if !slices.Equal(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
}

// goFunction names a function as the list of callers does.
func goFunction(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	receiver := d.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + d.Name.Name
	}
	return d.Name.Name
}

// stringsIn returns the string constants written inside a piece of source.
func stringsIn(n ast.Node) (found []string) {
	for part := range ast.Preorder(n) {
		if lit, ok := part.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			text, _ := strconv.Unquote(lit.Value)
			found = append(found, text)
		}
	}
	return found
}

// Every database function the program calls is one an account may run, or
// it is listed with the purpose its callers work under, that purpose may
// run it, and only the listed Go functions call it. A new caller, a missing
// right and an entry that no longer applies all fail. A function with the
// rights of its caller that an account runs, or that a trigger runs for
// it, calls nothing closed to the account either.
//
// The test reads the names of functions in the text of statements. It does
// not see:
//   - a name put together at run time or written inside a quoted value,
//     such as a statement a database function builds and executes;
//   - which schema a name without one resolves to: it counts as public;
//   - whether a listed Go function works under its purpose when it runs,
//     and who runs a statement that a function only returns. The place of
//     a call is the function that holds the statement or names its
//     constant; the purpose is for the review of the entry;
//   - calls in views, row rules, column defaults and in database functions
//     that run with the rights of their owner;
//   - the roles of the assistant: it asks for the account role only.
func TestProgramFunctionCalls(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	// Every function of the application, and whether an account may run it.
	type routine struct {
		Name, Signature  string
		Account          bool
		Purposes         []string
		Trigger, Definer bool
		Source           string
	}
	rows, err := pool.Query(ctx, `SELECT n.nspname||'.'||p.proname, n.nspname||'.'||p.proname||'('||oidvectortypes(p.proargtypes)||')',
            (SELECT has_schema_privilege(dbrole, n.oid, 'USAGE') AND has_function_privilege(dbrole, p.oid, 'EXECUTE')
                FROM skadia_rules.identities WHERE id='account'),
            ARRAY(SELECT id FROM skadia_rules.identities WHERE task AND has_schema_privilege(dbrole, n.oid, 'USAGE')
                AND has_function_privilege(dbrole, p.oid, 'EXECUTE') ORDER BY id),
            p.prorettype IN ('trigger'::regtype, 'event_trigger'::regtype), p.prosecdef, p.prosrc
        FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace JOIN skadia_rules.application_schemas app ON app.oid=n.oid
        WHERE p.prokind IN ('f','p')
            AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid='pg_proc'::regclass AND d.objid=p.oid AND d.deptype='e')`)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[routine])
	if err != nil || len(listed) < 100 {
		t.Fatalf("functions of the application: %d, %v", len(listed), err)
	}
	// By schema and name: the signatures a statement cannot call as an
	// account, and the names of which no signature is open to it.
	closed, open := map[string][]string{}, map[string]bool{}
	for _, r := range listed {
		switch {
		case r.Trigger:
		case r.Account:
			open[r.Name] = true
		default:
			closed[r.Name] = append(closed[r.Name], r.Signature)
		}
	}
	closedCalls := func(sql string) (signatures []string) {
		for _, name := range sqlCalls(sql) {
			signatures = append(signatures, closed[name]...)
		}
		return signatures
	}
	for _, r := range listed {
		if r.Definer || !r.Account && !r.Trigger {
			continue
		}
		for _, name := range slices.Compact(slices.Sorted(slices.Values(sqlCalls(r.Source)))) {
			if len(closed[name]) > 0 && !open[name] {
				t.Errorf("%s works with the rights of its caller and calls %s, which an account may not run", r.Signature, name)
			}
		}
	}

	// The places of the program that call a function an account may not
	// run: the Go functions with such a statement and the statement files
	// the program embeds. The migrations are not the program.
	callers := map[string][]string{}
	called := func(place string, signatures []string) {
		for _, signature := range signatures {
			if !slices.Contains(callers[signature], place) {
				callers[signature] = append(callers[signature], place)
			}
		}
	}
	packages := map[string][]string{}
	root := os.DirFS("../..")
	err = fs.WalkDir(root, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if file == "internal/database/testdb" || file == "internal/osm/osmtest" || file == "internal/migrate/migrations" ||
				d.Name() == "vendor" || d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(file, ".sql"):
			src, err := fs.ReadFile(root, file)
			called(file, closedCalls(string(src)))
			return err
		case strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go"):
			packages[path.Dir(file)] = append(packages[path.Dir(file)], file)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, files := range packages {
		// A statement kept in a constant of the package is called where a
		// function names the constant.
		constants := map[string][]string{}
		functions := map[string][]*ast.FuncDecl{}
		for _, file := range files {
			src, err := fs.ReadFile(root, file)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range parsed.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					functions[file] = append(functions[file], d)
					for _, sql := range stringsIn(d) {
						called(file+": "+goFunction(d), closedCalls(sql))
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						value, ok := spec.(*ast.ValueSpec)
						var signatures []string
						for _, sql := range stringsIn(spec) {
							signatures = append(signatures, closedCalls(sql)...)
						}
						if !ok || len(signatures) == 0 {
							continue
						}
						for _, name := range value.Names {
							if name.IsExported() {
								t.Errorf("%s: %s holds a call of %v. Keep the statement in its package, so that its callers are found", file, name.Name, signatures)
							}
							constants[name.Name] = signatures
						}
					}
				}
			}
		}
		if len(constants) == 0 {
			continue
		}
		for file, declared := range functions {
			for _, d := range declared {
				for part := range ast.Preorder(d) {
					if name, ok := part.(*ast.Ident); ok {
						called(file+": "+goFunction(d), constants[name.Name])
					}
				}
			}
		}
	}

	for _, signature := range slices.Sorted(maps.Keys(callers)) {
		slices.Sort(callers[signature])
		entry, ok := purposeCalls[signature]
		if !ok {
			t.Errorf("%s is called in %v and an account may not run it. Give the account the right in the register of routines, if the function works with the rights of its caller, or list the call here with the purpose it runs under", signature, callers[signature])
			continue
		}
		if !slices.Equal(callers[signature], entry.callers) {
			t.Errorf("%s is called in %v, listed are %v. Check that each caller works under the purpose %s", signature, callers[signature], entry.callers, entry.purpose)
		}
	}
	for signature, entry := range purposeCalls {
		if entry.reason == "" {
			t.Errorf("%s: say why this is not work of one account", signature)
		}
		at := slices.IndexFunc(listed, func(r routine) bool { return r.Signature == signature })
		switch {
		case at < 0:
			t.Errorf("%s: remove the entry, the function is gone", signature)
		case listed[at].Account:
			t.Errorf("%s: remove the entry, an account may run the function", signature)
		case len(callers[signature]) == 0:
			t.Errorf("%s: remove the entry, the program does not call the function", signature)
		case (entry.purpose == installation || entry.purpose == ownLogin) && len(listed[at].Purposes) > 0:
			t.Errorf("%s: a function of the installation is open to %v", signature, listed[at].Purposes)
		case entry.purpose != installation && entry.purpose != ownLogin && !slices.Contains(listed[at].Purposes, entry.purpose):
			t.Errorf("%s: the purpose %s may not run the function, only %v", signature, entry.purpose, listed[at].Purposes)
		}
	}
}
