package database

import (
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

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// governedTotalsColumns are the activity columns only the totals write path
// (ApplyActivityTotalsTx in value_totals.go) may write: the governed totals
// and their source mirrors.
var governedTotalsColumns = []string{
	"distance_m",
	"elevation_gain_m",
	"elevation_loss_m",
	"moving_time_s",
	"avg_speed_ms",
	"max_speed_ms",
	"distance_source",
	"elevation_source",
}

// totalsWriterException allows the SQL of one function (or of a whole file
// when fn is empty) to write governed columns or to build a dynamic SET list
// on activities. file is relative to services/api.
type totalsWriterException struct {
	file, fn, reason string
}

// totalsWriterExceptions lists every place outside the write path that may
// write a governed column of activities, or that builds an UPDATE activities
// SET list from values the scanner cannot read. Each entry carries its
// reason; a new entry needs the same scrutiny.
//
// Not scanned, by construction: SQL migrations (.sql files, they convert
// stored data once) and the data-import inserter
// (internal/dataimport/inserter.go), whose generic INSERT names neither the
// table nor the columns as literals; it restores the exported effective
// values together with the exported decision rows, so both stay consistent.
var totalsWriterExceptions = []totalsWriterException{
	{"internal/database/value_totals.go", "", "the totals write path itself"},
	{"internal/database/activity_insert.go", "insertActivityOnQuerier",
		"initial INSERT of a new activity; every caller runs ApplyActivityTotals for it before the import completes"},
	{"internal/database/activities_parent.go", "insertActivityWithParent",
		"initial INSERT of a multisport child; the import runs ApplyActivityTotals for it like for insertActivityOnQuerier"},
	{"internal/database/activities_parent.go", "aggregateParentMetrics",
		"a multisport parent holds the sum of its children; the write path leaves parents unchanged (no check)"},
	{"internal/database/activity_delete.go", "updateParentsAfterDeleteTx",
		"clears the sum of the children of a multisport parent whose last child was deleted; the write path leaves parents unchanged (no check)"},
	{"internal/handler/fusion_merge_metadata.go", "createMergedActivity",
		"initial INSERT of a merged activity as a copy of its metadata source; the merge stores its totals through ApplyActivityTotalsTx in the same transaction"},
	{"internal/activityedit/split.go", "SplitTx",
		"initial INSERT of the second part of a split; both parts get ApplyActivityTotals right after"},
	{"internal/dataimport/value_decisions_dem.go", "markImportedDEMDecisionsFallbackTx",
		"data import: turns imported dem decisions into the dem_unavailable fallback and sets the elevation columns to the file values of the same rows, in the transaction that inserts them (the imported streams carry recorded altitude)"},
	{"internal/database/testdb/equipment.go", "SeedLegacyEquipment",
		"test data only: synthetic activities whose totals belong to the equipment totals inserted with them"},
	{"internal/database/testdb/outings.go", "SeedOutings",
		"test data only: synthetic activities without recordings, whose totals the expected statistics are based on"},
	{"internal/database/testdb/recording_groups.go", "SeedRecordingGroups",
		"test data only: synthetic activities without recordings, whose tags, summits and workouts are counted"},

	// Dynamic SET lists: the scanner cannot see the column names, another
	// guard keeps the governed columns out.
	{"internal/database/counting_settings.go", "buildParentCountingSQL",
		"only boolean flags from model.CountingColumn; TestTotalsWriteGuardCountingColumns"},
	{"internal/database/enrichment_db.go", "updateEnrichmentFieldsExec",
		"dynamic SET list from validEnrichmentCols; TestValidEnrichmentColsExcludeGovernedTotals"},
	{"internal/database/enrichment_db.go", "updateEnrichmentFieldsSafeExec",
		"dynamic SET list from validEnrichmentCols; TestValidEnrichmentColsExcludeGovernedTotals"},
	{"internal/database/activity_update.go", "updateActivityColumnsTx",
		"dynamic SET list of user-editable fields built by UpdateActivityMetadataTx; its literal Set/SetExpr columns are scanned"},
	{"internal/database/activity_update.go", "updateActivityColumnsWithTags",
		"dynamic SET list of user-editable fields built by UpdateActivity; its literal Set/SetExpr columns are scanned"},
	{"internal/database/activity_parser_metrics.go", "buildParserMetricsSQL",
		"dynamic SET list of parser metrics; its literal Set/SetExpr columns are scanned"},
	{"internal/database/rule_changes.go", "applyRuleActivityChangeTx",
		"boolean activity flags from rules.AllowedSetFieldBoolColumns or model.CountingColumn; TestRuleBoolColumnsExcludeGovernedTotals"},
	{"internal/database/tags_modifiers.go", "applyModifierFlagToActivities",
		"column from the modifier registry (boolean modifier flags only)"},
	{"internal/database/tags_merge.go", "mergeTagActivitiesTx",
		"column from the modifier registry (boolean modifier flags only) when merging into a system modifier tag"},
	{"internal/database/activity_country_backfill.go", "backfillActivityCountries",
		"dynamic SET list of geocoded place-name columns"},
	{"internal/handler/fusion_merge_metadata.go", "applyFusionMetadataOverrides",
		"dynamic SET lists from fieldMapAggregates and sessionOnlyCOALESCECols; TestFusionOverrideColumnsExcludeGovernedTotals"},
	{"internal/database/activity_sidecar_metrics.go", "buildSidecarMetricsUpdateSQL",
		"dynamic SET list from sidecarMetricColumns; the sidecar totals go through ApplyActivityTotalsTx (applySidecarMetricsTx); TestSidecarMetricColumnsExcludeGovernedTotals"},
	{"cmd/restore/main.go", "applyMetaUserFields",
		"dynamic SET list of meta-file user fields (title, flags, location); value decisions are restored through ApplyActivityTotals"},
}

var (
	// The table name may be quoted ("activities").
	reInsertActivities = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?"?activities"?\s*\(([^)]*)\)`)
	reUpdateActivities = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:public\.)?"?activities\b"?(?:\s+(?:as\s+)?([a-z_][a-z0-9_]*))?\s+set\b(.*)`)
	reAssignTarget     = regexp.MustCompile(`(?is)^\s*(?:[a-z_][a-z0-9_]*\.)?([a-z_][a-z0-9_]*)\s*=`)
	reAssignTuple      = regexp.MustCompile(`(?is)^\s*\(([^)]*)\)\s*=`)
	reFormatVerb       = regexp.MustCompile(`%[-+# 0-9.]*[a-z]`)
	reStopKeyword      = regexp.MustCompile(`(?i)^(from|where|returning)\b`)
)

