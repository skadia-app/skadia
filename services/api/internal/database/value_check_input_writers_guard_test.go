package database

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Writers of value check inputs.
//
// The governed totals of an activity are materialised from the plausibility
// check (ApplyActivityTotalsTx). The check reads more than the stream: the
// activity's sport context and flags, its window, its timer pauses, lifts
// and trim/split edits, its sensors, its recording device and that
// device's rules, its multisport children and its recording-group siblings
// (ValueCheckKeyTx, loadTotalsSettings, loadDevicePolicies). A write of any
// of them must re-run the check of the affected activities, either at once
// (ApplyActivityTotalsTx after the write) or through the re-check queue
// (enqueueValueRecheckTx and its wrappers, in the same transaction);
// otherwise the stored totals and decisions keep describing the old inputs
// until some unrelated write re-checks the activity.
//
// TestEveryValueCheckInputWriterRechecks finds every write of a check input
// in the API source and requires a re-check on every call path that reaches
// it, or a reasoned exception. A new writer, or a new caller of a writer,
// fails until it re-checks or is listed in checkInputWriterExceptions.

// checkInputActivityColumns are the activities columns the check reads,
// directly or through the system tag trigger: tags derives is_indoor
// (sync_system_flags_and_tags). The governed totals and their source
// mirrors are covered by TestTotalsWriteGuard, streams_rev by the streams_rev
// guard.
func checkInputActivityColumns() []string {
	return append(ValueCheckInputColumns(),
		"is_manual_entry", "recording_device_id", "started_at", "ended_at",
		"elapsed_time_s", "parent_id", "tags")
}

// checkInputTable is a table whose rows are check inputs: what the check
// reads from it, and the statements that can change that (empty: every
// INSERT, UPDATE, DELETE and COPY).
type checkInputTable struct {
	reads string
	ops   []string
}

// checkInputTables are the tables whose rows are check inputs.
var checkInputTables = map[string]checkInputTable{
	"activity_streams":            {"stored stream rows", nil},
	"activity_events":             {"timer pauses", nil},
	"activity_edits":              {"trim and split window flag", nil},
	"activity_lift_candidates":    {"lift segments", nil},
	"activity_sensors":            {"distance from a speed sensor", nil},
	"recording_group_members":     {"recording-group siblings", nil},
	"recording_groups":            {"recording-group siblings: a deleted group drops its members", []string{"DELETE"}},
	"activity_fusion_memberships": {"multisport parent flag; a fusion source leaves its recording group (trigger)", nil},
	"activity_tags":               {"a removed system modifier tag clears is_indoor (trigger)", []string{"DELETE"}},
	"device_value_rules":          {"device policy", nil},
	// Foreign-key actions (TestValueCheckInputFKActionsAreKnown): a deleted
	// device sets recording_device_id of its activities to NULL and
	// deletes its device_value_rules.
	"devices": {"recording device and its rules, through foreign-key actions", []string{"DELETE"}},
}

// checkInputDeferredPrimitive queues a re-check in the transaction. It and
// its wrappers declared next to it (the queue API) cover every write of a
// function that calls one of them directly, wherever the call sits. A
// function that merely calls such a function does not: what it queues
// belongs to the callee's own change.
const checkInputDeferredPrimitive = "enqueueValueRecheckTx"

// checkInputScopedPrimitives run a write closure and queue a re-check when
// it changed a check input column: they cover the writes inside their call
// (the closure, and what it calls) and nothing else in the caller.
var checkInputScopedPrimitives = map[string]bool{
	"watchValueCheckInputsTx":   true,
	"watchValueCheckInputsOfTx": true,
}

// checkInputImmediatePrimitive re-runs the check at once. A call of it, or
// of a function that reaches it, covers the writes before the call only.
const checkInputImmediatePrimitive = "ApplyActivityTotalsTx"

// checkInputEnrichmentWriters route a column map through validEnrichmentCols
// into a dynamic UPDATE activities; their call sites are scanned for the
// map's keys instead of the dynamic SQL inside them.
var checkInputEnrichmentWriters = map[string]bool{
	"UpdateEnrichmentFields":         true,
	"UpdateEnrichmentFieldsSafe":     true,
	"UpdateEnrichmentFieldsTx":       true,
	"updateEnrichmentFieldsExec":     true,
	"updateEnrichmentFieldsSafeExec": true,
}

