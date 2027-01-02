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
	"sync"
	"testing"
)

// Check explicit session changes in SQL literals. Computed SQL and calls
// through wrappers require separate review.
var sqlComment = regexp.MustCompile(`(?s)/\*.*?\*/|--[^\n]*`)
var sessionSQL = regexp.MustCompile(`(?i)(?:\bset_config\s*\(\s*'|(?:^|;|\bbegin\b)\s*(?:set|reset)\s+(?:(?:local|session)\s+)?"?)(role|search_path|session\s+authorization|app\.(?:current_user_id|admin|link_token_hash))\b`)
var sessionSchema = regexp.MustCompile(`(?i)\bset\s+(?:(?:local|session)\s+)?schema\s+'`)
var tempSQL = regexp.MustCompile(`(?i)\bcreate\s+temp(?:orary)?\s+table\s+(?:if\s+not\s+exists\s+)?([^\s(;]*)[^;]*`)
var dropOnCommit = regexp.MustCompile(`(?i)\bon\s+commit\s+drop\b`)

// loginVariable matches the names of the environment variables that hold a
// database login.
var loginVariable = regexp.MustCompile(`^(?:[A-Z0-9_]+_)?DATABASE_URL$`)
var chunkSQL = regexp.MustCompile(`(?i)\b(?:_timescaledb_internal|_hyper_|_compressed_hypertable_|compress_hyper_)`)

// purposes are the names of the declared purposes.
var purposes = sync.OnceValue(func() map[string]bool {
	file, err := parser.ParseFile(token.NewFileSet(), "identity.go", nil, parser.SkipObjectResolution)
	if err != nil {
		panic(err)
	}
	names := map[string]bool{}
	for n := range ast.Preorder(file) {
		if spec, ok := n.(*ast.ValueSpec); ok && spec.Type != nil && types.ExprString(spec.Type) == "Purpose" {
			for _, name := range spec.Names {
				names[name.Name] = true
			}
		}
	}
	return names
})