// totalsWriteFinding is one direct write found by the scanner.
type totalsWriteFinding struct {
	file, fn, what string
	line           int
}

// TestTotalsWriteGuard fails on any direct write of a governed column of
// activities outside the totals write path: a literal UPDATE
// activities SET list or INSERT INTO activities column list naming one, a
// literal SET fragment ("distance_m = …") or setBuilder.Set/SetExpr call for
// one, and any UPDATE activities whose SET list is built dynamically —
// unless the enclosing function is listed in totalsWriterExceptions.
func TestTotalsWriteGuard(t *testing.T) {
	findings := scanTotalsWrites(t, filepath.Join("..", ".."))

	// The scanner must see the write path's own dynamic UPDATE and the
	// listed INSERTs; finding nothing means it is broken.
	seen := map[string]bool{}
	for _, f := range findings {
		seen[f.file+":"+f.fn] = true
	}
	for _, want := range []string{
		"internal/database/value_totals.go:writeTotalsColumns",
		"internal/database/activity_insert.go:insertActivityOnQuerier",
		"internal/database/activities_parent.go:aggregateParentMetrics",
		"internal/handler/fusion_merge_metadata.go:createMergedActivity",
	} {
		if !seen[want] {
			t.Fatalf("scanner did not report %s; found %d writes — update the scanner", want, len(findings))
		}
	}

	used := map[int]bool{}
	var bad []string
	for _, f := range findings {
		idx := slices.IndexFunc(totalsWriterExceptions, func(e totalsWriterException) bool {
			return e.file == f.file && (e.fn == "" || e.fn == f.fn)
		})
		if idx >= 0 {
			used[idx] = true
			continue
		}
		bad = append(bad, f.file+":"+strconv.Itoa(f.line)+" ("+f.fn+"): "+f.what)
	}
	slices.Sort(bad)
	if len(bad) > 0 {
		t.Errorf("governed activity totals written outside ApplyActivityTotals "+
			"(route them through the write path, or add a reasoned totalsWriterExceptions entry):\n  %s",
			strings.Join(bad, "\n  "))
	}
	// A stale exception hides nothing today but would silently allow a
	// later write in the same place.
	for i, e := range totalsWriterExceptions {
		if !used[i] {
			t.Errorf("totalsWriterExceptions entry %s %q matches no write; remove it", e.file, e.fn)
		}
	}
}