// checkInputWriterExceptions are the functions on a write path that need no
// re-check, keyed "<path relative to services/api>:<func>". An entry may
// name the writing function or a caller on the path; it ends the path. Each
// needs a reason; an entry that ends no path fails as stale.
var checkInputWriterExceptions = map[string]string{
	// The totals write path and multisport parents.
	"internal/database/value_totals.go:writeTotalsColumns":                 "the totals write path itself; its dynamic SET list holds the governed columns only (TestTotalsWriteGuard)",
	"internal/database/activities_parent.go:aggregateParentMetrics":        "writes a multisport parent, which holds the sum of its children and is not checked",
	"internal/database/activities_parent.go:CorrectMixedMultisportFlagsTx": "writes the virtual flag of a multisport parent, which is not checked",
	"internal/handler/activity_multisport.go:GroupActivities":              "creates a multisport parent (not checked) and links the children to it; parent_id is no check input of a child",

	// Parents and fusion results that go away.
	"internal/handler/fusion_revert.go:RevertFusion": "unlinks the sources (parent_id, memberships) and deletes the fusion result's streams and row; neither is a check input of a source (they decide the multisport flag of the fusion result only), and the database delete queues the activities whose group decision used the fusion result",

	// Not a check input after all.
	"internal/database/activity_import.go:updateSplitSourceFileTx":             "changes only source_file_id in existing split metadata. WindowEditedSQL reads activity_id and edit_type, both unchanged",
	"internal/database/recording_sport_questions.go:KeepRecordingSports":       "only acknowledges a question via sport_sync and the group decision, leaving the sibling set and all activity values unchanged",
	"internal/database/counting_settings.go:buildParentCountingSQL":            "only exclusion flags, never inputs to a value check (TestTotalsWriteGuardCountingColumns)",
	"internal/database/activity_country_backfill.go:backfillActivityCountries": "dynamic SET list of geocoded place-name columns only",
	"internal/database/agent_import_attempts.go:AddImportedTagsTx":             "adds tags in the transaction that creates the activity; the import applies its totals afterwards, before it is complete",
	"internal/dataimport/lift_candidates.go:detachRestoredLiftsTx":             "changes the source and the effort of restored lifts; a check reads their times and whether they are rejected, both unchanged",

	// Re-check on demand, by design.
	"internal/database/device_value_rules.go:PutDeviceValueRule": "a stored rule takes effect when the device's activities are re-checked: the explicit apply (ApplyDeviceValueRules starts the value_check job) or the activity's next check",

	// Data import.
	"internal/dataimport/fusion_import.go:RunLegacyFusionMembershipsIfNeeded": "data import: rebuilds the memberships of imported fusions in the import run; the totals and decisions come from the archive (see the inserter note on TestEveryValueCheckInputWriterRechecks)",
}

// checkInputUncalledWriters are writers without a production caller. They
// pass only while nothing references them; a new caller is checked like
// any other.
var checkInputUncalledWriters = map[string]string{
	"internal/database/gdpr.go:DeleteUserData":                                     "explicit single-user purge retained for tests; scheduled production purges use the grace-period-aware deleteUserData path",
	"internal/database/lift_detection_db.go:InsertHeuristicCandidateIfNotRejected": "lift candidate insert kept for tests",
	"internal/database/lift_candidates_db.go:DeleteActivityLiftCandidates":         "lift candidate delete without a caller",
	"internal/database/stream_rewrite.go:ReplaceStreams":                           "pool variant of ReplaceStreamsTx kept for tests",
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx":                    "stream field merge without a production caller; the tests drive it directly",
	"internal/database/activity_streams.go:DeleteStreams":                          "pool variant of DeleteStreamsTx kept for tests",
	"internal/enrichment/lift_enrich.go:enrichStreamLifts":                         "lift detection entry kept for tests; the production paths call enrichStreamLiftsOpts",
	"internal/database/recording_groups.go:RemoveRecordingGroupMember":             "member removal without a caller; it reads the members to re-check without lockRecordingGroupForUpdate and has no user scope, so a new caller must add both",
}

var (
	// Table names may be schema-qualified and quoted.
	reCheckInputTableWrite = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from|merge\s+into)\s+(?:only\s+)?(?:"?public"?\.)?"?([a-z_][a-z0-9_]*)\b"?`)
	reDeleteActivities     = regexp.MustCompile(`(?is)\b(?:delete\s+from|merge\s+into)\s+(?:only\s+)?(?:"?public"?\.)?"?activities\b"?`)
	// TRUNCATE names a list of tables; its rows go like a DELETE.
	reTruncate      = regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?((?:(?:only\s+)?(?:"?public"?\.)?"?[a-z_][a-z0-9_]*"?\s*\*?\s*,\s*)*(?:only\s+)?(?:"?public"?\.)?"?[a-z_][a-z0-9_]*"?)`)
	reTruncateTable = regexp.MustCompile(`(?i)(?:"?public"?\.)?"?([a-z_][a-z0-9_]*)"?\s*\*?\s*$`)
)

// checkInputWriteOps returns the statements of a write op that count for a
// table's ops list: a MERGE can insert, update and delete; a TRUNCATE
// deletes.
func checkInputWriteOps(op string) []string {
	switch op {
	case "MERGE":
		return []string{"INSERT", "UPDATE", "DELETE"}
	case "TRUNCATE":
		return []string{"DELETE"}
	}
	return []string{op}
}

// checkInputTableOp reports whether op on table writes a check input.
func checkInputTableOp(table, op string) bool {
	spec, ok := checkInputTables[table]
	if !ok {
		return false
	}
	if len(spec.ops) == 0 {
		return true
	}
	for _, o := range checkInputWriteOps(op) {
		if slices.Contains(spec.ops, o) {
			return true
		}
	}
	return false
}

