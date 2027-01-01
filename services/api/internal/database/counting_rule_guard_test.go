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
)

// countingRuleRe finds conditions of a query on the columns and the table that
// decide whether an activity counts. Lists of selected or written columns do
// not match, assignments of a constant do.
var countingRuleRe = func() *regexp.Regexp {
	const (
		// An alias may also be a verb of fmt.
		column = `(?:(?:\w+|%s|%\[\d+\]s)\.)?(?:is_group_secondary|exclude_from_\w+)\b`
		merges = `(?:public\.)?activity_fusion_memberships\b`
		// A subquery up to its table, with one level of parentheses in between.
		selected = `SELECT\b[^()]*(?:\([^()]*\)[^()]*?)*?\b(?:FROM|JOIN)\s+` + merges
	)
	return regexp.MustCompile(`(?is)` + strings.Join([]string{
		`\b(?:NOT|WHERE|AND|OR|WHEN|FILTER)\b[\s(]*(?:COALESCE\s*\(\s*)?` + column,
		`\b` + column + `(?:\s*,\s*false\s*\))?\s*(?:=|<>|!=|IS)\s*(?:NOT\s+)?(?:true|false|DISTINCT)\b`,
		`\bNOT\s+(?:EXISTS|IN|\w+\.id\s+IN)\s*\(\s*` + selected,
		`(?:<>|!=)\s*ALL\s*\(\s*` + selected,
		`\bEXCEPT\s+(?:ALL\s+)?` + selected,
		`\bLEFT\s+(?:OUTER\s+)?JOIN\s+` + merges,
	}, "|"))
}()

var sqlCommentRe = regexp.MustCompile(`--[^\n]*`)

// namedNodes returns the functions and the declared constants and variables of a
// file by name.
func namedNodes(file *ast.File) map[string][]ast.Node {
	nodes := map[string][]ast.Node{}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			nodes[d.Name.Name] = append(nodes[d.Name.Name], d)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					nodes[v.Names[0].Name] = append(nodes[v.Names[0].Name], v)
				}
			}
		}
	}
	return nodes
}

// joinedStrings returns the string literals below a node. The parts of a
// concatenation come back as one string, with an x for every part that is not a
// literal, so that a condition with an inserted alias stays readable.
func joinedStrings(root ast.Node) []string {
	var out []string
	var join func(ast.Expr) string
	join = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			if e.Kind != token.STRING {
				return "x"
			}
			if s, err := strconv.Unquote(e.Value); err == nil {
				return s
			}
			return "x"
		case *ast.ParenExpr:
			return join(e.X)
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				return join(e.X) + join(e.Y)
			}
		}
		out = append(out, joinedStrings(e)...)
		return "x"
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.BasicLit:
			out = append(out, join(e))
			return false
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				out = append(out, join(e.X)+join(e.Y))
				return false
			}
		}
		return true
	})
	return out
}

// countingRuleReaders are the functions and declarations, by file, whose SQL may
// check the columns behind the counting rule itself, with the reason. Everything
// else asks skadia_activity_recordings and the views built on it, through the
// helpers in activity_counting.go.
var countingRuleReaders = map[string]string{
	"internal/database/activities_parent.go:CorrectMixedMultisportFlagsTx":    "writes the exclusion of a multisport parent",
	"internal/database/activities_parent.go:aggregateParentMetrics":           "adds up the legs of a parent, without the sources of an old merge",
	"internal/database/activities_reprocess.go:getActivityReprocessInfo":      "looks for the multisport parent, not for the result of a merge",
	"internal/database/activity_import.go:FindActivitiesByTimeRange":          "duplicate check: every recording except results of merges",
	"internal/database/activity_photos.go:returnActivityPhotosTx":             "takes a merge apart: finds the recording shown instead of a hidden source",
	"internal/database/activity_rule_map.go:activityRuleMapSQL":               "offers the group role as a condition of the rules",
	"internal/database/best_efforts.go:getBestEffortExclusions":               "lists the recording’s own records switch so it can be undone",
	"internal/database/counting_settings.go:inheritedCountingSQL":             "checks for a parent or secondary before loading exclusions from the contributions view",
	"internal/database/fusion.go:FusionSourceIDs":                             "adds the legs of a source, without the sources of an old merge",
	"internal/database/fusion.go:NotFusionSourceSQL":                          "the shared condition for the partner search of merges",
	"internal/database/fusion.go:fusionRefSQL":                                "partner search: results of merges do not look for partners",
	"internal/database/garmin_fetch.go:StoreGarminIDs":                        "writes no Garmin ID to the result of a merge, which has several recordings",
	"internal/database/recorded_gear.go:notMergedSQL":                         "relation between two activities, not whether one counts",
	"internal/database/recording_group_join.go:JoinGroupOfSecondaryTx":        "asks for the group role, to hand it on to the second part of a split",
	"internal/database/recording_group_release.go:removeRecordingsTx":         "writes the group role",
	"internal/database/recording_groups.go:ReleaseMultisportLegsFromGroupsTx": "writes the group role",
	"internal/database/recording_groups.go:RemoveRecordingGroupMember":        "writes the group role",
	"internal/database/rule_changes.go:applyRuleActivityChangeTx":             "writes the exclusion for a rule",
	"internal/database/value_review_scope.go:valueReviewOpenSQL":              "names the reason why a value is not reviewed",
	"internal/database/value_review_scope.go:valueReviewPartsSQL":             "names the reason why a value is not reviewed",
	"internal/database/value_totals.go:multisportParentSQL":                   "tells legs from the sources of an old merge",
	"internal/database/workshop_decision.go:openProposalSQL":                  "relation to a merge, next to the shared condition",
	"internal/database/workshop_takeover.go:loadWorkshopZoneHints":            "reads the time zones of recordings, counts nothing",
	"internal/dataimport/engine_activities.go:restoreRecordExclusion":         "translates the legacy exclusion for all record categories during restore",
	"internal/handler/fusion.go:GetFusionCandidates":                          "partner search: members of a group are offered through their primary",
	"internal/handler/fusion_revert.go:restoreFusionLinksTx":                  "takes a merge apart",
	"internal/handler/fusion_streams.go:updateFusionWindowTx":                 "tells legs from the sources of an old merge",
}