// TestTotalsWriteGuardDetects runs the classifier on representative SQL so a
// regex change cannot silently turn the guard off.
func TestTotalsWriteGuardDetects(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{`UPDATE activities SET distance_m = $2 WHERE id = $1`, true},
		{`UPDATE activities a SET title = $2, a.elevation_source = 'dem' WHERE a.id = $1`, true},
		{`UPDATE activities SET title = COALESCE($2, title), moving_time_s = $3 WHERE id = $1`, true},
		{`UPDATE activities SET (avg_speed_ms, title) = ($2, $3) WHERE id = $1`, true},
		{`UPDATE activities t SET x = COALESCE(t.x, s.x) FROM activities s WHERE t.id = $1`, false},
		{`UPDATE activities SET title = $2 WHERE id = $1 AND distance_m = 0`, false},
		{`UPDATE activities SET has_gps = EXISTS(SELECT 1 FROM s WHERE a, distance_m = 1) WHERE id = $1`, false},
		{`UPDATE activities SET %s WHERE id = $1`, true},
		{`UPDATE activities SET %s = $1 WHERE id = ANY($2)`, true},
		{`UPDATE activities SET lift_count = (SELECT 1 FROM x WHERE y %s) WHERE id = $1`, false},
		{`UPDATE activities SET `, true},
		{`UPDATE activities_stats SET distance_m = 1`, false},
		{`INSERT INTO activities (id, user_id, elevation_loss_m) VALUES ($1, $2, $3)`, true},
		{`INSERT INTO activities (id, user_id, title) VALUES ($1, $2, $3)`, false},
		{`max_speed_ms = %s`, true},
		{`max_cadence = %s`, false},
		{`SELECT COALESCE(a.elevation_source = 'dem', false) FROM activities a`, false},
	} {
		if got := classifyTotalsSQL(tc.sql) != ""; got != tc.want {
			t.Errorf("classifyTotalsSQL(%q) flagged = %v, want %v", tc.sql, got, tc.want)
		}
	}
}