// classifyCheckInputSQL returns a description when s writes a check input,
// else "".
func classifyCheckInputSQL(s string) string {
	var out []string
	add := func(w string) {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	if w := classifyActivityColumnSQL(s, checkInputActivityColumns(), false); w != "" {
		add(w)
	}
	if reDeleteActivities.MatchString(s) {
		add("DELETE FROM activities")
	}
	for _, m := range reCheckInputTableWrite.FindAllStringSubmatch(s, -1) {
		table := strings.ToLower(m[2])
		op := strings.ToUpper(strings.Fields(m[1])[0])
		if checkInputTableOp(table, op) {
			add(op + " " + table)
		}
	}
	for _, m := range reTruncate.FindAllStringSubmatch(s, -1) {
		for item := range strings.SplitSeq(m[1], ",") {
			t := reTruncateTable.FindStringSubmatch(strings.TrimSpace(item))
			if t == nil {
				continue
			}
			switch table := strings.ToLower(t[1]); {
			case table == "activities":
				add("TRUNCATE activities")
			case checkInputTableOp(table, "TRUNCATE"):
				add("TRUNCATE " + table)
			}
		}
	}
	return strings.Join(out, "; ")
}

type checkInputWrite struct {
	what string
	pos  token.Pos
	line int
	// held is the local variable the SQL text is assigned to (query :=
	// `UPDATE …`), "" otherwise; a scoped primitive covers the write when
	// the variable is used inside its call.
	held string
}

// checkInputRefKind says how a reference resolves to declarations.
type checkInputRefKind int

const (
	// refLocal: an unqualified name; a function, const or var of the
	// referencing package.
	refLocal checkInputRefKind = iota
	// refPackage: pkg.Name with pkg an imported package of this module.
	refPackage
	// refMethod: x.Name with x no package: the methods of that name of x's
	// type when the scanner knows it (a receiver or parameter with a named
	// type, or a field named DB), else every method of that name.
	refMethod
)

// checkInputCall is a reference to a declared name: a call, or a function
// value or SQL text passed on and used elsewhere.
type checkInputCall struct {
	name string
	kind checkInputRefKind
	dir  string // package directory (refLocal, refPackage)
	recv string // receiver type name when known (refMethod)
	pos  token.Pos
	// call: the reference is the callee of a call expression. Only calls
	// make the caller re-check; every reference makes it a caller.
	call bool
	// escape: a reference that is no call sits in a return value or a call
	// argument: a function value handed on (a route handler, a tool
	// executor, a callback) that the referencing function does not run
	// itself. A function value kept in a local (a dispatch table the
	// function runs) does not escape.
	escape bool
}

// checkInputFunc is what the guard knows of one function declaration (or
// of a package-level const or var that holds a check-input write).
type checkInputFunc struct {
	key, name, file, dir string
	method               bool
	isFunc               bool           // a function declaration, not a const or var
	recv                 string         // receiver type name of a method
	scopes               [][2]token.Pos // spans of calls of checkInputScopedPrimitives
	writes               []checkInputWrite
	calls                []checkInputCall
}

// checkInputGraph is the name-resolved call graph of the scanned functions.
// References resolve without type information: an unqualified name to the
// functions, consts and vars of its own package, pkg.Name to those of the
// imported package, x.Name to every method of that name. A callee counts
// as re-checking only when every declaration it resolves to re-checks, and
// a reference counts as a call of each of them, so a name shared by two
// methods makes the guard stricter, never looser.
type checkInputGraph struct {
	funcs  map[string]*checkInputFunc
	byName map[string][]*checkInputFunc
	// queueAPI: the deferred primitive and its wrappers in its file.
	queueAPI map[string]bool
	// deferred: calls the queue API directly.
	deferred map[string]bool
	// rechecks: reaches the immediate primitive.
	rechecks map[string]bool
	callers  map[string][]checkInputCaller
}

type checkInputCaller struct {
	fn  *checkInputFunc
	pos token.Pos
	// ref: fn hands the callee on as a function value (an escaping
	// reference); it does not run it there, so nothing fn or its callers
	// do covers it.
	ref bool
}

func callExprName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.IndexExpr: // generic instantiation f[T](…)
		if id, ok := f.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// typeName returns the name of a named type expression (T, *T, pkg.T,
// T[P]), else "".
func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return typeName(t.X)
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.IndexExpr:
		return typeName(t.X)
	case *ast.IndexListExpr:
		return typeName(t.X)
	}
	return ""
}

// pathDir returns the directory of a slash path relative to services/api.
func pathDir(rel string) string {
	if before, _, ok := strings.CutLast(rel, "/"); ok {
		return before
	}
	return ""
}

