package database

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// segmentAccessWriters lists the functions that change who may see an
// existing segment or a copy of that decision. A plain
// INSERT is not covered: a new row has no copies that could disagree. Nor are
// table names joined at run time. Migrations and the data import, which stores
// every segment as private, are not scanned.
var segmentAccessWriters = map[string]string{
	"internal/database/segment_access.go:setSegmentAccessTx":                           "the write path itself",
	"internal/database/gdpr_routes.go:deleteUserRoutePublicationsTx":                   "withdraws everything shared through the scopes of a deleted account, in the transaction that deletes it",
	"internal/database/route_profiles.go:CreateRouteProfileSnapshotTx":                 "row of a private route snapshot, not of a segment",
	"internal/database/route_publications.go:insertPublishedCourseProfileProjectionTx": "row of a course version created in the same transaction",
	"internal/database/segments_update.go:updateTx":                                    "dynamic SET list; its literal assign calls are scanned",
	"internal/database/segment_versioning.go:restoreSegmentSnapshotTx":                 "restores the stored state of a segment and its versions",
}

var (
	segmentAccessTables   = `(?:public\.)?(?:segments|segment_versions|route_course_profile_projection)\b`
	reSegmentAccessUpdate = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?` + segmentAccessTables + `(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)??\s+set\b`)
	reSegmentAccessUpsert = regexp.MustCompile(`(?is)\binsert\s+into\s+` + segmentAccessTables + `.*?\bdo\s+update\s+set\b`)
	segmentAccessColumns  = []string{"visibility", "access_scope_id", "eligibility_visibility"}
)

// writesSegmentAccess reports whether an SQL literal assigns one of the access
// columns or builds its SET list at run time.
func writesSegmentAccess(sql string) bool {
	sql = strings.ReplaceAll(sql, `"`, "")
	for _, re := range []*regexp.Regexp{reSegmentAccessUpdate, reSegmentAccessUpsert} {
		for _, m := range re.FindAllStringIndex(sql, -1) {
			if setsSegmentAccess(sql[m[1]:]) {
				return true
			}
		}
	}
	return false
}

// setsSegmentAccess checks the text after SET.
func setsSegmentAccess(set string) bool {
	if strings.TrimSpace(set) == "" {
		return true
	}
	for _, item := range splitSetItems(set) {
		if target := reAssignTuple.FindStringSubmatch(item); target != nil {
			if len(columnsIn(strings.Split(target[1], ","), segmentAccessColumns)) > 0 {
				return true
			}
		} else if target := reAssignTarget.FindStringSubmatch(item); target != nil {
			if len(columnsIn(target[1:2], segmentAccessColumns)) > 0 {
				return true
			}
		} else if reFormatVerb.MatchString(item) {
			return true
		}
	}
	return false
}

