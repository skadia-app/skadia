package database

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// segmentAccessWriters lists the functions that change who may see an
// existing segment or a copy of that decision. A plain
// INSERT is not covered: a new row has no copies that could disagree. Nor are
// table names joined at run time. Migrations and the data import, which stores
// every segment as private, are not scanned.
var segmentAccessWriters = map[string]string{
	"internal/database/segment_access.go:setSegmentAccessTx":                           "the write path itself",
	"internal/database/segment_access.go:hideSegmentsForZoneTx":                        "adds the mark to what setSegmentAccessTx wrote",
	"internal/database/gdpr_routes.go:deleteUserRoutePublicationsTx":                   "withdraws everything shared through the scopes of a deleted account, in the transaction that deletes it",
	"internal/database/route_profiles.go:CreateRouteProfileSnapshotTx":                 "row of a private route snapshot, not of a segment",
	"internal/database/route_publications.go:insertPublishedCourseProfileProjectionTx": "row of a course version created in the same transaction",
	"internal/database/segments_update.go:updateTx":                                    "dynamic SET list; its literal assign calls are scanned",
}

var (
	segmentAccessTables   = `(?:public\.)?(?:segments|segment_versions|route_course_profile_projection)\b`
	reSegmentAccessUpdate = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?` + segmentAccessTables + `(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)??\s+set\b`)
	reSegmentAccessUpsert = regexp.MustCompile(`(?is)\binsert\s+into\s+` + segmentAccessTables + `.*?\bdo\s+update\s+set\b`)
	segmentAccessColumns  = []string{"visibility", "access_scope_id", "eligibility_visibility", "zone_hidden_at"}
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

	publishTestSegment(t, db, checkpoints.ID, ownerID)
	assertSegmentVersionVisibility(t, db, checkpoints.ID, "public", 1)
}

func publishTestSegment(t *testing.T, db *DB, segmentID, ownerID string) {
	t.Helper()
	ok, _, _, err := db.PublishSegmentAndSeedRecalculationRun(t.Context(), segmentID, ownerID, false, uuid.NewString(), false, nil)
	if err != nil || !ok {
		t.Fatalf("PublishSegmentAndSeedRecalculationRun = %t, %v", ok, err)
	}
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

func TestUpdateSegmentAccessKeepsVersion(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	scope := createTargetObjectAccessScope(t, db, ownerID, insertObjectAccessTestUser(t, db))
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	line, err := db.CreateSegment(ctx, ownerID, objectAccessSegmentCreate("access update line", "public", nil))
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	checkpoints, err := db.CreateCheckpointCourse(ctx, ownerID, &model.CheckpointCourseCreate{
		Name: "access update checkpoints", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 8.000, 49.000, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 8.020, 49.020, 30),
		},
	})
	if err != nil {
		t.Fatalf("CreateCheckpointCourse: %v", err)
	}
	for _, segment := range []*model.Segment{line, checkpoints} {
		t.Run(string(segment.CourseKind), func(t *testing.T) {
			versionID := latestSegmentVersionID(t, db, segment.ID)
			group := activeTestLeaderboardEquivalenceGroup(t, db, segment.ID, versionID)
			update := func(change model.SegmentUpdate) *model.Segment {
				t.Helper()
				got, err := db.UpdateSegment(ctx, segment.ID, ownerID, false, &change)
				if err != nil || got == nil {
					t.Fatalf("update %+v: segment %v, error %v", change, got, err)
				}
				return got
			}
			if got := update(model.SegmentUpdate{Visibility: new("shared"), AccessScopeID: &scope.ID}); got.Visibility != "shared" || got.AccessScopeID == nil || *got.AccessScopeID != scope.ID {
				t.Fatalf("shared segment = %s/%v", got.Visibility, got.AccessScopeID)
			}
			assertSegmentVersionVisibility(t, db, segment.ID, "shared", 1)
			if got := update(model.SegmentUpdate{Visibility: new("private"), Name: new("renamed")}); got.Visibility != "private" || got.AccessScopeID != nil || got.Name != "renamed" {
				t.Fatalf("private segment = %s/%v %q", got.Visibility, got.AccessScopeID, got.Name)
			}
			assertSegmentVersionVisibility(t, db, segment.ID, "private", 1)
			if got := latestSegmentVersionID(t, db, segment.ID); got != versionID {
				t.Errorf("version = %s, want unchanged %s", got, versionID)
			}
			if got := activeTestLeaderboardEquivalenceGroup(t, db, segment.ID, versionID); got != group {
				t.Errorf("leaderboard group = %s, want unchanged %s", got, group)
			}
			if _, err := db.UpdateSegment(ctx, segment.ID, ownerID, false, &model.SegmentUpdate{Visibility: new("public")}); !errors.Is(err, ErrSegmentValidation) {
				t.Errorf("public through an update: error %v, want ErrSegmentValidation", err)
			}
		})
	}
}

func TestUpdateSegmentIgnoresUnchangedVersionedFields(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	input := objectAccessSegmentCreate("unchanged fields", "public", nil)
	input.AllowedPredicates = []sport.Predicate{{Sport: "cycling", SubType: new("mountain")}}
	segment, err := db.CreateSegment(ctx, ownerID, input)
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment.ID)
	})
	same := model.SegmentUpdate{
		Name:              new("only the name"),
		SegmentType:       &segment.SegmentType,
		SegmentTypeMeta:   new(json.RawMessage(`{}`)),
		Visibility:        new("public"),
		Bidirectional:     new(segment.Bidirectional),
		AllowedPredicates: json.RawMessage(`[{"sub_type":"mountain","sport":"cycling"}]`),
	}
	got, err := db.UpdateSegment(ctx, segment.ID, ownerID, false, &same)
	if err != nil || got == nil || got.Name != "only the name" {
		t.Fatalf("unchanged fields: segment %v, error %v", got, err)
	}
	for name, change := range map[string]model.SegmentUpdate{
		"type":      {SegmentType: new("trail")},
		"meta":      {SegmentTypeMeta: new(json.RawMessage(`{"surface":"gravel"}`))},
		"direction": {Bidirectional: new(!segment.Bidirectional)},
		"sports":    {AllowedPredicates: json.RawMessage(`[]`)},
	} {
		change.Name = new("not stored")
		if got, err := db.UpdateSegment(ctx, segment.ID, ownerID, false, &change); got != nil || !errors.Is(err, ErrSegmentValidation) {
			t.Errorf("%s without a new version: segment %v, error %v, want ErrSegmentValidation", name, got, err)
		}
	}
	if loaded, err := db.GetSegment(ctx, segment.ID, ownerID, false, false); err != nil || loaded.Name != "only the name" {
		t.Errorf("segment after rejected updates = %v, error %v", loaded, err)
	}
	assertSegmentVersionVisibility(t, db, segment.ID, "public", 1)
}

// A course and the publication behind it must be readable for the same
// accounts everywhere: segment page, segment list, collections and overlays.
func TestSegmentReadersAgree(t *testing.T) {
	db, ownerID := routeSubTypeTestDB(t)
	ctx := t.Context()
	granted := insertObjectAccessTestUser(t, db)
	governor := insertObjectAccessTestUser(t, db)
	stranger := insertObjectAccessTestUser(t, db)
	linkHash := "sha256:segment-readers-agree"
	scope, err := db.CreateObjectAccessScope(ctx, model.ObjectAccessScopeInput{
		OwnerUserID: ownerID, CreatedBy: ownerID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{
			{PrincipalKind: "user", PrincipalUserID: &granted},
			{PrincipalKind: "link_token", LinkTokenHash: &linkHash},
		},
	})
	if err != nil {
		t.Fatalf("CreateObjectAccessScope: %v", err)
	}
	publication := publishSearchTestCourse(t, db, ownerID, "readers agree", "readers-agree")
	courseID := publication.CourseSegmentID
	createTargetObjectGovernanceGrant(t, db, ownerID, governor, "course", courseID, []string{"edit_metadata"}, "metadata")
	collection := createTargetCollectionFixture(t, db, ownerID, "readers agree", "public", nil)
	addTargetCollectionMemberFixture(t, db, ownerID, collection.ID, "course", courseID, "member")
	addTargetCollectionMemberFixture(t, db, ownerID, collection.ID, "route_publication", publication.ID, "member")

	for _, tc := range []struct {
		visibility string
		scopeID    *string
		readers    []string
	}{
		{"public", nil, []string{"owner", "granted", "governor", "stranger", "link"}},
		{"shared", &scope.ID, []string{"owner", "granted", "governor", "link"}},
		{"private", nil, []string{"owner", "governor"}},
	} {
		if _, err := db.Pool.Exec(ctx, `UPDATE segments SET visibility = $2, access_scope_id = $3 WHERE id = $1`, courseID, tc.visibility, tc.scopeID); err != nil {
			t.Fatalf("set access: %v", err)
		}
		for _, viewer := range []struct {
			name, userID string
			linkHash     *string
		}{
			{"owner", ownerID, nil}, {"granted", granted, nil}, {"governor", governor, nil},
			{"stranger", stranger, nil}, {"link", stranger, &linkHash},
		} {
			want := slices.Contains(tc.readers, viewer.name)
			scopes, err := db.ResolveVisibleAccessScopes(ctx, viewer.userID, false, viewer.linkHash, nil)
			if err != nil {
				t.Fatalf("ResolveVisibleAccessScopes: %v", err)
			}
			check := func(reader string, got bool, err error) {
				t.Helper()
				if err != nil || got != want {
					t.Errorf("%s course, %s, %s: readable = %t, error %v, want %t", tc.visibility, viewer.name, reader, got, err, want)
				}
			}
			segment, err := db.GetSegmentWithOptions(ctx, courseID, viewer.userID, false, GetSegmentOptions{VisibleAccessScopeIDs: scopes})
			check("page", segment != nil, err)
			list, err := db.ListSegments(ctx, model.ListSegmentsParams{UserID: viewer.userID, Name: "readers agree", VisibleAccessScopeIDs: scopes, Limit: -1})
			if err != nil {
				t.Fatalf("ListSegments: %v", err)
			}
			check("list", objectAccessSegmentListContains(list.Segments, courseID), nil)
			for kind, id := range map[string]string{"course": courseID, "route_publication": publication.ID} {
				visible, err := db.CanViewTargetOverlaySubject(ctx, viewer.userID, false, kind, id, scopes)
				check(kind+" overlay", visible, err)
			}
			detail, err := db.GetTargetCollection(ctx, viewer.userID, collection.ID, scopes, true)
			if err != nil {
				t.Fatalf("GetTargetCollection: %v", err)
			}
			members := targetCollectionMemberIDs(detail.Members)
			check("course member", slices.Contains(members, courseID), nil)
			check("publication member", slices.Contains(members, publication.ID), nil)
		}
	}
}

func TestRollbackKeepsSegmentAccess(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	for _, tc := range []struct{ stored, current string }{{"public", "private"}, {"private", "public"}} {
		t.Run(tc.stored+" revision", func(t *testing.T) {
			segment, err := db.CreateSegment(ctx, ownerID, objectAccessSegmentCreate("rollback "+tc.stored, tc.stored, nil))
			if err != nil {
				t.Fatalf("CreateSegment: %v", err)
			}
			from := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
			revision, err := db.UpdateSegmentVersionValidity(ctx, segment.ID, latestSegmentVersionID(t, db, segment.ID), ownerID, false, model.SegmentVersionValidityUpdate{
				OperationID: "rollback-access-" + tc.stored, ValidFromAt: &from, Recalculate: true,
			})
			if err != nil {
				t.Fatalf("UpdateSegmentVersionValidity: %v", err)
			}
			for _, sql := range []string{
				`UPDATE segments SET visibility = $2 WHERE id = $1`,
				`UPDATE segment_versions SET eligibility_visibility = $2 WHERE segment_id = $1`,
			} {
				if _, err := db.Pool.Exec(ctx, sql, segment.ID, tc.current); err != nil {
					t.Fatalf("change access: %v", err)
				}
			}
			if _, err := db.RollbackSegmentVersionRevision(ctx, segment.ID, revision.ID, ownerID, false, "undo", false); err != nil {
				t.Fatalf("RollbackSegmentVersionRevision: %v", err)
			}
			assertSegmentVersionVisibility(t, db, segment.ID, tc.current, 1)
		})
	}
}

// A stored revision can be older than the rules for lap courses.
func TestRollbackKeepsLapCourseRules(t *testing.T) {
	db, ownerID := segmentPRTestDB(t)
	ctx := t.Context()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	lap := objectAccessSegmentCreate("rollback lap", "private", nil)
	lap.SegmentType = SegmentTypeLap
	lap.GeoJSONTrack = `{"type":"LineString","coordinates":[[7,47],[7.002,47],[7.002,47.002],[7,47]]}`
	segment, err := db.CreateSegment(ctx, ownerID, lap)
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	from := time.Date(2025, 7, 1, 0, 0, 0, 0, time.UTC)
	revision, err := db.UpdateSegmentVersionValidity(ctx, segment.ID, latestSegmentVersionID(t, db, segment.ID), ownerID, false, model.SegmentVersionValidityUpdate{
		OperationID: "rollback-lap", ValidFromAt: &from, Recalculate: true,
	})
	if err != nil {
		t.Fatalf("UpdateSegmentVersionValidity: %v", err)
	}
	storeSnapshot := func(segmentType string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `
			UPDATE segment_version_revisions
			SET before_snapshot = jsonb_set(jsonb_set(before_snapshot, '{segment}', before_snapshot->'segment' || jsonb_build_object(
				'segment_type', $2::text, 'bidirectional', true, 'segment_type_meta', '{"surface":"Asphalt","finish_lat":1.5}'::jsonb)),
				'{versions,0,eligibility_bidirectional}', 'true')
			WHERE id = $1`, revision.ID, segmentType); err != nil {
			t.Fatal(err)
		}
	}
	storeSnapshot("standard")
	if _, err := db.RollbackSegmentVersionRevision(ctx, segment.ID, revision.ID, ownerID, false, "undo", false); !errors.Is(err, ErrSegmentTypeChangeUnsupported) {
		t.Fatalf("rollback to another type: error = %v, want ErrSegmentTypeChangeUnsupported", err)
	}
	storeSnapshot(SegmentTypeLap)
	if _, err := db.RollbackSegmentVersionRevision(ctx, segment.ID, revision.ID, ownerID, false, "undo", false); err != nil {
		t.Fatalf("RollbackSegmentVersionRevision: %v", err)
	}
	var bidirectional bool
	var meta string
	if err := db.Pool.QueryRow(ctx, `SELECT bidirectional, segment_type_meta::text FROM segments WHERE id = $1`, segment.ID).Scan(&bidirectional, &meta); err != nil {
		t.Fatal(err)
	}
	if bidirectional || meta != `{"surface": "Asphalt"}` {
		t.Errorf("restored: bidirectional = %v, meta = %s", bidirectional, meta)
	}
	var versions int
	if err := db.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM segment_versions WHERE segment_id = $1 AND eligibility_bidirectional`, segment.ID).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 0 {
		t.Errorf("%d restored versions are bidirectional", versions)
	}
}