// scanCheckInputFile adds the functions of one parsed file to funcs. A
// package-level const or var whose value writes a check input is recorded
// as a node of its own name, so the functions that use it become its
// callers.
func scanCheckInputFile(fset *token.FileSet, file *ast.File, rel string, funcs map[string]*checkInputFunc) {
	const module = "github.com/skadia-app/skadia/services/api/"
	dir := pathDir(rel)
	imports := map[string]string{} // local name -> package directory
	for _, imp := range file.Imports {
		ip, _ := strconv.Unquote(imp.Path.Value)
		pkgDir, ok := strings.CutPrefix(ip, module)
		if !ok {
			pkgDir = "" // outside the module: no declarations
		}
		local := ip[strings.LastIndexByte(ip, '/')+1:]
		if imp.Name != nil {
			local = imp.Name.Name
		}
		imports[local] = pkgDir
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			params := map[string]bool{}
			for _, fl := range []*ast.FieldList{d.Recv, d.Type.Params} {
				if fl == nil {
					continue
				}
				for _, f := range fl.List {
					for _, n := range f.Names {
						params[n.Name] = true
					}
				}
			}
			f := &checkInputFunc{key: rel + ":" + d.Name.Name, name: d.Name.Name, file: rel, dir: dir, method: d.Recv != nil, isFunc: true}
			varTypes := map[string]string{}
			for _, fl := range []*ast.FieldList{d.Recv, d.Type.Params} {
				if fl == nil {
					continue
				}
				for _, fld := range fl.List {
					for _, n := range fld.Names {
						varTypes[n.Name] = typeName(fld.Type)
					}
				}
			}
			if d.Recv != nil && len(d.Recv.List) > 0 {
				f.recv = typeName(d.Recv.List[0].Type)
			}
			scanCheckInputNode(fset, d, d.Name, f, imports, varTypes, checkInputMapKeys(d, params))
			if prev := funcs[f.key]; prev != nil {
				// Two methods of one name in one file share the key.
				prev.writes = append(prev.writes, f.writes...)
				prev.calls = append(prev.calls, f.calls...)
				prev.scopes = append(prev.scopes, f.scopes...)
				continue
			}
			funcs[f.key] = f
		case *ast.GenDecl:
			if d.Tok != token.CONST && d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if i >= len(vs.Names) {
						break
					}
					f := &checkInputFunc{key: rel + ":" + vs.Names[i].Name, name: vs.Names[i].Name, file: rel, dir: dir}
					scanCheckInputNode(fset, v, nil, f, imports, nil, checkInputMapKeys(v, nil))
					if len(f.writes) > 0 {
						funcs[f.key] = f
					}
				}
			}
		}
	}
}

// scanCheckInputNode records the check-input writes and the references of
// node in f. Every identifier counts as a reference (a call, or a function
// value or SQL text passed on and used elsewhere); only names declared in
// the scan take part in the graph. self is the declaration's own name;
// imports maps the file's package names to their directories.
func scanCheckInputNode(fset *token.FileSet, node ast.Node, self *ast.Ident, f *checkInputFunc, imports, varTypes map[string]string, mapKeys func(ast.Expr) []string) {
	// held: SQL literals assigned to a local variable, directly or inside a
	// concatenation.
	held := map[*ast.BasicLit]string{}
	ast.Inspect(node, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != len(a.Rhs) {
			return true
		}
		for i, lhs := range a.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				ast.Inspect(a.Rhs[i], func(m ast.Node) bool {
					if lit, ok := m.(*ast.BasicLit); ok {
						held[lit] = id.Name
					}
					_, isFunc := m.(*ast.FuncLit)
					return !isFunc
				})
			}
		}
		return true
	})
	write := func(p token.Pos, what string, lit *ast.BasicLit) {
		f.writes = append(f.writes, checkInputWrite{what: what, pos: p, line: fset.Position(p).Line, held: held[lit]})
	}
	// Spans of return values and call arguments: a function value there
	// escapes.
	var escapes [][2]token.Pos
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				escapes = append(escapes, [2]token.Pos{r.Pos(), r.End()})
			}
		case *ast.CallExpr:
			for _, a := range x.Args {
				escapes = append(escapes, [2]token.Pos{a.Pos(), a.End()})
			}
		}
		return true
	})
	escapesAt := func(p token.Pos) bool {
		for _, sp := range escapes {
			if sp[0] <= p && p < sp[1] {
				return true
			}
		}
		return false
	}
	ref := func(c checkInputCall) {
		c.escape = !c.call && escapesAt(c.pos)
		f.calls = append(f.calls, c)
	}
	selected := map[*ast.Ident]bool{}
	callee := map[*ast.Ident]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			selected[x.Sel] = true
			if id, ok := x.X.(*ast.Ident); ok {
				if pkgDir, isPkg := imports[id.Name]; isPkg {
					selected[id] = true
					ref(checkInputCall{name: x.Sel.Name, kind: refPackage, dir: pkgDir, pos: x.Sel.Pos(), call: callee[x.Sel]})
					return true
				}
			}
			recv := ""
			switch rx := x.X.(type) {
			case *ast.Ident:
				recv = varTypes[rx.Name]
			case *ast.SelectorExpr:
				if rx.Sel.Name == "DB" {
					recv = "DB"
				}
			}
			ref(checkInputCall{name: x.Sel.Name, kind: refMethod, recv: recv, pos: x.Sel.Pos(), call: callee[x.Sel]})
		case *ast.Ident:
			if x != self && !selected[x] {
				ref(checkInputCall{name: x.Name, kind: refLocal, dir: f.dir, pos: x.Pos(), call: callee[x]})
			}
		case *ast.BasicLit:
			if x.Kind != token.STRING || checkInputEnrichmentWriters[f.name] {
				return true
			}
			if s, err := strconv.Unquote(x.Value); err == nil {
				if what := classifyCheckInputSQL(s); what != "" {
					write(x.Pos(), what, x)
				}
			}
		case *ast.CompositeLit:
			// A pgx.Identifier naming a check-input table is the target of a
			// COPY (CopyFrom), wherever the literal is built.
			if typeName(x.Type) == "Identifier" && len(x.Elts) > 0 {
				if lit, ok := x.Elts[len(x.Elts)-1].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if table, err := strconv.Unquote(lit.Value); err == nil {
						if table == "activities" || checkInputTableOp(table, "INSERT") {
							write(x.Pos(), "COPY "+table, nil)
						}
					}
				}
			}
		case *ast.CallExpr:
			switch fn := x.Fun.(type) {
			case *ast.Ident:
				callee[fn] = true
			case *ast.SelectorExpr:
				callee[fn.Sel] = true
			case *ast.IndexExpr:
				if id, ok := fn.X.(*ast.Ident); ok {
					callee[id] = true
				}
			}
			cn := callExprName(x)
			if checkInputScopedPrimitives[cn] {
				f.scopes = append(f.scopes, [2]token.Pos{x.Pos(), x.End()})
			}
			switch {
			case checkInputEnrichmentWriters[cn] && !checkInputEnrichmentWriters[f.name] && len(x.Args) > 0:
				if cols := mapKeys(x.Args[len(x.Args)-1]); len(cols) > 0 {
					write(x.Pos(), cn+"("+strings.Join(cols, ", ")+")", nil)
				}
			}
		}
		return true
	})
}

