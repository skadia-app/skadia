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

// demWriterKind says what a writer of activity_streams stores as altitude
// and therefore what it owes an elevation decision dem.
type demWriterKind int

const (
	// demWriterParsed stores freshly parsed (recorded) altitude over the
	// stream of an existing activity: it must call
	// ReapplyDEMToParsedStreamsTx before the write.
	demWriterParsed demWriterKind = iota + 1
	// demWriterNew writes the stream of an activity that has no decision
	// rows yet (a new activity); its decisions are set afterwards.
	demWriterNew
	// demWriterStored writes back altitude it read from the stored stream
	// (or does not touch altitude), so model altitude stays model altitude.
	demWriterStored
	// demWriterTransition is the elevation model transition itself: it
	// writes model altitude or restores the recorded one together with the
	// decision change.
	demWriterTransition
	// demWriterPrimitive is a write primitive; its callers are classified.
	demWriterPrimitive
)

type demWriterClass struct {
	kind   demWriterKind
	reason string
}

// demStreamWriters classifies every function that writes activity_streams
// (SQL literal or COPY, as found by collectStreamWriteSites) or calls one of
// demStreamWritePrimitives. Keys are "<path relative to services/api>:<func>".
var demStreamWriters = map[string]demWriterClass{
	// Parsed altitude over an existing stream.
	"internal/dataimport/split_restore.go:restoreSplitPart": {demWriterParsed, "account restore replays split recordings after the value decisions are restored"},
	"internal/handler/recompute_writes.go:replaceStreams":   {demWriterParsed, "reprocess stores the re-parsed file"},
	"internal/importer/service.go:replaceParsedStreams":     {demWriterParsed, "import and re-import store the parsed file (PostProcess group A)"},

	// New activities.
	"cmd/restore/main.go:restoreOne": {demWriterNew, "restore creates the activity; a dem decision is restored afterwards through ApplyDEMElevation or its fallback"},

	// Stored altitude written back.
	"internal/handler/fusion_streams.go:finalizeStreamsMerge": {demWriterStored,
		"fusion builds a new merged activity from the stored streams of its sources"},
	"internal/handler/developer_field_reimport.go:reimportActivityDeveloperFields": {demWriterStored,
		"RewriteStreams fills developer fields into the stored rows"},
	"internal/handler/admin_stream_dedup.go:applyStreamDedupActivity": {demWriterStored,
		"dedup removes duplicate stored rows"},
	"internal/database/activity_streams.go:UpdateStreamSpeeds": {demWriterStored, "speed smoothing writes speeds only"},
	"internal/database/activity_streams.go:deleteStreams":      {demWriterStored, "deletes rows"},
	"internal/handler/editor.go:applyGPSEditsToStreams":        {demWriterStored, "editor GPS edits keep the stored altitude"},
	"internal/handler/editor.go:applyHREditsToStreams":         {demWriterStored, "editor heart rate edits keep the stored altitude"},
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx": {demWriterStored,
		"merges fields of stored streams (no production caller)"},
	"internal/activityedit/split.go:SplitTx": {demWriterStored,
		"part 2 copies stored rows; never over model altitude: a plain split is refused then, the split in one step restores the recorded altitude first"},
	"internal/database/gdpr_purge_table_cleanup.go:deleteUserDataPhase1": {demWriterStored, "user deletion"},

	// The elevation model transition.
	"internal/database/dem.go:ApplyDEMElevation": {demWriterTransition, "applies the elevation model to the stored stream"},
	"internal/handler/value_transitions.go:restoreRecordedAltitude": {demWriterTransition,
		"switch-back from dem restores the recorded altitude with DEMStreamRestored (DEMStreamUncorrected, the dem fallback, before a split in one step)"},

	// Primitives.
	"internal/database/activity_streams.go:copyStreams":             {demWriterPrimitive, "COPY primitive"},
	"internal/database/activity_streams.go:InsertStreams":           {demWriterPrimitive, "insert primitive"},
	"internal/database/stream_rewrite.go:ReplaceStreamsTx":          {demWriterPrimitive, "replace primitive"},
	"internal/database/stream_rewrite.go:ReplaceStreams":            {demWriterPrimitive, "replace primitive"},
	"internal/database/stream_rewrite.go:RewriteStreams":            {demWriterPrimitive, "read-modify-write primitive of stored rows"},
	"internal/handler/original_streams.go:replaceStreamsAndTrackTx": {demWriterPrimitive, "replace primitive with the track"},
}