// scanTotalsWrites returns the governed-column writes and dynamic activities
// SET lists in the non-test Go files below root.
func scanTotalsWrites(t *testing.T, root string) []totalsWriteFinding {
	t.Helper()
	var out []totalsWriteFinding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "node_modules" {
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
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		report := func(fn string, pos token.Pos, what string) {
			out = append(out, totalsWriteFinding{file: rel, fn: fn, what: what, line: fset.Position(pos).Line})
		}
		for _, decl := range file.Decls {
			fn := ""
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(n.Value)
					if err != nil {
						return true
					}
					if what := classifyTotalsSQL(s); what != "" {
						report(fn, n.Pos(), what)
					}
				case *ast.CallExpr:
					// setBuilder.Set("col", v) and meta-field lists such as
					// {"col", v} pass the column name alone.
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Set" || len(n.Args) == 0 {
						return true
					}
					if lit, ok := n.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if col, err := strconv.Unquote(lit.Value); err == nil && slices.Contains(governedTotalsColumns, strings.ToLower(col)) {
							report(fn, lit.Pos(), "Set("+col+")")
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan totals writers: %v", err)
	}
	return out
}

// classifyTotalsSQL returns a description when s writes a governed column of
// activities or builds a dynamic activities SET list, else "".
func classifyTotalsSQL(s string) string {
	return classifyActivityColumnSQL(s, governedTotalsColumns, true)
}

// classifyActivityColumnSQL returns a description when s writes one of cols
// of activities (a literal UPDATE activities SET list or INSERT INTO
// activities column list naming one) or builds a dynamic activities SET
// list, else "". With fragments, a lone SET fragment of a dynamic builder
// ("col = %s") naming one of cols counts as a write too.
func classifyActivityColumnSQL(s string, cols []string, fragments bool) string {
	if m := reInsertActivities.FindStringSubmatch(s); m != nil {
		if found := columnsIn(strings.Split(m[1], ","), cols); len(found) > 0 {
			return "INSERT INTO activities (" + strings.Join(found, ", ") + ")"
		}
	}
	if m := reUpdateActivities.FindStringSubmatch(s); m != nil {
		set := m[2]
		if strings.TrimSpace(set) == "" {
			return "UPDATE activities with a dynamic SET list"
		}
		var targets []string
		for _, item := range splitSetItems(set) {
			if t := reAssignTuple.FindStringSubmatch(item); t != nil {
				targets = append(targets, strings.Split(t[1], ",")...)
			} else if t := reAssignTarget.FindStringSubmatch(item); t != nil {
				targets = append(targets, t[1])
			} else if reFormatVerb.MatchString(item) {
				// The assignment target is filled in at run time.
				return "UPDATE activities with a dynamic SET list"
			}
		}
		if found := columnsIn(targets, cols); len(found) > 0 {
			return "UPDATE activities SET " + strings.Join(found, ", ")
		}
		return ""
	}
	// A SET fragment of a dynamic builder: "distance_m = %s".
	if !fragments {
		return ""
	}
	if t := reAssignTarget.FindStringSubmatch(s); t != nil && !strings.Contains(strings.ToLower(s), "select") {
		if found := columnsIn([]string{t[1]}, cols); len(found) > 0 {
			return "SET fragment " + strings.TrimSpace(s)
		}
	}
	return ""
}

// columnsIn returns the columns among names (qualifiers dropped) that are
// in cols.
func columnsIn(names, cols []string) []string {
	var out []string
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if i := strings.LastIndexByte(n, '.'); i >= 0 {
			n = n[i+1:]
		}
		if slices.Contains(cols, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// splitSetItems splits a SET list at its top-level commas and stops at a
// top-level FROM, WHERE or RETURNING. Parentheses and quoted strings are
// skipped, so commas and keywords inside expressions do not split.
func splitSetItems(set string) []string {
	var items []string
	depth, start := 0, 0
	inQuote := byte(0)
	for i := 0; i < len(set); i++ {
		c := set[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			inQuote = c
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				items = append(items, set[start:i])
				start = i + 1
			}
		default:
			if depth == 0 && (i == 0 || !isIdentByte(set[i-1])) && reStopKeyword.MatchString(set[i:]) {
				return append(items, set[start:i])
			}
		}
	}
	return append(items, set[start:])
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '.' || c == '$' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func TestTotalsWriteGuardCountingColumns(t *testing.T) {
	for _, area := range model.CountingAreas {
		col := model.CountingColumn(area)
		if !strings.HasPrefix(col, "exclude_from_") || slices.Contains(governedTotalsColumns, col) || slices.Contains(checkInputActivityColumns(), col) {
			t.Errorf("counting area %q cannot write %q", area, col)
		}
	}
}