// checkInputMapKeys returns a resolver for the column map argument of an
// enrichment writer call in decl: the check-input columns among its keys,
// or "<unknown keys>" when the map comes from outside the function (a
// parameter, a call result, a captured variable) and its keys cannot be
// read.
func checkInputMapKeys(decl ast.Node, params map[string]bool) func(ast.Expr) []string {
	cols := checkInputActivityColumns()
	literalKeys := func(cl *ast.CompositeLit) []string {
		var out []string
		for _, elt := range cl.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if k, err := strconv.Unquote(lit.Value); err == nil {
						out = append(out, k)
					}
				}
			}
		}
		return out
	}
	isMapLit := func(e ast.Expr) (*ast.CompositeLit, bool) {
		cl, ok := e.(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		_, isMap := cl.Type.(*ast.MapType)
		return cl, isMap
	}
	// Per map variable: its literal keys, and whether a value of it comes
	// from somewhere the scanner cannot read.
	keys := map[string][]string{}
	unknown := map[string]bool{}
	assigned := map[string]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch a := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range a.Lhs {
				switch l := lhs.(type) {
				case *ast.IndexExpr:
					if id, ok := l.X.(*ast.Ident); ok {
						if lit, ok := l.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if k, err := strconv.Unquote(lit.Value); err == nil {
								keys[id.Name] = append(keys[id.Name], k)
							}
						} else {
							unknown[id.Name] = true
						}
					}
				case *ast.Ident:
					if len(a.Rhs) != len(a.Lhs) {
						unknown[l.Name] = true
						continue
					}
					assigned[l.Name] = true
					if cl, ok := isMapLit(a.Rhs[i]); ok {
						keys[l.Name] = append(keys[l.Name], literalKeys(cl)...)
					} else {
						unknown[l.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range a.Names {
				assigned[id.Name] = true
				if i < len(a.Values) {
					if cl, ok := isMapLit(a.Values[i]); ok {
						keys[id.Name] = append(keys[id.Name], literalKeys(cl)...)
						continue
					}
					unknown[id.Name] = true
				}
			}
		}
		return true
	})
	return func(arg ast.Expr) []string {
		var ks []string
		switch a := arg.(type) {
		case *ast.CompositeLit:
			ks = literalKeys(a)
		case *ast.Ident:
			if unknown[a.Name] || params[a.Name] || !assigned[a.Name] {
				return []string{"<unknown keys>"}
			}
			ks = keys[a.Name]
		default:
			return []string{"<unknown keys>"}
		}
		return columnsIn(ks, cols)
	}
}

