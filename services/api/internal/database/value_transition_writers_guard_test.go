package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// valueTransitionWriters classifies every non-test function that writes
// activity_value_transitions (an INSERT, UPDATE or DELETE literal on the
// table) or calls one of valueTransitionWritePrimitives, by how it keeps a
// pending split in one step: the elevation row of a split must not be
// replaced or deleted by another request until the split is done or failed
// (ErrValueSplitInProgress, 409 split_in_progress). Keys are
// "<path relative to services/api>:<func>".
var valueTransitionWriters = map[string]string{
	// Primitives: the split check is part of the statement or the row lock.
	"internal/database/value_transitions.go:enqueueValueTransitionTx": "ON CONFLICT DO UPDATE ... WHERE t.split_at IS NULL OR t.failed_code IS NOT NULL; no row → ErrValueSplitInProgress",
	"internal/database/value_transitions.go:CancelValueTransitionTx":  "reads the row FOR UPDATE and refuses a pending split before deleteValueTransitionTx",
	"internal/database/value_transitions.go:deleteValueTransitionTx":  "the unguarded DELETE; every caller is classified here by its own split check",
	"internal/database/value_transitions.go:EnqueueValueTransitionTx": "wrapper of enqueueValueTransitionTx",
	"internal/database/value_transitions.go:EnqueueSplitTransitionTx": "wrapper of enqueueValueTransitionTx; never replaces another pending split",
	"internal/database/value_transitions.go:FinishValueTransition":    "the worker's own claimed row (matched by requested_at): ends the split itself",
	"internal/database/value_transitions.go:FailValueTransition":      "the worker's own row its process died on repeatedly: marks it failed, which ends the split like a permanent failure",

	// Request paths (PUT/DELETE value-decisions/elevation, correct-elevation,
	// reset-elevation through the handler's requestValueDecision).
	"internal/database/value_decisions_api.go:RequestActivityValueDecision": "requireNoPendingSplitTx first under the stream lock, then the guarded primitives",
	"internal/database/value_decisions_api.go:DismissFailedValueTransition": "reads the row FOR UPDATE and refuses any pending row (a split with ErrValueSplitInProgress) before deleteValueTransitionTx",

	// The split endpoint.
	"internal/handler/activity_edit_ops.go:SplitActivity": "a pending split answers a retry (same split_at, flag) with 202 and refuses every other split with ErrValueSplitInProgress before EnqueueSplitTransitionTx",
}

// valueTransitionWritePrimitives are the functions whose calls write
// activity_value_transitions rows.
var valueTransitionWritePrimitives = map[string]bool{
	"EnqueueValueTransitionTx": true,
	"EnqueueSplitTransitionTx": true,
	"enqueueValueTransitionTx": true,
	"CancelValueTransitionTx":  true,
	"deleteValueTransitionTx":  true,
}

// TestEveryValueTransitionWriterKeepsPendingSplit requires every writer of
// activity_value_transitions to be classified by how it keeps a pending
// split in one step. A new writer fails until it is classified here.
func TestEveryValueTransitionWriterKeepsPendingSplit(t *testing.T) {
	sites := collectValueTransitionWriteSites(t, "../..")
	for _, want := range []string{
		"internal/database/value_decisions_api.go:RequestActivityValueDecision",
		"internal/handler/activity_edit_ops.go:SplitActivity",
		"internal/database/value_transitions.go:enqueueValueTransitionTx",
	} {
		if _, ok := sites[want]; !ok {
			t.Fatalf("scanner did not find the writer %s; update the scanner", want)
		}
	}
	var problems []string
	for where, pos := range sites {
		reason, ok := valueTransitionWriters[where]
		switch {
		case !ok:
			problems = append(problems, where+" ("+pos+"): unclassified activity_value_transitions writer; classify it in value_transition_writers_guard_test.go")
		case reason == "":
			problems = append(problems, where+": classified without a reason")
		}
	}
	for where := range valueTransitionWriters {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": classified writer no longer exists")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("activity_value_transitions writers out of sync with the pending split rule:\n  %s", strings.Join(problems, "\n  "))
	}
}

// collectValueTransitionWriteSites returns every non-test function under
// root with a write literal on activity_value_transitions or a call of
// valueTransitionWritePrimitives, with the position of its first hit.
func collectValueTransitionWriteSites(t *testing.T, root string) map[string]string {
	t.Helper()
	isWriteSQL := func(s string) bool {
		s = strings.ToUpper(strings.Join(strings.Fields(s), " "))
		const table = "ACTIVITY_VALUE_TRANSITIONS"
		return strings.Contains(s, "INSERT INTO "+table) || strings.Contains(s, "UPDATE "+table) ||
			strings.Contains(s, "DELETE FROM "+table)
	}
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "node_modules" || isTestOnlyDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			hit := token.NoPos
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if hit.IsValid() {
					return false
				}
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if s, err := strconv.Unquote(x.Value); err == nil && isWriteSQL(s) {
							hit = x.Pos()
						}
					}
				case *ast.CallExpr:
					name := ""
					switch f := x.Fun.(type) {
					case *ast.Ident:
						name = f.Name
					case *ast.SelectorExpr:
						name = f.Sel.Name
					}
					if valueTransitionWritePrimitives[name] {
						hit = x.Pos()
					}
				}
				return true
			})
			if hit.IsValid() {
				out[rel+":"+fd.Name.Name] = rel + ":" + strconv.Itoa(fset.Position(hit).Line)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out
}
