package handler

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
	"testing"
)

func TestSegmentRecomputePathsAvoidPreDelete(t *testing.T) {
	for _, tc := range []struct {
		file string
		fn   string
	}{
		{"segments_recompute.go", "RecomputeSegment"},
		{"segments_publish.go", "PublishSegment"},
		{"segment_matching.go", "MatchActivitySegments"},
		{"recompute_activity.go", "reprocessActivity"},
		{"recompute_enrichment.go", "clearGeoData"},
		{"recompute_reconcile.go", "reconcileActivity"},
	} {
		body := functionBodyString(t, tc.file, tc.fn)
		if strings.Contains(body, "DELETE FROM segment_efforts") {
			t.Fatalf("%s.%s deletes segment efforts beforehand; recompute must supersede active rows atomically", tc.file, tc.fn)
		}
	}
}

func TestCreateBackfillRefreshesSegmentRanks(t *testing.T) {
	body := functionBodyString(t, "segments_create.go", "backfillSegmentEfforts")
	if !strings.Contains(body, "UpdateSegmentEffortRanks(ctx, segmentID)") {
		t.Fatalf("backfillSegmentEfforts does not refresh ranks/counts after backfill")
	}
}

func findFunction(file *ast.File, name string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

func functionBodyString(t *testing.T, filename, name string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	fn := findFunction(file, name)
	if fn == nil {
		t.Fatalf("%s not found in %s", name, filename)
	}
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, fn.Body); err != nil {
		t.Fatalf("print %s body: %v", name, err)
	}
	return buf.String()
}