// newCheckInputGraph resolves the call graph and which functions re-check.
func newCheckInputGraph(funcs map[string]*checkInputFunc) *checkInputGraph {
	g := &checkInputGraph{
		funcs:    funcs,
		byName:   map[string][]*checkInputFunc{},
		queueAPI: map[string]bool{},
		deferred: map[string]bool{},
		rechecks: map[string]bool{},
		callers:  map[string][]checkInputCaller{},
	}
	queueFile := ""
	for _, f := range funcs {
		g.byName[f.name] = append(g.byName[f.name], f)
		switch f.name {
		case checkInputDeferredPrimitive:
			g.queueAPI[f.key] = true
			queueFile = f.file
		case checkInputImmediatePrimitive:
			g.rechecks[f.key] = true
		}
	}
	for _, f := range funcs {
		for _, c := range f.calls {
			for _, callee := range g.resolve(c) {
				if callee != f {
					g.callers[callee.key] = append(g.callers[callee.key], checkInputCaller{fn: f, pos: c.pos, ref: c.escape && callee.isFunc})
				}
			}
		}
	}
	for _, cs := range g.callers {
		slices.SortFunc(cs, func(a, b checkInputCaller) int {
			if c := strings.Compare(a.fn.key, b.fn.key); c != 0 {
				return c
			}
			return int(a.pos - b.pos)
		})
	}
	// The queue API: the functions of the primitive's file that reach it
	// (the scoped primitives are not part of it).
	for changed := true; changed; {
		changed = false
		for _, f := range funcs {
			if f.file != queueFile || g.queueAPI[f.key] || checkInputScopedPrimitives[f.name] {
				continue
			}
			for _, c := range f.calls {
				if c.call && g.calleeAll(c, g.queueAPI) {
					g.queueAPI[f.key], changed = true, true
					break
				}
			}
		}
	}
	for _, f := range funcs {
		for _, c := range f.calls {
			if c.call && g.calleeAll(c, g.queueAPI) {
				g.deferred[f.key] = true
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, f := range funcs {
			if g.rechecks[f.key] {
				continue
			}
			for _, c := range f.calls {
				if c.call && g.calleeAll(c, g.rechecks) {
					g.rechecks[f.key], changed = true, true
					break
				}
			}
		}
	}
	return g
}

// resolve returns the declarations a reference can mean. A method
// reference on a known receiver type that matches no method of that type
// (an interface, or a type outside the scan) means every method of the
// name.
func (g *checkInputGraph) resolve(c checkInputCall) []*checkInputFunc {
	var out, methods []*checkInputFunc
	for _, f := range g.byName[c.name] {
		switch c.kind {
		case refMethod:
			if f.method {
				methods = append(methods, f)
				if c.recv != "" && f.recv == c.recv {
					out = append(out, f)
				}
			}
		default:
			if !f.method && f.dir == c.dir {
				out = append(out, f)
			}
		}
	}
	if c.kind == refMethod && len(out) == 0 {
		return methods
	}
	return out
}

// calleeAll reports whether c resolves to a declaration and all of them
// are in set.
func (g *checkInputGraph) calleeAll(c checkInputCall, set map[string]bool) bool {
	fs := g.resolve(c)
	if len(fs) == 0 {
		return false
	}
	for _, f := range fs {
		if !set[f.key] {
			return false
		}
	}
	return true
}

// coversAt reports whether f re-checks a write (or call) it does at pos:
// it queues a re-check anywhere, the write sits inside a call of a scoped
// primitive (or its SQL variable held is used there), or f calls something
// that re-checks after pos.
func (g *checkInputGraph) coversAt(f *checkInputFunc, pos token.Pos, held string) bool {
	if g.deferred[f.key] {
		return true
	}
	for _, sc := range f.scopes {
		if sc[0] <= pos && pos < sc[1] {
			return true
		}
		if held == "" {
			continue
		}
		for _, c := range f.calls {
			if c.kind == refLocal && c.name == held && sc[0] <= c.pos && c.pos < sc[1] {
				return true
			}
		}
	}
	for _, c := range f.calls {
		if c.call && c.pos > pos && g.calleeAll(c, g.rechecks) {
			return true
		}
	}
	return false
}

// uncoveredPaths returns call paths through f's write at pos that reach no
// re-check: a function on the path covers it, is an exception, is an uncalled
// writer, or else every caller must cover its call of it. Above a reference
// (the function on the path escapes as a value) no position or queue call
// covers anything, only an exception ends the path. Every call is followed, so
// every exception that ends a path is marked used. But each is followed once,
// and a function without callers is named with one path to it: the number of
// all paths grows exponentially with a name that many methods share.
func (g *checkInputGraph) uncoveredPaths(f *checkInputFunc, pos token.Pos, held string, exceptions map[string]string, used map[string]bool) [][]string {
	type call struct {
		fn  *checkInputFunc
		pos token.Pos
		ref bool
	}
	type step struct {
		call
		from int // the step of the callee
	}
	steps := []step{{call{f, pos, false}, -1}}
	seen := map[call]bool{steps[0].call: true}
	var out [][]string
	for i := 0; i < len(steps); i++ {
		s := steps[i]
		if i > 0 {
			held = ""
		}
		if !s.ref && g.coversAt(s.fn, s.pos, held) {
			continue
		}
		if _, ok := exceptions[s.fn.key]; ok {
			used[s.fn.key] = true
			continue
		}
		callers := g.callers[s.fn.key]
		if _, ok := checkInputUncalledWriters[s.fn.key]; ok && len(callers) == 0 {
			used[s.fn.key] = true
			continue
		}
		for _, c := range callers {
			next := call{c.fn, c.pos, s.ref || c.ref}
			if !seen[next] {
				seen[next] = true
				steps = append(steps, step{next, i})
			}
		}
		if len(callers) == 0 {
			path := []string{s.fn.key + " (no caller re-checks)"}
			for at := s.from; at >= 0; at = steps[at].from {
				path = append(path, steps[at].fn.key)
			}
			slices.Reverse(path)
			out = append(out, path)
		}
	}
	return out
}

// collectCheckInputFuncs scans the non-test Go files under root.
func collectCheckInputFuncs(t *testing.T, root string) map[string]*checkInputFunc {
	t.Helper()
	funcs := map[string]*checkInputFunc{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "node_modules", "migrate", "vendor":
				return filepath.SkipDir
			}
			if isTestOnlyDir(root, path) {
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
		scanCheckInputFile(fset, file, filepath.ToSlash(rel), funcs)
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return funcs
}

// uncoveredCheckInputWrites returns one line per write that is not
// re-checked on some path, and marks the exceptions it used.
func uncoveredCheckInputWrites(g *checkInputGraph, exceptions map[string]string, used map[string]bool) []string {
	var out []string
	for _, f := range g.funcs {
		for _, w := range f.writes {
			for _, path := range g.uncoveredPaths(f, w.pos, w.held, exceptions, used) {
				out = append(out, f.file+":"+strconv.Itoa(w.line)+" "+w.what+": no value re-check on the path "+strings.Join(path, " <- "))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// TestEveryValueCheckInputWriterRechecks requires every write of a check
// input to be followed by a re-check of the activity on every call path, or
// a reasoned exception (see the comment at the top of this file).
//
// Not scanned, by construction: SQL migrations (they convert stored data
// once), the data-import inserter (internal/dataimport/inserter.go, its
// generic INSERT names neither table nor columns; an import restores the
// exported decisions with the exported inputs) and database triggers
// (TestValueCheckInputTriggersAreKnown inventories them).
func TestEveryValueCheckInputWriterRechecks(t *testing.T) {
	g := newCheckInputGraph(collectCheckInputFuncs(t, "../.."))

	for _, prim := range []string{checkInputDeferredPrimitive, checkInputImmediatePrimitive} {
		if len(g.byName[prim]) != 1 {
			t.Fatalf("re-check primitive %s: found %d declarations, want 1; update the guard", prim, len(g.byName[prim]))
		}
	}
	// The scanner must see known writers, and the re-check of those that
	// queue one themselves.
	for want, self := range map[string]bool{
		"internal/database/sport_conflict.go:resolveSportConflictTx":    true,
		"internal/database/lift_candidates_db.go:ConfirmLiftCandidate":  true,
		"internal/database/recording_groups.go:insertMemberTx":          false,
		"internal/database/device_value_rules.go:DeleteDeviceValueRule": true,
		"internal/activityedit/window.go:applyWindowColumns":            false,
		"internal/database/hardware_devices.go:deleteHWDevice":          true,
	} {
		f := g.funcs[want]
		if f == nil || len(f.writes) == 0 {
			t.Fatalf("scanner did not find the check-input writer %s; update the scanner", want)
		}
		if self && !g.coversAt(f, f.writes[0].pos, f.writes[0].held) {
			t.Fatalf("scanner does not see the re-check of %s; update the scanner", want)
		}
	}

	used := map[string]bool{}
	problems := uncoveredCheckInputWrites(g, checkInputWriterExceptions, used)
	for key, reason := range checkInputUncalledWriters {
		switch {
		case strings.TrimSpace(reason) == "":
			problems = append(problems, key+": uncalled writer without a reason")
		case g.funcs[key] == nil:
			problems = append(problems, key+": uncalled writer names no function")
		case len(g.callers[key]) > 0:
			problems = append(problems, key+": listed as uncalled but has callers; remove it")
		}
	}
	for key, reason := range checkInputWriterExceptions {
		switch {
		case strings.TrimSpace(reason) == "":
			problems = append(problems, key+": exception without a reason")
		case g.funcs[key] == nil:
			problems = append(problems, key+": exception names no function")
		case !used[key]:
			problems = append(problems, key+": exception ends no uncovered path; remove it")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("check-input writes without a value re-check (queue one with enqueueValueRecheckTx or a wrapper, "+
			"run ApplyActivityTotalsTx after the write, or add a reasoned checkInputWriterExceptions entry):\n  %s",
			strings.Join(problems, "\n  "))
	}
}

// TestCheckInputWriterAnalysis runs the analysis on a synthetic package:
// it must flag exactly the writes that reach no re-check.
func TestCheckInputWriterAnalysis(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "synthetic")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"queue.go": `package synthetic

func enqueueValueRecheckTx() {}
func enqueueValueRecheckIDsTx() { enqueueValueRecheckTx() }
func watchValueCheckInputsTx(write func() error) { _ = write() }
`,
		"totals.go": `package synthetic

func ApplyActivityTotalsTx() {}
func applyTotals()           { ApplyActivityTotalsTx() }
`,
		"writers.go": `package synthetic

func exec(sql string) {}
func mount(h func())  {}

func queuedAnywhere() {
	enqueueValueRecheckIDsTx()
	exec("DELETE FROM activity_sensors WHERE activity_id = $1")
}

func insideWatch() {
	watchValueCheckInputsTx(func() error {
		exec("UPDATE activities SET sport_type = $2 WHERE id = $1")
		return nil
	})
}

func heldInsideWatch() {
	q := "UPDATE activities SET is_virtual = $2 WHERE id = $1"
	watchValueCheckInputsTx(func() error { exec(q); return nil })
}

func outsideWatch() {
	exec("UPDATE activities SET is_indoor = true WHERE id = $1")
	watchValueCheckInputsTx(func() error { return nil })
}

func totalsAfter() {
	exec("INSERT INTO activity_events (activity_id) VALUES ($1)")
	applyTotals()
}

func totalsBefore() {
	applyTotals()
	exec("INSERT INTO activity_events (activity_id) VALUES ($1)")
}

func helperWrite() { exec("DELETE FROM activity_lift_candidates WHERE id = $1") }

func callerQueues() {
	helperWrite()
	enqueueValueRecheckTx()
}

func callerForgets() { helperWrite() }

func handlerWrite() { exec("DELETE FROM recording_group_members WHERE activity_id = $1") }

func router() {
	mount(handlerWrite)
	ApplyActivityTotalsTx()
}

func notAnInput() { exec("UPDATE activities SET title = $2 WHERE id = $1") }

type Identifier []string

func copyFrom(table Identifier) {}

func quotedActivities() { exec("UPDATE \"activities\" SET is_indoor = true WHERE id = $1") }

func quotedSchemaTable() { exec("DELETE FROM \"public\".\"activity_events\" WHERE id = $1") }

func mergeSensors() {
	exec("MERGE INTO activity_sensors s USING (SELECT 1) x ON false WHEN NOT MATCHED THEN INSERT DEFAULT VALUES")
}

func mergeActivities() { exec("MERGE INTO activities a USING (SELECT 1) x ON false WHEN MATCHED THEN DELETE") }

func truncateList() { exec("TRUNCATE TABLE gear, activity_events RESTART IDENTITY") }

func truncateGroups() { exec("TRUNCATE ONLY recording_groups") }

func copySensors() { copyFrom(Identifier{"public", "activity_sensors"}) }

func copyHeld() {
	target := Identifier{"activity_streams"}
	copyFrom(target)
}

func deleteDevice() { exec("DELETE FROM devices WHERE id = $1") }

func deleteDeviceQueued() {
	exec("DELETE FROM devices WHERE id = $1")
	enqueueValueRecheckIDsTx()
}

func mergeNotAnInput() { exec("MERGE INTO gear g USING (SELECT 1) x ON false WHEN MATCHED THEN DELETE") }

func updateDeviceNotAnInput() { exec("UPDATE devices SET product_name = $2 WHERE id = $1") }
`,
	}
	// Methods that share a name and call each other by it have more paths
	// between them than memory can hold.
	for i := range 40 {
		files[fmt.Sprintf("shared%d.go", i)] = fmt.Sprintf("package synthetic\n\ntype shared%d struct{}\n\nfunc (shared%d) share(x any) { x.share(nil) }\n", i, i)
	}
	files["shared0.go"] += "\nfunc enterShared(x any) { x.share(nil) }\n"
	files["shared39.go"] = strings.Replace(files["shared39.go"], "{ x.share", "{ exec(\"DELETE FROM recording_groups\"); x.share", 1)
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := newCheckInputGraph(collectCheckInputFuncs(t, root))
	var got []string
	for _, line := range uncoveredCheckInputWrites(g, map[string]string{}, map[string]bool{}) {
		_, path, _ := strings.Cut(line, ": no value re-check on the path ")
		got = append(got, path)
	}
	want := []string{
		"internal/synthetic/shared39.go:share <- internal/synthetic/shared0.go:enterShared (no caller re-checks)",
		"internal/synthetic/writers.go:copyHeld (no caller re-checks)",
		"internal/synthetic/writers.go:copySensors (no caller re-checks)",
		"internal/synthetic/writers.go:deleteDevice (no caller re-checks)",
		"internal/synthetic/writers.go:handlerWrite <- internal/synthetic/writers.go:router (no caller re-checks)",
		"internal/synthetic/writers.go:helperWrite <- internal/synthetic/writers.go:callerForgets (no caller re-checks)",
		"internal/synthetic/writers.go:mergeActivities (no caller re-checks)",
		"internal/synthetic/writers.go:mergeSensors (no caller re-checks)",
		"internal/synthetic/writers.go:outsideWatch (no caller re-checks)",
		"internal/synthetic/writers.go:quotedActivities (no caller re-checks)",
		"internal/synthetic/writers.go:quotedSchemaTable (no caller re-checks)",
		"internal/synthetic/writers.go:totalsBefore (no caller re-checks)",
		"internal/synthetic/writers.go:truncateGroups (no caller re-checks)",
		"internal/synthetic/writers.go:truncateList (no caller re-checks)",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("uncovered paths:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}