func sourceUses(path string, src []byte) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	packages := map[string]string{}
	for _, imp := range file.Imports {
		name, _ := strconv.Unquote(imp.Path.Value)
		switch name {
		case "database/sql", "github.com/jackc/pgx/v5/stdlib", "github.com/skadia-app/skadia/services/api/internal/database", "github.com/skadia-app/skadia/services/api/internal/database/dbaccount", "github.com/jackc/pgx/v5/pgxpool", "github.com/jackc/pgx/v5/pgconn", "os", "os/exec", "syscall":
			name = filepath.Base(name)
		case "github.com/jackc/pgx/v5":
			name = "pgx"
		default:
			continue
		}
		alias := name
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias == "." {
			return "", fmt.Errorf("%s: qualify imports of %s", path, name)
		}
		packages[alias] = name
	}
	tool := strings.HasPrefix(path, "internal/agent/tools/")
	var uses []string
	for _, decl := range file.Decls {
		owner := "global"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			owner = fn.Name.Name
			if fn.Recv != nil {
				owner = types.ExprString(fn.Recv.List[0].Type) + "." + owner
			}
		}
		add := func(op string) {
			// This package implements session management. Its own code
			// must still never open audit slots or call tool transitions.
			if filepath.Dir(path) == "internal/database/dbaccount" && op != "InAgent" && op != "SavedWork" && op != "BeginAuditSlot" {
				return
			}
			uses = append(uses, owner+":"+op)
		}
		for n := range ast.Preorder(decl) {
			switch e := n.(type) {
			case *ast.SelectorExpr:
				switch e.Sel.Name {
				case "InAgent", "SavedWork", "BeginAuditSlot":
					if slices.Contains(uses, owner+":"+e.Sel.Name) {
						return "", fmt.Errorf("%s: repeated %s in %s", path, e.Sel.Name, owner)
					}
					add(e.Sel.Name)
				// COPY is refused for tables with row policies, the
				// helper of this package works for every table.
				case "CopyFrom":
					if x, ok := e.X.(*ast.Ident); !ok || packages[x.Name] != "dbaccount" {
						add("CopyFrom")
					}
				case "MapPool", "InstallMaps", "InstallReadonly", "InstallSetup":
					add(e.Sel.Name)
				case "InSystem":
					if tool {
						add("purpose:InSystem")
					}
				}
				if x, ok := e.X.(*ast.Ident); ok {
					op := packages[x.Name] + "." + e.Sel.Name
					switch op {
					case "pgxpool.New", "pgxpool.NewWithConfig", "stdlib.OpenDB", "stdlib.OpenDBFromPool",
						"pgx.Connect", "pgx.ConnectConfig", "pgx.ConnectWithOptions",
						"pgconn.Connect", "pgconn.ConnectConfig", "pgconn.ConnectWithOptions", "sql.Open", "sql.OpenDB",
						"database.New", "database.NewForWorker", "database.NewSetup", "dbaccount.Setup", "dbaccount.MapStructure", "dbaccount.FreeSQL", "dbaccount.InstallMaps", "dbaccount.InstallReadonly", "dbaccount.InstallSetup",
						"dbaccount.FollowUp":
						add(op)
					// A child process gets its environment from extproc,
					// which keeps the logins back.
					case "exec.Command", "exec.CommandContext", "exec.Cmd", "os.StartProcess", "os.Environ",
						"syscall.StartProcess", "syscall.ForkExec", "syscall.Exec", "syscall.Environ":
						add(op)
					}
					// A tool works with the rights of its account. One that
					// switches to a purpose, or names one to pass it on, is
					// listed by caller. Shared code outside is not.
					if tool && packages[x.Name] == "dbaccount" && (e.Sel.Name == "System" || e.Sel.Name == "Purpose" || purposes()[e.Sel.Name]) {
						add("purpose:" + e.Sel.Name)
					}
				}
			case *ast.BasicLit:
				if e.Kind == token.STRING {
					sql, _ := strconv.Unquote(e.Value)
					// The program takes its logins from config.DatabaseLogins.
					if loginVariable.MatchString(sql) {
						add("env:" + sql)
					}
					sql = sqlComment.ReplaceAllString(sql, " ")
					for _, m := range sessionSQL.FindAllStringSubmatch(sql, -1) {
						add(strings.ToLower(m[1]))
					}
					for _, m := range tempSQL.FindAllStringSubmatch(sql, -1) {
						if !dropOnCommit.MatchString(m[0]) {
							add("temp:" + strings.ToLower(m[1]))
						}
					}
					if sessionSchema.MatchString(sql) {
						add("schema")
					}
					if chunkSQL.MatchString(sql) {
						add("chunk")
					}
				}
			}
		}
	}
	slices.Sort(uses)
	return strings.Join(slices.Compact(uses), "\n"), nil
}

