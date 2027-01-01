package strict

import (
	"fmt"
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
	"testing/fstest"
)

const module = "github.com/skadia-app/skadia/services/api/"

// owners are the packages whose tests work on the schema, the switch or the
// helpers themselves. They act as the owner of the database, never as an account.
var owners = []string{"internal/database/dbaccount", "internal/database/testdb", "internal/database/testdb/strict",
	"internal/migrate", "internal/migrate/migrations"}

var testName = regexp.MustCompile(`^(Test|Benchmark|Fuzz)([^a-z]|$)`)

// function is what one declaration does on its own, and after reach also
// through the functions it uses.
type function struct {
	file   string
	test   bool     // a test of the package, not a helper
	opens  bool     // asks for the address of the test database
	strict bool     // uses this package or the strict mode of dbaccount
	pool   bool     // fills a Pool field
	uses   []string // "directory name" of the functions it names
}

// scan reads the test code below root: test files, and packages that exist
// for tests. It returns the functions by "directory name". Calls are followed
// by name, not by type.
func scan(root fs.FS) (map[string]*function, error) {
	funcs := map[string]*function{}
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "vendor" || d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := fs.ReadFile(root, p)
		if err != nil {
			return err
		}
		return read(funcs, p, src)
	})
	if err != nil {
		return nil, err
	}
	reach(funcs)
	return funcs, nil
}

func read(funcs map[string]*function, p string, src []byte) error {
	isTest := strings.HasSuffix(p, "_test.go")
	// The parser resolves local names, so that a variable is not taken for the
	// function of the same name.
	mode := parser.Mode(0)
	if !isTest {
		mode = parser.ImportsOnly
	}
	file, err := parser.ParseFile(token.NewFileSet(), p, src, mode)
	if err != nil {
		return err
	}
	dir := path.Dir(p)
	packages, forTests := map[string]string{}, isTest
	for _, imp := range file.Imports {
		name, _ := strconv.Unquote(imp.Path.Value)
		forTests = forTests || name == "testing"
		name, ours := strings.CutPrefix(name, module)
		if !ours {
			continue
		}
		alias := path.Base(name)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "." {
			return fmt.Errorf("%s: qualify the import of %s", p, name)
		}
		packages[alias] = name
	}
	if !forTests {
		return nil
	}
	if !isTest {
		if file, err = parser.ParseFile(token.NewFileSet(), p, src, 0); err != nil {
			return err
		}
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil {
			// Methods are found by their name alone.
			name = "." + name
		}
		f := funcs[dir+" "+name]
		if f == nil {
			f = &function{file: p}
			funcs[dir+" "+name] = f
		}
		f.test = f.test || isTest && fn.Recv == nil && name != "TestMain" && testName.MatchString(name)
		// Names that do not refer to a function of this directory.
		other := map[*ast.Ident]bool{fn.Name: true}
		for n := range ast.Preorder(fn) {
			switch x := n.(type) {
			case *ast.Ident:
				// Also a function that is passed on, not only one that is called.
				if !other[x] && (x.Obj == nil || x.Obj.Kind != ast.Var) {
					f.uses = append(f.uses, dir+" "+x.Name)
				}
			case *ast.SelectorExpr:
				other[x.Sel] = true
				target := ""
				if id, ok := x.X.(*ast.Ident); ok {
					target = packages[id.Name]
				}
				switch {
				case target == "":
					f.uses = append(f.uses, dir+" ."+x.Sel.Name)
					// testdb.Prepared hands out the address through a method.
					f.opens = f.opens || x.Sel.Name == "DSN"
				case target == "internal/database/testdb/strict",
					// A pool or login of its own that binds strictly.
					target == "internal/database/dbaccount" && x.Sel.Name == "Strict":
					f.strict = true
				default:
					f.uses = append(f.uses, target+" "+x.Sel.Name)
				}
			case *ast.KeyValueExpr:
				if key, ok := x.Key.(*ast.Ident); ok && key.Name == "Pool" {
					f.pool = true
				}
			case *ast.BasicLit:
				f.opens = f.opens || x.Value == `"TEST_DATABASE_URL"`
			}
		}
	}
	return nil
}

// reach passes opens and strict on from a function to those that use it.
func reach(funcs map[string]*function) {
	for changed := true; changed; {
		changed = false
		for _, f := range funcs {
			for _, name := range f.uses {
				if g := funcs[name]; g != nil && (g.opens && !f.opens || g.strict && !f.strict) {
					f.opens, f.strict, changed = f.opens || g.opens, f.strict || g.strict, true
				}
			}
		}
	}
}