func TestCollectionCountsFollowSegmentAccess(t *testing.T) {
	db, ownerID := routeSubTypeTestDB(t)
	ctx := t.Context()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE created_by = $1`, ownerID)
	})
	scope := createTargetObjectAccessScope(t, db, ownerID, insertObjectAccessTestUser(t, db))
	line, err := db.CreateSegment(ctx, ownerID, objectAccessSegmentCreate("collection line", "private", nil))
	if err != nil {
		t.Fatalf("CreateSegment: %v", err)
	}
	publication := publishSearchTestCourse(t, db, ownerID, "collection course", "collection-counts")
	collection := createTargetCollectionFixture(t, db, ownerID, "counts", "public", nil)
	addTargetCollectionMemberFixture(t, db, ownerID, collection.ID, "course", line.ID, "trail")
	addTargetCollectionMemberFixture(t, db, ownerID, collection.ID, "route_publication", publication.ID, "variant")

	assertPublic := func(step string, want int) {
		t.Helper()
		summaries, err := db.ListTargetCollections(ctx, model.ListTargetCollectionsParams{UserID: ownerID, Limit: 20})
		if err != nil {
			t.Fatalf("ListTargetCollections: %v", err)
		}
		if got := findTargetCollectionSummary(t, summaries, collection.ID).PublicMemberCount; got != want {
			t.Errorf("%s: public members = %d, want %d", step, got, want)
		}
		detail, err := db.GetTargetCollection(ctx, "", collection.ID, nil, true)
		if err != nil {
			t.Fatalf("GetTargetCollection: %v", err)
		}
		if len(detail.Members) != want {
			t.Errorf("%s: listed members = %d, want %d", step, len(detail.Members), want)
		}
	}
	setAccess := func(segmentID, visibility string) {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if err := setSegmentAccessTx(ctx, tx, []string{segmentID}, visibility, nil); err != nil {
			t.Fatalf("setSegmentAccessTx: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	}

	assertPublic("private segments", 0)
	publishTestSegment(t, db, line.ID, ownerID)
	assertPublic("course published", 1)
	setAccess(publication.CourseSegmentID, "public")
	assertPublic("route publication published", 2)
	if _, err := db.UpdateSegment(ctx, line.ID, ownerID, false, &model.SegmentUpdate{Visibility: new("shared"), AccessScopeID: &scope.ID}); err != nil {
		t.Fatalf("UpdateSegment: %v", err)
	}
	assertPublic("course shared", 1)
	setAccess(publication.CourseSegmentID, "private")
	assertPublic("route publication withdrawn", 0)

	setAccess(line.ID, "public")
	assertPublic("course public again", 1)
	if err := db.DeleteSegment(ctx, ownerID, line.ID, false); err != nil {
		t.Fatalf("DeleteSegment: %v", err)
	}
	assertPublic("course deleted", 0)
}