// demStreamWritePrimitives are the functions whose calls write stream rows.
var demStreamWritePrimitives = map[string]bool{
	"ReplaceStreams":           true,
	"ReplaceStreamsTx":         true,
	"InsertStreams":            true,
	"InsertStreamsTx":          true,
	"RewriteStreams":           true,
	"replaceStreamsAndTrackTx": true,
}

// TestEveryParsedAltitudeWriterReappliesDEM requires every writer of
// activity_streams to be classified by what it stores as altitude, and
// every writer of parsed altitude over an existing stream to re-apply the
// elevation model (ReapplyDEMToParsedStreamsTx). A new writer fails until
// it is classified here.
func TestEveryParsedAltitudeWriterReappliesDEM(t *testing.T) {
	sites := map[string]string{} // where -> position
	for where, s := range collectStreamWriteSites(t, "../..") {
		sites[where] = s.pos
	}
	reapplies := map[string]bool{}
	for where, c := range collectStreamPrimitiveCallers(t, "../..") {
		if _, ok := sites[where]; !ok {
			sites[where] = c.pos
		}
		reapplies[where] = c.reapplies
	}
	for _, want := range []string{
		"internal/handler/recompute_writes.go:replaceStreams",
		"internal/importer/service.go:replaceParsedStreams",
		"cmd/restore/main.go:restoreOne",
	} {
		if _, ok := sites[want]; !ok {
			t.Fatalf("scanner did not find the writer %s; update the scanner", want)
		}
	}

	var problems []string
	for where, pos := range sites {
		c, ok := demStreamWriters[where]
		switch {
		case !ok:
			problems = append(problems, where+" ("+pos+"): unclassified activity_streams writer; classify it in dem_writers_guard_test.go")
		case c.reason == "":
			problems = append(problems, where+": classified without a reason")
		case c.kind == demWriterParsed && !reapplies[where]:
			problems = append(problems, where+" ("+pos+"): stores parsed altitude but does not call ReapplyDEMToParsedStreamsTx")
		}
	}
	for where := range demStreamWriters {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": classified writer no longer exists")
		}
	}
	slices.Sort(problems)
	if len(problems) > 0 {
		t.Errorf("activity_streams writers out of sync with the elevation model rule:\n  %s", strings.Join(problems, "\n  "))
	}
}

type streamPrimitiveCaller struct {
	pos       string
	reapplies bool // the function calls ReapplyDEMToParsedStreamsTx
}

// collectStreamPrimitiveCallers returns every non-test function under root
// that calls one of demStreamWritePrimitives.
func collectStreamPrimitiveCallers(t *testing.T, root string) map[string]streamPrimitiveCaller {
	t.Helper()
	out := map[string]streamPrimitiveCaller{}
	callName := func(call *ast.CallExpr) string {
		switch f := call.Fun.(type) {
		case *ast.Ident:
			return f.Name
		case *ast.SelectorExpr:
			return f.Sel.Name
		}
		return ""
	}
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
			hit, reapplies := token.NoPos, false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := callName(call)
				if demStreamWritePrimitives[name] && !hit.IsValid() {
					hit = call.Pos()
				}
				reapplies = reapplies || name == "ReapplyDEMToParsedStreamsTx"
				return true
			})
			if hit.IsValid() {
				out[rel+":"+fd.Name.Name] = streamPrimitiveCaller{
					pos:       rel + ":" + strconv.Itoa(fset.Position(hit).Line),
					reapplies: reapplies,
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out
}
