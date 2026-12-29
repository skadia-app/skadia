package handler

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

// The INSERT of a background job survives a client disconnect but not a
// stalled database: its context is not cancelled with the request and ends
// after jobInsertTimeout.
func TestJobInsertContext_DetachedAndBounded(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := jobInsertContext(parent)
	defer cancel()
	cancelParent()
	if ctx.Err() != nil {
		t.Fatalf("insert context ended with the request: %v", ctx.Err())
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("insert context has no deadline")
	}
	if left := time.Until(deadline); left <= 0 || left > jobInsertTimeout {
		t.Errorf("deadline in %s, want at most %s", left, jobInsertTimeout)
	}
	if jobInsertTimeout != 10*time.Second {
		t.Errorf("timeout = %s", jobInsertTimeout)
	}
}

// jobInsertFuncs are the database functions that insert a running
// background job whose run the caller starts. Lease jobs are not among them:
// a worker claims their row, whatever becomes of the request.
var jobInsertFuncs = map[string]bool{
	"InsertBackgroundJob":         true,
	"InsertBackgroundJobGuarded":  true,
	"InsertBackgroundJobWithID":   true,
	"InsertBackgroundJobTx":       true,
	"InsertFusionJob":             true,
	"InsertCompressionJob":        true,
	"InsertRuleApplyJobGuarded":   true,
	"InsertRuleApplyJobGuardedTx": true,
}

// A handler inserts a background job only with jobInsertContext, directly
// or through registerJob and registerJobGuarded: an insert that ends with
// the request can report an error for a row that exists, and then nothing
// ends that job.
func TestHandlersRegisterJobsIndependentlyOfTheRequest(t *testing.T) {
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		checked++
		for _, decl := range file.Decls {
			var inserts []*ast.SelectorExpr
			detached := false
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
						checkDirectOrigin(t, fset, sel.Sel.Name, n)
					}
				case *ast.SelectorExpr:
					if jobInsertFuncs[n.Sel.Name] {
						inserts = append(inserts, n)
					}
				case *ast.Ident:
					detached = detached || n.Name == "jobInsertContext"
				case *ast.BasicLit:
					if n.Kind == token.STRING && strings.Contains(n.Value, "INSERT INTO background_jobs") {
						t.Errorf("%s inserts a background job with a statement of its own", fset.Position(n.Pos()))
					}
				}
				return true
			})
			if detached {
				continue
			}
			for _, sel := range inserts {
				t.Errorf("%s calls %s without jobInsertContext; use registerJob or registerJobGuarded", fset.Position(sel.Pos()), sel.Sel.Name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no handler source was checked")
	}
}

// A client that goes away while the job is registered must not get an error
// for a job that exists: the worker can still claim and finish it.
func TestRecomputeAllTSSStartsRunWhenRequestIsCancelled(t *testing.T) {
	requestCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := hookedTestPool(t, queryHook{text: "INSERT INTO background_jobs", onStart: cancel})
	uid := insertTestUser(t, pool)
	t.Cleanup(func() {
		ctx := context.Background()
		pool.Exec(ctx, "DELETE FROM notifications WHERE user_id = $1", uid)   //nolint:errcheck
		pool.Exec(ctx, "DELETE FROM background_jobs WHERE user_id = $1", uid) //nolint:errcheck
	})

	h := &Handler{
		DB:  &database.DB{Pool: pool},
		PMC: &pmc.Service{DB: &database.DB{Pool: pool}},
	}
	req := httptest.NewRequestWithContext(withUserAndAdmin(requestCtx, uid, true),
		http.MethodPost, "/api/v1/admin/recompute-tss", nil)
	rec := httptest.NewRecorder()
	h.RecomputeAllTSS(rec, req)
	if requestCtx.Err() == nil {
		t.Fatal("the request was not cancelled while the job was registered")
	}
	var resp map[string]string
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp["job_id"] == "" {
		t.Fatalf("code = %d body = %s, want 202 with a job id", rec.Code, rec.Body.String())
	}
	runLoadJob(t, h, uid)
	if status := waitForJobEnd(t, pool, resp["job_id"]); status != "completed" {
		t.Fatalf("job ended as %q, want completed", status)
	}
}

// Check literal job types at their registration and start sites as well
// as the catalogs for lease claims and takeover.
func checkDirectOrigin(t *testing.T, fset *token.FileSet, method string, call *ast.CallExpr) {
	index := 2
	switch method {
	case "goLocalJob":
		index = 3
	case "registerJob", "registerJobGuarded", "goLegacyJob", "goDetachedJob", "goBackfill", "jobContext", "detachedJob", "insertGeodataJob":
	default:
		return
	}
	if lit, ok := call.Args[index].(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if kind, err := strconv.Unquote(lit.Value); err != nil || database.JobOrigin(kind).Source == 0 {
			t.Errorf("%s: job %s has no origin", fset.Position(lit.Pos()), lit.Value)
		}
	}
}