// forEachQuery calls visit with every string literal outside of tests and
// migrations, see joinedStrings, and with the query files of the ML service and
// the scripts for administrators. key is the file with the function or the
// declaration.
func forEachQuery(t *testing.T, visit func(key, sql string)) {
	t.Helper()
	const api = "../.."
	err := filepath.WalkDir(api, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "migrate" || isTestOnlyDir(api, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(api, path)
		if err != nil {
			return err
		}
		for name, nodes := range namedNodes(file) {
			for _, node := range nodes {
				for _, sql := range joinedStrings(node) {
					visit(filepath.ToSlash(rel)+":"+name, sql)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The query files of the ML service and the scripts for administrators.
	for _, dir := range []string{"../../../ml", "../../../../scripts"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
				return err
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			visit(filepath.ToSlash(path), sqlCommentRe.ReplaceAllString(string(content), ""))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestCountingRuleHasOneHome keeps the rule which activities count in the views.
// A new query with its own condition must use the shared helpers instead, or be
// listed with a reason. Entries without a match are stale and fail too.
func TestCountingRuleHasOneHome(t *testing.T) {
	got := map[string][]string{}
	forEachQuery(t, func(key, sql string) {
		for _, m := range countingRuleRe.FindAllString(sql, -1) {
			got[key] = append(got[key], strings.Join(strings.Fields(m), " "))
		}
	})
	for key, matches := range got {
		if countingRuleReaders[key] == "" {
			t.Errorf("%s checks itself whether an activity counts (%s): use the helpers in activity_counting.go, or add it to countingRuleReaders with a reason", key, strings.Join(matches, "; "))
		}
	}
	for key := range countingRuleReaders {
		if got[key] == nil {
			t.Errorf("%s no longer checks the counting columns: remove it from countingRuleReaders", key)
		}
	}
}

func TestCountingRuleRe(t *testing.T) {
	for sql, want := range map[string]bool{
		`SELECT id FROM activities a WHERE NOT a.exclude_from_stats`:                                            true,
		`SELECT id FROM activities WHERE user_id = $1 AND is_group_secondary = false`:                           true,
		`SELECT id FROM activities a WHERE COALESCE(a.exclude_from_heatmap, false) = false`:                     true,
		`SELECT count(*) FILTER (WHERE NOT COALESCE(a.is_group_secondary, false)) FROM activities a`:            true,
		`SELECT id FROM activities a WHERE a.exclude_from_stats IS NOT TRUE`:                                    true,
		`SELECT id FROM activities WHERE id NOT IN (SELECT source_id FROM activity_fusion_memberships)`:         true,
		`SELECT id FROM activities a WHERE NOT EXISTS (SELECT 1 FROM activity_fusion_memberships m WHERE true)`: true,
		`SELECT id FROM activities WHERE NOT %s.exclude_from_stats`:                                             true,
		`AND NOT COALESCE(%[1]s.is_group_secondary, false)`:                                                     true,
		`SELECT a.id FROM activities a LEFT JOIN activity_fusion_memberships m ON m.source_id = a.id`:           true,
		`SELECT id FROM activities EXCEPT SELECT source_id FROM activity_fusion_memberships`:                    true,
		`SELECT id FROM activities WHERE id <> ALL (SELECT source_id FROM activity_fusion_memberships)`:         true,
		`WHERE NOT EXISTS (SELECT COALESCE(m.source_id, a.id) FROM activity_fusion_memberships m)`:              true,
		`SELECT id, exclude_from_stats, is_group_secondary FROM activities a WHERE a.user_id = $1`:              false,
		`UPDATE activities SET exclude_from_stats = $2 WHERE id = $1`:                                           false,
		`SELECT merged_id FROM activity_fusion_memberships WHERE source_id = $1`:                                false,
	} {
		if got := countingRuleRe.MatchString(sql); got != want {
			t.Errorf("match = %v, want %v: %s", got, want, sql)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nvar q = `WHERE NOT ` + alias(1) + `.exclude_from_stats`", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := joinedStrings(file.Decls[0]); !slices.ContainsFunc(got, countingRuleRe.MatchString) {
		t.Errorf("a condition with an inserted alias is not found: %q", got)
	}
}