func TestSegmentAccessWriters(t *testing.T) {
	for sql, want := range map[string]bool{
		`UPDATE segments SET visibility = 'public' WHERE id = $1`:                 true,
		`UPDATE segments s SET name = $2, access_scope_id = NULL WHERE s.id = $1`: true,
		`UPDATE segment_versions SET eligibility_visibility = $2`:                 true,
		`UPDATE segments SET (name, visibility) = ($2, $3)`:                       true,
		`UPDATE segments SET `:                               true,
		`UPDATE segments SET %s WHERE id = $1`:               true,
		`UPDATE public.segments SET visibility = 'public'`:   true,
		`UPDATE ONLY "segments" SET "visibility" = 'public'`: true,
		`WITH a AS (UPDATE segments SET name = $2 RETURNING id) UPDATE segment_versions SET eligibility_visibility = $3 FROM a`: true,
		`INSERT INTO segments (id, visibility) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET visibility = EXCLUDED.visibility`: true,
		`INSERT INTO segments (id, visibility) VALUES ($1, $2)`:                                                                 false,
		`UPDATE segments SET name = $2 WHERE visibility = 'public'`:                                                             false,
		`UPDATE target_places SET visibility = 'private'`:                                                                       false,
		`SELECT id FROM segments WHERE visibility = 'shared' ORDER BY id FOR UPDATE`:                                            false,
	} {
		if got := writesSegmentAccess(sql); got != want {
			t.Errorf("writesSegmentAccess(%q) = %t, want %t", sql, got, want)
		}
	}

	root := filepath.Join("..", "..")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn := ""
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			where := filepath.ToSlash(rel) + ":" + fn
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if sql, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil && writesSegmentAccess(sql) {
						found[where] = true
					}
				case *ast.CallExpr:
					// changes.assign("column", value) in segments_update.go
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "assign" || len(n.Args) == 0 {
						return true
					}
					if lit, ok := n.Args[0].(*ast.BasicLit); ok && len(columnsIn([]string{strings.Trim(lit.Value, `"`)}, segmentAccessColumns)) > 0 {
						found[where] = true
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan sources: %v", err)
	}
	for where := range found {
		if segmentAccessWriters[where] == "" {
			t.Errorf("%s changes segment access; use setSegmentAccessTx", where)
		}
	}
	for where := range segmentAccessWriters {
		if !found[where] {
			t.Errorf("segmentAccessWriters names %s, which writes nothing; remove it", where)
		}
	}
}

func TestSegmentAccessReachesEveryVersion(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := context.Background()
	viewerID := insertObjectAccessTestUser(t, db)
	scope, err := db.CreateObjectAccessScope(ctx, model.ObjectAccessScopeInput{
		OwnerUserID: ownerID, CreatedBy: ownerID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{{PrincipalKind: "user", PrincipalUserID: &viewerID}},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	line, err := db.CreateSegment(ctx, ownerID, objectAccessSegmentCreate("access line", "shared", &scope.ID))
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	if err := db.createNewSegmentVersion(ctx, line.ID); err != nil {
		t.Fatalf("createNewSegmentVersion: %v", err)
	}
	checkpoints, err := db.CreateCheckpointCourse(ctx, ownerID, &model.CheckpointCourseCreate{
		Name: "access checkpoints", SportGroup: "bike", Visibility: "shared", AccessScopeID: &scope.ID,
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 8.000, 49.000, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 8.020, 49.020, 30),
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	assertSegmentVersionVisibility(t, db, line.ID, "shared", 2)
	assertSegmentVersionVisibility(t, db, checkpoints.ID, "shared", 1)

	if err := db.RevokeObjectAccessGrants(ctx, scope.ID, ownerID, []string{scope.Grants[0].ID}); err != nil {
		t.Fatalf("RevokeObjectAccessGrants: %v", err)
	}
	assertSegmentVersionVisibility(t, db, line.ID, "private", 2)
	assertSegmentVersionVisibility(t, db, checkpoints.ID, "private", 1)

	if ok, err := db.PublishSegment(ctx, checkpoints.ID, ownerID, false); err != nil || !ok {
		t.Fatalf("PublishSegment = %t, %v", ok, err)
	}
	assertSegmentVersionVisibility(t, db, checkpoints.ID, "public", 1)
}

// assertSegmentVersionVisibility checks a segment and the copies in all of
// its versions.
func assertSegmentVersionVisibility(t *testing.T, db *DB, segmentID, want string, versions int) {
	t.Helper()
	var visibility string
	var total, matching int
	if err := db.Pool.QueryRow(context.Background(), `
		SELECT s.visibility, COUNT(*), COUNT(*) FILTER (WHERE sv.eligibility_visibility = $2)
		FROM segments s
		JOIN segment_versions sv ON sv.segment_id = s.id
		WHERE s.id = $1
		GROUP BY s.id
	`, segmentID, want).Scan(&visibility, &total, &matching); err != nil {
		t.Fatalf("load segment access: %v", err)
	}
	if visibility != want || total != versions || matching != versions {
		t.Fatalf("segment is %s with %d of %d versions %s, want %s in all %d", visibility, matching, total, want, want, versions)
	}
}