// oldTests returns, by file, the tests that open the database and never use
// this package.
func oldTests(funcs map[string]*function) map[string][]string {
	old := map[string][]string{}
	for key, f := range funcs {
		dir, name, _ := strings.Cut(key, " ")
		if f.test && f.opens && !f.strict && !slices.Contains(owners, dir) {
			old[f.file] = append(old[f.file], name)
		}
	}
	for _, names := range old {
		slices.Sort(names)
	}
	return old
}

// compare checks the old tests against the list, one "file count" per line.
// It returns the files with more old tests than listed, and the changes of
// lines that list more than there are.
func compare(list string, old map[string][]string) (grown, stale []string, err error) {
	listed, last := map[string]int{}, ""
	for line := range strings.Lines(list) {
		file, count, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		n, err := strconv.Atoi(count)
		if err != nil || n < 1 || file <= last {
			return nil, nil, fmt.Errorf(`%q: each line is "file count", sorted by file, without duplicates`, line)
		}
		listed[file], last = n, file
	}
	for _, file := range slices.Sorted(maps.Keys(old)) {
		if names := old[file]; len(names) > listed[file] {
			grown = append(grown, fmt.Sprintf("%s: %d allowed, %d found: %s", file, listed[file], len(names), strings.Join(names, ", ")))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(listed)) {
		switch n := len(old[file]); {
		case n == 0:
			stale = append(stale, fmt.Sprintf("remove the line %q", fmt.Sprint(file, " ", listed[file])))
		case n < listed[file]:
			stale = append(stale, fmt.Sprintf("write %q", fmt.Sprint(file, " ", n)))
		}
	}
	return grown, stale, nil
}

const advice = `new database tests run the program through the strict helper, which
fails when work is not bound to an account or a purpose. Use the strict helper
of the package if it has one, else:

	pool, accounts := strict.Open(t) // internal/database/testdb/strict
	db := &database.DB{Pool: pool, Accounts: accounts}
	ctx := dbaccount.As(t.Context(), userID) // or AsGuest(ctx), System(ctx, purpose)

Leave the context unbound where the router or the called code binds it. A pool
or login of its own takes dbaccount.Strict as its mode. Tests that only read
the schema or its grants belong in internal/migrate. Keep testdb for seeding
rows and reading results back.

testdata/old-tests.txt counts, per file, the tests written without this. These
files have more of them:

	%s

Only tests moved here from another file take their count with them.`

// New database tests use this package. The list counts the tests written
// before it, per file, and only gets shorter. A deleted and a new test of that
// kind in the same file cancel each other out.
func TestFixtureCallers(t *testing.T) {
	funcs, err := scan(os.DirFS("../../../.."))
	if err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile("testdata/old-tests.txt")
	if err != nil {
		t.Fatal(err)
	}
	grown, stale, err := compare(string(list), oldTests(funcs))
	if err != nil {
		t.Fatal(err)
	}
	if len(grown) > 0 {
		t.Errorf(advice, strings.Join(grown, "\n\t"))
	}
	if len(stale) > 0 {
		t.Errorf("testdata/old-tests.txt lists tests that are gone or use the strict helper now:\n\n\t%s", strings.Join(stale, "\n\t"))
	}
	// Converted files build their program connections from the strict pool only.
	for name, f := range funcs {
		if !f.pool || !converted(f.file, name) {
			continue
		}
		if !f.strict || path.Dir(f.file) == "internal/pmc" && !strings.HasSuffix(name, " strictDB") {
			t.Errorf("%s (%s): construct program connections through strictDB", name, f.file)
		}
	}
}

// converted reports the functions that were moved to the strict helper as a whole.
func converted(file, name string) bool {
	switch file {
	case "internal/auth/initial_locale_test.go":
		return strings.HasSuffix(name, " socialCallbackResult")
	case "internal/database/checkpoint_match_test.go":
		return strings.HasSuffix(name, " TestInsertCheckpointMatchedEffortsTxIsIdempotentWithEvidence")
	case "cmd/api/request_routes_test.go", "internal/auth/account_routes_test.go", "internal/handler/account_directory_test.go",
		"internal/handler/public_error_test.go", "internal/database/account_objects_test.go", "internal/database/gdpr_purge_completeness_test.go":
		return true
	}
	return path.Dir(file) == "internal/pmc"
}

// The ways a test reaches the database, on a small tree.
func TestFixtureScan(t *testing.T) {
	const imports = `
import (
	"testing"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	fixtures "github.com/skadia-app/skadia/services/api/internal/database/testdb"
	checked "github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/sample/sampletest"
)
`
	root := fstest.MapFS{
		"internal/database/testdb/testdb.go": {Data: []byte(`package testdb
import ("os"; "testing")
func RequireSafeDSN(t testing.TB) string { return os.Getenv("TEST_DATABASE_URL") }
func Open(t testing.TB) any { return RequireSafeDSN(t) }
func Seed(t testing.TB, pool any) {}`)},
		"internal/database/testdb/strict/strict.go": {Data: []byte(`package strict
import "testing"
func Open(t testing.TB) {}`)},
		"internal/sample/sampletest/open.go": {Data: []byte(`package sampletest` + imports + `
func DB(t testing.TB) any { return fixtures.Open(t) }`)},
		"internal/sample/sample_test.go": {Data: []byte(`package sample` + imports + `
type env struct{}
func (env) pool(t *testing.T) any { return fixtures.Open(t) }
func local(t *testing.T) any { return fixtures.Open(t) }
func each(t *testing.T, run func(*testing.T)) { run(t) }
func TestMain(m *testing.M) { fixtures.Open(nil) }
func TestDirect(t *testing.T) { fixtures.Open(t) }
func TestOwnPool(t *testing.T) { _, _ = pgxpool.New(t.Context(), fixtures.RequireSafeDSN(t)) }
func TestAddress(t *testing.T) { _ = fixtures.RequireSafeDSN(t) }
func TestValue(t *testing.T) { open := fixtures.Open; open(t) }
func TestLocalHelper(t *testing.T) { local(t) }
func TestOtherPackage(t *testing.T) { sampletest.DB(t) }
func TestMethod(t *testing.T) { env{}.pool(t) }
func TestPassedOn(t *testing.T) { each(t, TestDirect) }
func TestTable(t *testing.T) { for _, run := range []func(*testing.T) any{local} { run(t) } }
func BenchmarkOld(b *testing.B) { fixtures.Open(b) }
func TestPrepared(t *testing.T) { _ = installation.DSN(t) }
func TestShadow(t *testing.T) { strictDB := fixtures.Open(t); _ = strictDB }
func TestField(t *testing.T) { _ = env{}.strictDB; fixtures.Open(t) }
func TestSeedOnly(t *testing.T) { fixtures.Seed(t, nil) }
func TestUnreachablePool(t *testing.T) { _, _ = pgxpool.New(t.Context(), "postgres://127.0.0.1:1") }
func TestOwnSwitch(t *testing.T) { fixtures.Open(t); dbaccount.NewSwitch(dbaccount.Strict) }
func TestStrict(t *testing.T) { local(t); checked.Open(t) }
func strictDB(t *testing.T) { checked.Open(t) }
func TestStrictHelper(t *testing.T) { fixtures.Open(t); strictDB(t) }`)},
		"internal/migrate/schema_test.go": {Data: []byte(`package migrate` + imports + `
func TestSchema(t *testing.T) { fixtures.Open(t) }`)},
		"internal/sample/testdata/ignored_test.go": {Data: []byte(`broken`)},
	}
	funcs, err := scan(root)
	if err != nil {
		t.Fatal(err)
	}
	const file = "internal/sample/sample_test.go"
	old := oldTests(funcs)
	want := "BenchmarkOld TestAddress TestDirect TestField TestLocalHelper TestMethod TestOtherPackage TestOwnPool TestPassedOn TestPrepared TestShadow TestTable TestValue"
	if got := strings.Join(old[file], " "); got != want || len(old) != 1 {
		t.Errorf("old tests: %v", old)
	}
	for count, want := range map[string][2]int{"12": {1, 0}, "13": {0, 0}, "14": {0, 1}} {
		grown, stale, err := compare(file+" "+count+"\n", old)
		if err != nil || len(grown) != want[0] || len(stale) != want[1] {
			t.Errorf("list of %s: %v %v %v", count, grown, stale, err)
		}
	}
	root["internal/sample/dot_test.go"] = &fstest.MapFile{Data: []byte(`package sample
import . "github.com/skadia-app/skadia/services/api/internal/database/testdb"`)}
	if _, err = scan(root); err == nil {
		t.Error("an unqualified import of the helpers hides its callers")
	}
}