func TestSessionBoundaries(t *testing.T) {
	root := os.DirFS("../../..")
	listed, err := os.ReadFile("testdata/session-uses.txt")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(listed)), "\n") {
		allowed[line] = true
	}
	err = fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "internal/database/testdb" || path == "internal/osm/osmtest" || d.Name() == "vendor" || d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		uses, err := sourceUses(path, src)
		if err != nil {
			return err
		}
		if uses != "" {
			for op := range strings.SplitSeq(uses, "\n") {
				site := path + " " + op
				if !allowed[site] && strings.HasSuffix(op, ":MapPool") {
					t.Errorf("%s: only code that works on the map data alone, as dbaccount.Maps or dbaccount.MapStructure, may use the map pool; requests, jobs and settings use the main pool. List such code in testdata/session-uses.txt", site)
				} else if !allowed[site] {
					t.Errorf("%s: use the shared database pool, the logins of config.DatabaseLogins, the dbaccount helpers and extproc for other programs. Review any necessary exception in testdata/session-uses.txt", site)
				}
				delete(allowed, site)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site := range allowed {
		t.Errorf("%s: remove obsolete exception from testdata/session-uses.txt", site)
	}
}

func TestSourceUses(t *testing.T) {
	src := []byte(`package sample
 import p "github.com/jackc/pgx/v5/pgxpool"
 import "github.com/jackc/pgx/v5/stdlib"
 import "os/exec"
 import system "os"
 func (a A) f(){ _=p.NewWithConfig; _=x.PgConn()
 _="/* setup */ SET LOCAL ROLE example; reset search_path; select set_config ('app.current_user_id','value',true)"
 _="SELECT 1 FROM _timescaledb_internal._hyper_1_2_chunk" }
 func (b B) f(){_=stdlib.OpenDB; _="UPDATE t SET role = $1"; _="SET "+fields; _="RESET "+name
 _="DO $$ BEGIN SET ROLE example; END $$"; _="-- setup\nSET SCHEMA 'abc'" }
 func staging(){ _="CREATE TEMPORARY TABLE IF NOT EXISTS old(i int); CREATE TEMP TABLE tmp(i int) ON COMMIT DROP" }
 func move(){_="ALTER TABLE "+table+" SET SCHEMA public"}
 func login(){_=os.Getenv("OTHER_DATABASE_URL"); const name = "DATABASE_URL"}
 func child(){_=exec.CommandContext; _=system.Environ}
 func ordinary(){_=x.PgConn(); _=os.Getenv; _=exec.LookPath; _="DATABASE_URL is required"; _="UPDATE t SET role = $1"; _="SELECT set_config('skadia.worker_id',$1,true)" }`)
	got, err := sourceUses("sample.go", src)
	if err != nil || got != `A.f:app.current_user_id
A.f:chunk
A.f:pgxpool.NewWithConfig
A.f:role
A.f:search_path
B.f:role
B.f:schema
B.f:stdlib.OpenDB
child:exec.CommandContext
child:os.Environ
login:env:DATABASE_URL
login:env:OTHER_DATABASE_URL
staging:temp:old` {
		t.Fatalf("got %q: %v", got, err)
	}
}

func TestLocalToolTransitionUses(t *testing.T) {
	got, err := sourceUses("internal/database/dbaccount/extra.go", []byte(`package dbaccount
func extra(){ _=s.InAgent; s.SavedWork(ctx); _=d.BeginAuditSlot }`))
	if err != nil || got != "extra:BeginAuditSlot\nextra:InAgent\nextra:SavedWork" {
		t.Fatalf("untracked caller: %q, %v", got, err)
	}
	if _, err := sourceUses("extra.go", []byte(`package tools
func extra(){ d.BeginAuditSlot(); d.BeginAuditSlot() }`)); err == nil {
		t.Fatal("duplicate audit opener")
	}
	// A bulk copy goes through the helper.
	got, err = sourceUses("extra.go", []byte(`package database
import "github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
func shared(){ _, _ = dbaccount.CopyFrom(ctx, tx, "t", nil, src) }
func direct(){ _, _ = tx.CopyFrom(ctx, id, nil, src) }`))
	if err != nil || got != "direct:CopyFrom" {
		t.Fatalf("direct bulk copy: %q, %v", got, err)
	}
	// Work that waits for the account's rights is listed by caller.
	got, err = sourceUses("extra.go", []byte(`package database
import "github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
func extra(){ _, _ = dbaccount.FollowUp(ctx, tx, nil) }`))
	if err != nil || got != "extra:dbaccount.FollowUp" {
		t.Fatalf("untracked follow-up work: %q, %v", got, err)
	}
}

func TestToolPurposeUses(t *testing.T) {
	if !purposes()["Jobs"] || !purposes()["Common"] || len(purposes()) < 11 {
		t.Fatalf("declared purposes: %v", purposes())
	}
	src := []byte(`package tools
import "github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
func direct(){ _ = dbaccount.System(ctx, dbaccount.Common) }
func part(){ _ = s.InSystem(ctx, tx, p, nil); _ = dbaccount.InSystem(ctx, tx, p, nil) }
func passed(){ helper(dbaccount.Jobs); helper(dbaccount.Purpose(name)) }
func ordinary(){ _ = dbaccount.AsReadOnly(ctx); _ = dbaccount.SetAccount(ctx, tx, id) }`)
	got, err := sourceUses("internal/agent/tools/extra.go", src)
	if err != nil || got != `direct:purpose:Common
direct:purpose:System
part:purpose:InSystem
passed:purpose:Jobs
passed:purpose:Purpose` {
		t.Fatalf("untracked purpose in a tool: %q, %v", got, err)
	}
	// Shared code outside the tools switches as before.
	if got, err = sourceUses("internal/agent/extra.go", src); err != nil || got != "" {
		t.Fatalf("shared code: %q, %v", got, err)
	}
}
