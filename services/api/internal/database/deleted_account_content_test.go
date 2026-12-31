package database

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// contentViewer looks at the content of an account.
type contentViewer struct {
	name, userID string
	linkHash     *string
	admin        bool
}

// sharedContentFixture has an account that shares content with a user, with
// the holder of a link and, through a governance role, with a maintainer.
type sharedContentFixture struct {
	*effortCountingFixture
	goneID, strangerID                 string
	scopeID                            string
	owner, stranger, maintainer, admin contentViewer
	viewers                            []contentViewer
}

func newSharedContentFixture(t *testing.T) *sharedContentFixture {
	t.Helper()
	f := &sharedContentFixture{effortCountingFixture: newEffortCountingFixture(t)}
	f.goneID, f.strangerID = f.user(), f.user()
	granted, grantedAdmin, linkHash := f.user(), f.user(), "sha256:test-link-"+f.goneID
	t.Cleanup(func() {
		f.exec(`DELETE FROM route_course_publications WHERE actor_user_id = $1`, f.goneID)
		f.exec(`DELETE FROM segments WHERE created_by = $1`, f.goneID)
	})
	scope, err := f.db.CreateObjectAccessScope(t.Context(), model.ObjectAccessScopeInput{
		OwnerUserID: f.goneID, CreatedBy: f.goneID, ScopeKind: "manual",
		Grants: []model.ObjectAccessGrantInput{
			{PrincipalKind: "user", PrincipalUserID: &granted},
			{PrincipalKind: "user", PrincipalUserID: &grantedAdmin},
			{PrincipalKind: "link_token", LinkTokenHash: &linkHash},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.scopeID = scope.ID
	f.owner = contentViewer{name: "owner", userID: f.goneID}
	f.stranger = contentViewer{name: "stranger", userID: f.strangerID}
	f.maintainer = contentViewer{name: "maintainer", userID: f.user()}
	f.admin = contentViewer{name: "admin", userID: f.user(), admin: true}
	f.viewers = []contentViewer{
		f.owner, f.stranger, f.maintainer, f.admin,
		{name: "anonymous"},
		{name: "granted", userID: granted},
		{name: "granted admin", userID: grantedAdmin, admin: true},
		{name: "link", linkHash: &linkHash},
	}
	return f
}

func (f *sharedContentFixture) scopes(v contentViewer) []string {
	f.t.Helper()
	scopes, err := f.db.ResolveVisibleAccessScopes(f.t.Context(), v.userID, v.admin, v.linkHash, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return scopes
}

// drawnCourse adds a segment of the account.
func (f *sharedContentFixture) drawnCourse(visibility string, scopeID *string) string {
	f.t.Helper()
	segment, err := f.db.CreateSegment(f.t.Context(), f.goneID, objectAccessSegmentCreate("Test course "+uuid.NewString(), visibility, scopeID))
	if err != nil {
		f.t.Fatal(err)
	}
	return segment.ID
}

// whileDeleted runs check before the account is deleted, while it is, and after
// it was restored.
func (f *sharedContentFixture) whileDeleted(check func(when string, deleted bool)) {
	f.t.Helper()
	check("before", false)
	f.deleteAccount(f.goneID)
	check("deleted", true)
	f.restoreAccount(f.goneID)
	check("restored", false)
}

// contentReader is one way to look at an object.
type contentReader struct {
	name string
	// knowsAdmins: administrators see everything here. Elsewhere they see what
	// they would as another account, but also of deleted accounts.
	knowsAdmins bool
	// ignoresRoles: a governance role does not show the object here.
	ignoresRoles bool
	sees         func(v contentViewer, scopes []string) (bool, error)
}

// wantSeen checks that each viewer sees the object as its visibility says. While
// the account is deleted, its owner and administrators see no less and no more
// than before, and everybody else nothing.
func (f *sharedContentFixture) wantSeen(object, visibility string, readers []contentReader) {
	f.t.Helper()
	f.whileDeleted(func(when string, deleted bool) {
		for _, v := range f.viewers {
			scopes := f.scopes(v)
			for _, reader := range readers {
				want := v.name == "owner"
				switch {
				case v.admin && reader.knowsAdmins:
					want = true
				case deleted && !v.admin || want:
				case visibility == "public":
					want = true
				case v.name == "maintainer":
					want = !reader.ignoresRoles
				case visibility == "shared":
					want = v.name == "granted" || v.name == "granted admin" || v.name == "link"
				}
				got, err := reader.sees(v, scopes)
				if err != nil || got != want {
					f.t.Errorf("%s %s, %s, %s, %s: seen %t (error %v), want %t", visibility, object, when, v.name, reader.name, got, err, want)
				}
			}
		}
	})
}

// found turns the error for an object that is not there into false.
func found(err error) (bool, error) {
	if errors.Is(err, ErrTargetNotFound) || errors.Is(err, ErrSegmentNotFound) {
		return false, nil
	}
	return err == nil, err
}

// member is a reader of the account's public collection with the object.
func (f *sharedContentFixture) member(kind, id string) contentReader {
	f.t.Helper()
	collection := createTargetCollectionFixture(f.t, f.db, f.ownerID, "Test collection", "public", nil)
	// The curator may not see the object, so the row is written directly.
	f.exec(`INSERT INTO target_collection_members (collection_id, member_kind, member_id, binding_mode, membership_visibility, origin_key, role, added_by)
		VALUES ($1, $2, $3, 'live_current', 'inherit_collection', 'manual', 'member', $4)`, collection.ID, kind, id, f.ownerID)
	return contentReader{name: "collection of somebody else", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
		detail, err := f.db.GetTargetCollectionWithAccess(f.t.Context(), v.userID, collection.ID, scopes, v.admin, true)
		if err != nil {
			return false, err
		}
		return slices.Contains(targetCollectionMemberIDs(detail.Members), id), nil
	}}
}

func (f *sharedContentFixture) overlay(kind, id string) contentReader {
	return contentReader{name: "reports and comments", sees: func(v contentViewer, scopes []string) (bool, error) {
		return f.db.CanViewTargetOverlaySubject(f.t.Context(), v.userID, v.admin, kind, id, scopes)
	}}
}

// scopeOf returns the scope that goes with the visibility.
func (f *sharedContentFixture) scopeOf(visibility string) *string {
	if visibility == "shared" {
		return &f.scopeID
	}
	return nil
}

func TestSegmentsOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	for _, visibility := range []string{"public", "shared", "private"} {
		id := f.drawnCourse(visibility, f.scopeOf(visibility))
		createTargetObjectGovernanceGrant(t, f.db, f.goneID, f.maintainer.userID, "course", id, []string{"edit_metadata"}, "metadata")
		list := func(name, filter string) contentReader {
			return contentReader{name: name, knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				list, err := f.db.ListSegments(ctx, model.ListSegmentsParams{UserID: v.userID, IsAdmin: v.admin, VisibleAccessScopeIDs: scopes, VisibilityFilter: filter, Limit: -1})
				if err != nil {
					return false, err
				}
				return objectAccessSegmentListContains(list.Segments, id), nil
			}}
		}
		f.wantSeen("segment", visibility, []contentReader{
			{name: "page", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				segment, err := f.db.GetSegmentWithOptions(ctx, id, v.userID, v.admin, GetSegmentOptions{VisibleAccessScopeIDs: scopes})
				if errors.Is(err, ErrSegmentNotFound) {
					err = nil
				}
				return segment != nil, err
			}},
			{name: "export", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				segments, err := f.db.GetSegmentsForExportWithAccess(ctx, []string{id}, v.userID, v.admin, scopes)
				return len(segments) == 1, err
			}},
			list("list", ""), list("list with filter", visibility),
			f.overlay("course", id), f.member("course", id),
		})
	}
}

func TestPublishedRoutesOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	for _, visibility := range []string{"public", "shared", "private"} {
		publication := publishSearchTestCourse(t, f.db, f.goneID, "Test route", "deleted-"+visibility)
		tx, err := f.db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(setSegmentAccessTx(ctx, tx, []string{publication.CourseSegmentID}, visibility, f.scopeOf(visibility)), tx.Commit(ctx)); err != nil {
			t.Fatal(err)
		}
		createTargetObjectGovernanceGrant(t, f.db, f.goneID, f.maintainer.userID, "course", publication.CourseSegmentID, []string{"edit_metadata"}, "metadata")
		list := func(mode string) contentReader {
			return contentReader{name: "list " + mode, ignoresRoles: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				courses, err := f.db.ListPublishedRouteCourses(ctx, v.userID, 1000, 0, PublishedCourseFilters{VisibilityMode: mode, VisibleAccessScopeIDs: scopes, SeesDeleted: v.admin})
				return slices.ContainsFunc(courses, func(c model.PublishedRouteCourse) bool { return c.PublicationID == publication.ID }), err
			}}
		}
		readers := []contentReader{list("visible_to_me"), f.overlay("route_publication", publication.ID), f.member("route_publication", publication.ID)}
		if mode := map[string]string{"public": "public_only", "shared": "shared_visible_to_me"}[visibility]; mode != "" {
			readers = append(readers, list(mode))
		}
		f.wantSeen("route", visibility, readers)
	}
}

func TestPlacesAndCollectionsOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	for _, visibility := range []string{"public", "shared", "private"} {
		params := func(v contentViewer, scopes []string, mode string) model.ListTargetObjectsParams {
			return model.ListTargetObjectsParams{UserID: v.userID, IsAdmin: v.admin, VisibilityMode: mode, VisibleAccessScopeIDs: scopes, Limit: 1000}
		}
		place := createTargetPlaceFixture(t, f.db, f.goneID, "Test place", visibility, f.scopeOf(visibility), `[10,1]`).ID
		region := createTargetRegionFixture(t, f.db, f.goneID, "Test region", visibility, f.scopeOf(visibility), `[[[10,1],[10.1,1],[10.1,1.1],[10,1]]]`).ID
		collection := createTargetCollectionFixture(t, f.db, f.goneID, "Test tour", visibility, f.scopeOf(visibility)).ID
		for kind, id := range map[string]string{"place": place, "region": region, "collection": collection} {
			createTargetObjectGovernanceGrant(t, f.db, f.goneID, f.maintainer.userID, kind, id, []string{"edit_metadata"}, "metadata")
		}
		for _, mode := range []string{"", visibility} {
			f.wantSeen("place", visibility, []contentReader{{name: "list " + mode, knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				places, err := f.db.ListTargetPlaces(ctx, params(v, scopes, mode))
				return slices.ContainsFunc(places, func(p model.TargetPlace) bool { return p.ID == place }), err
			}}})
			f.wantSeen("region", visibility, []contentReader{{name: "list " + mode, knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				regions, err := f.db.ListTargetRegions(ctx, params(v, scopes, mode))
				return slices.ContainsFunc(regions, func(r model.TargetRegion) bool { return r.ID == region }), err
			}}})
			f.wantSeen("collection", visibility, []contentReader{{name: "list " + mode, knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				collections, err := f.db.ListTargetCollections(ctx, model.ListTargetCollectionsParams{UserID: v.userID, IsAdmin: v.admin, VisibilityMode: mode, VisibleAccessScopeIDs: scopes, Limit: 1000})
				return slices.ContainsFunc(collections, func(c model.TargetCollectionSummary) bool { return c.ID == collection }), err
			}}})
		}
		f.wantSeen("place", visibility, []contentReader{{name: "page", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
			_, err := f.db.GetTargetPlaceWithAccess(ctx, v.userID, place, scopes, v.admin)
			return found(err)
		}}, f.overlay("place", place), f.member("place", place)})
		f.wantSeen("region", visibility, []contentReader{{name: "page", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
			_, err := f.db.GetTargetRegionWithAccess(ctx, v.userID, region, scopes, v.admin)
			return found(err)
		}}, f.overlay("region", region), f.member("region", region)})
		f.wantSeen("collection", visibility, []contentReader{{name: "page", knowsAdmins: true, sees: func(v contentViewer, scopes []string) (bool, error) {
			_, err := f.db.GetTargetCollectionWithAccess(ctx, v.userID, collection, scopes, v.admin, true)
			return found(err)
		}}, f.overlay("collection", collection), f.member("collection", collection)})
	}
}

// An imported lift belongs to whoever imported it first only technically.
func TestImportedLiftOfDeletedAccountStays(t *testing.T) {
	f := newSharedContentFixture(t)
	imported, drawn := f.drawnCourse("public", nil), f.drawnCourse("public", nil)
	f.exec(`UPDATE segments SET segment_type = 'lift', osm_lift_id = -$2::bigint WHERE id = $1`, imported, time.Now().UnixNano())
	f.exec(`UPDATE segments SET segment_type = 'lift' WHERE id = $1`, drawn)
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "public", nil)
	for _, id := range []string{imported, drawn} {
		addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, "course", id, "member")
	}
	f.whileDeleted(func(when string, deleted bool) {
		for _, v := range []contentViewer{f.stranger, {name: "anonymous"}} {
			for id, want := range map[string]bool{imported: true, drawn: !deleted} {
				segment, err := f.db.GetSegment(t.Context(), id, v.userID, false, false)
				if err != nil && !errors.Is(err, ErrSegmentNotFound) || (segment != nil) != want {
					t.Errorf("%s, %s: lift %v, error %v; want it seen %t", when, v.name, segment, err, want)
				}
				detail, err := f.db.GetTargetCollection(t.Context(), v.userID, collection.ID, nil, true)
				if err != nil || slices.Contains(targetCollectionMemberIDs(detail.Members), id) != want {
					t.Errorf("%s, %s: members %+v, error %v; want lift %s among them %t", when, v.name, detail, err, id, want)
				}
			}
		}
	})
}

// A collection of somebody else stays as it is. It only stops showing and
// counting what belongs to the deleted account.
func TestCollectionWithMembersOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "public", nil)
	own := createTargetPlaceFixture(t, f.db, f.strangerID, "Own place", "public", nil, `[10,1]`).ID
	addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, "place", own, "member")
	addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, "course", f.drawnCourse("public", nil), "member")
	addTargetCollectionMemberFixture(t, f.db, f.strangerID, collection.ID, "place",
		createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[11,1]`).ID, "member")
	var stored string
	rows := func() (s string) {
		t.Helper()
		if err := f.db.Pool.QueryRow(ctx, `SELECT string_agg(m::text, ' ' ORDER BY id) FROM target_collection_members m WHERE collection_id = $1`, collection.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	stored = rows()
	f.whileDeleted(func(when string, deleted bool) {
		want := 3
		if deleted {
			want = 1
		}
		for _, v := range []contentViewer{f.stranger, {name: "anonymous"}} {
			detail, err := f.db.GetTargetCollection(ctx, v.userID, collection.ID, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(detail.Members) != want || detail.HiddenMemberCount != 0 {
				t.Errorf("%s, %s: %d members, %d of them hidden; want %d and none", when, v.name, len(detail.Members), detail.HiddenMemberCount, want)
			}
			list, err := f.db.ListTargetCollections(ctx, model.ListTargetCollectionsParams{UserID: v.userID, Limit: 1000})
			if err != nil {
				t.Fatal(err)
			}
			if got := findTargetCollectionSummary(t, list, collection.ID).PublicMemberCount; got != want {
				t.Errorf("%s, %s: %d public members, want %d", when, v.name, got, want)
			}
		}
		if got := rows(); got != stored {
			t.Errorf("%s: the members changed from %s to %s", when, stored, got)
		}
	})
}

// Nobody can write to what is no longer shown, as if it did not exist.
func TestWritingToContentOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	place := createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[10,1]`).ID
	for _, permissions := range []string{"metadata", "reports"} {
		createTargetObjectGovernanceGrant(t, f.db, f.goneID, f.maintainer.userID, "place", place,
			map[string][]string{"metadata": {"edit_metadata"}, "reports": {"manage_reports"}}[permissions], permissions)
	}
	own := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "private", nil)
	name := "New name"
	writes := map[string]func() error{
		"comment": func() error {
			_, err := f.db.CreateTargetUserContent(ctx, f.strangerID, model.CreateTargetUserContentInput{
				SubjectKind: "place", SubjectID: place, ContentKind: "comment", Payload: []byte(`{"text":"Test"}`), Visibility: "public"})
			return err
		},
		"report": func() error {
			_, err := f.db.CreateTargetReport(ctx, f.strangerID, model.CreateTargetReportInput{
				SubjectKind: "place", SubjectID: place, ReportType: "condition", Visibility: "public", AttributionMode: "named", Description: "Test"})
			return err
		},
		"add to own collection": func() error {
			_, err := f.db.AddTargetCollectionMember(ctx, f.strangerID, own.ID, model.TargetCollectionMemberCreate{MemberKind: "place", MemberID: &place, OriginKey: "manual"})
			return err
		},
		"edit with a governance role": func() error {
			_, err := f.db.UpdateTargetPlace(ctx, f.maintainer.userID, place, model.TargetPlaceUpdate{Name: &name})
			return err
		},
	}
	f.whileDeleted(func(when string, deleted bool) {
		for what, write := range writes {
			err := write()
			if deleted && !errors.Is(err, ErrTargetNotFound) || !deleted && err != nil {
				t.Errorf("%s: %s: error %v, want not found %t", when, what, err, deleted)
			}
		}
		manages, err := f.db.CanManageTargetReports(ctx, f.maintainer.userID, "place", place, "")
		if err != nil || manages == deleted {
			t.Errorf("%s: maintainer manages reports %t, error %v", when, manages, err)
		}
		f.exec(`DELETE FROM target_user_content WHERE subject_id = $1`, place)
		f.exec(`DELETE FROM target_collection_members WHERE collection_id = $1`, own.ID)
	})
}

// What the account wrote about objects of others disappears with it.
func TestReportsAndCommentsOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	place := createTargetPlaceFixture(t, f.db, f.ownerID, "Test place", "public", nil, `[10,1]`).ID
	for _, visibility := range []string{"public", "shared"} {
		report, err := f.db.CreateTargetReport(ctx, f.goneID, model.CreateTargetReportInput{
			SubjectKind: "place", SubjectID: place, ReportType: "condition", Visibility: visibility, AccessScopeID: f.scopeOf(visibility),
			AttributionMode: "named", Description: "Test", ObservedAt: effortTestStart})
		if err != nil {
			t.Fatal(err)
		}
		comment, err := f.db.CreateTargetUserContent(ctx, f.goneID, model.CreateTargetUserContentInput{
			SubjectKind: "place", SubjectID: place, ContentKind: "comment", Payload: []byte(`{"text":"Test"}`), Visibility: visibility, AccessScopeID: f.scopeOf(visibility)})
		if err != nil {
			t.Fatal(err)
		}
		f.wantSeen("text", visibility, []contentReader{
			{name: "reports", knowsAdmins: true, ignoresRoles: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				reports, err := f.db.ListTargetReports(ctx, model.ListTargetReportsParams{SubjectKind: "place", SubjectID: place, UserID: v.userID, Admin: v.admin, VisibleAccessScopeIDs: scopes, Limit: 100})
				return slices.ContainsFunc(reports, func(r model.TargetReport) bool { return r.ID == report.ID }), err
			}},
			{name: "comments", knowsAdmins: true, ignoresRoles: true, sees: func(v contentViewer, scopes []string) (bool, error) {
				comments, err := f.db.ListTargetUserContent(ctx, model.ListTargetUserContentParams{SubjectKind: "place", SubjectID: place, UserID: v.userID, Admin: v.admin, VisibleAccessScopeIDs: scopes, Limit: 100})
				return slices.ContainsFunc(comments, func(c model.TargetUserContent) bool { return c.ID == comment.ID }), err
			}},
		})
		f.whileDeleted(func(when string, deleted bool) {
			for _, v := range []contentViewer{f.stranger, {name: "anonymous"}, f.owner, f.admin} {
				_, err := f.db.GetTargetReport(ctx, v.userID, v.admin, report.ID, f.scopes(v))
				got, err := found(err)
				if want := visibility == "public" && (!deleted || v.admin || v.name == "owner"); err != nil || got != want {
					t.Errorf("%s %s, %s: report seen %t (error %v), want %t", visibility, when, v.name, got, err, want)
				}
			}
			for _, v := range []contentViewer{{name: "owner of the place", userID: f.ownerID}, f.admin, f.owner} {
				_, err := f.db.GetTargetReportForManagement(ctx, v.userID, v.admin, report.ID)
				got, err := found(err)
				if want := !deleted || v.admin || v.name == "owner"; err != nil || got != want {
					t.Errorf("%s %s, %s: report to manage found %t (error %v), want %t", visibility, when, v.name, got, err, want)
				}
			}
		})
	}
}

// The scopes of a deleted account grant nothing, also for objects of others,
// except to administrators.
func TestAccessScopesOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	f.whileDeleted(func(when string, deleted bool) {
		for _, v := range f.viewers {
			want := v.name == "granted admin" || !deleted && (v.name == "granted" || v.name == "link")
			if got := slices.Contains(f.scopes(v), f.scopeID); got != want {
				t.Errorf("%s, %s: scope granted %t, want %t", when, v.name, got, want)
			}
			if v.userID == "" {
				continue
			}
			var got bool
			if err := f.db.Pool.QueryRow(t.Context(), `SELECT `+accesssql.ViewGrantSQL("$1::uuid", "$2::uuid", "$3::boolean"), f.scopeID, v.userID, v.admin).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := want && v.linkHash == nil; got != want {
				t.Errorf("%s, %s: grant holds %t, want %t", when, v.name, got, want)
			}
		}
	})
}

// A rider keeps the efforts on a segment of the deleted account and sees them
// again once it is restored. Matching the activity anew in the meantime must
// not retire them.
func TestOwnEffortsOnSegmentOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	granted := f.viewers[slices.IndexFunc(f.viewers, func(v contentViewer) bool { return v.name == "granted" })].userID
	for _, visibility := range []string{"public", "shared"} {
		segmentID, versionID := uuid.NewString(), uuid.NewString()
		f.exec(`INSERT INTO segments (id, created_by, name, sport_group, segment_type, visibility, access_scope_id)
			VALUES ($1, $2, 'Test climb', 'bike', 'standard', $3, $4)`, segmentID, f.goneID, visibility, f.scopeOf(visibility))
		f.exec(`INSERT INTO segment_versions (id, segment_id, version_number, track, valid_from, valid_from_at, created_by)
			VALUES ($1, $2, 1, ST_GeomFromText('LINESTRING(10 0, 10.02 0)', 4326), CURRENT_DATE, NULL, $3)`, versionID, segmentID, f.goneID)
		rides := map[string]string{granted: "", f.goneID: ""}
		for rider := range rides {
			rides[rider] = f.activity(rider, "public", effortTestStart)
			f.effortOn(segmentID, versionID, rides[rider], effortTestStart, 60)
		}
		if err := f.db.UpdateSegmentEffortRanks(ctx, segmentID); err != nil {
			t.Fatal(err)
		}
		f.whileDeleted(func(when string, deleted bool) {
			for rider, activityID := range rides {
				want := !deleted || rider == f.goneID
				records, err := f.db.GetUserSegmentPRs(ctx, rider)
				if err != nil {
					t.Fatal(err)
				}
				top, err := f.db.GetUserGlobalTopSegmentEfforts(ctx, rider)
				if err != nil {
					t.Fatal(err)
				}
				onActivity, err := f.db.GetActivitySegmentEfforts(ctx, rider, activityID)
				if err != nil {
					t.Fatal(err)
				}
				history, err := f.db.GetActivitySegmentEffortHistory(ctx, activityID, segmentID)
				if err != nil {
					t.Fatal(err)
				}
				onSegment := func(e model.SegmentEffort) bool { return e.SegmentID == segmentID }
				for list, got := range map[string]bool{
					"records": slices.ContainsFunc(records, onSegment), "activity": slices.ContainsFunc(onActivity, onSegment),
					"history": slices.ContainsFunc(history, onSegment),
				} {
					if got != want {
						t.Errorf("%s segment, %s, own account %t: %s has the effort %t, want %t", visibility, when, rider == f.goneID, list, got, want)
					}
				}
				// A deleted account has no place among others, as on the leaderboard.
				if got := slices.ContainsFunc(top, func(e GlobalTopSegmentEffort) bool { return onSegment(e.SegmentEffort) }); got == deleted {
					t.Errorf("%s segment, %s, own account %t: top has the effort %t", visibility, when, rider == f.goneID, got)
				}
			}
			var matched bool
			if err := f.db.Pool.QueryRow(ctx, `SELECT `+matchableSegmentSQL("s", "$2::uuid")+` FROM segments s WHERE id = $1`, segmentID, granted).Scan(&matched); err != nil {
				t.Fatal(err)
			}
			if !matched {
				t.Errorf("%s segment, %s: the rides of others are no longer matched", visibility, when)
			}
		})
	}
	var others bool
	if err := f.db.Pool.QueryRow(ctx, `SELECT `+matchableSegmentSQL("s", "$2::uuid")+` FROM segments s WHERE id = $1`,
		f.drawnCourse("shared", &f.scopeID), f.strangerID).Scan(&others); err != nil || others {
		t.Errorf("a shared segment is matched for somebody without a grant: %t, error %v", others, err)
	}
}

// Activities of others are still matched against a course while its account is
// deleted.
func TestMatchingKeepsCoursesOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	line := f.drawnCourse("public", nil)
	activityID := f.activity(f.strangerID, "public", effortTestStart)
	f.exec(`INSERT INTO activity_tracks (activity_id, track_full, track_simplified, bbox, point_count)
		SELECT $1, track, track, ST_Envelope(track), 2 FROM (SELECT ST_GeomFromText('LINESTRING(7 47, 7.001 47.001)', 4326) AS track) t`, activityID)
	checkpoint, err := f.db.CreateCheckpointCourse(t.Context(), f.goneID, &model.CheckpointCourseCreate{
		Name: "Test checkpoints", SportGroup: "bike", Visibility: "public",
		Controls: []model.CheckpointControl{
			checkpointPoint(0, model.CheckpointControlStart, 7, 47, 30),
			checkpointPoint(1, model.CheckpointControlFinish, 7.001, 47.001, 30),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.whileDeleted(func(when string, _ bool) {
		at, key := time.Now().UTC().Add(24*time.Hour), candidateBucketKey(t, "cycling", "")
		lines, err := GetSpatialCandidateSegments(t.Context(), f.db.Pool, SegmentMatchScope{ActivityID: activityID, UserID: f.strangerID}, key, at)
		if err != nil || !slices.ContainsFunc(lines, func(c CandidateSegment) bool { return c.SegmentID == line }) {
			t.Errorf("%s: line course is no candidate, error %v", when, err)
		}
		checkpoints, err := GetCheckpointCandidateSegments(t.Context(), f.db.Pool, SegmentMatchScope{ActivityID: activityID, UserID: f.strangerID}, key, at)
		if err != nil || !slices.ContainsFunc(checkpoints, func(c CheckpointCandidateSegment) bool { return c.SegmentID == checkpoint.ID }) {
			t.Errorf("%s: checkpoint course is no candidate, error %v", when, err)
		}
	})
}

// A report on an object of the account cannot be handled by anybody but an
// administrator, not even by whoever wrote it.
func TestReportOnObjectOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	place := createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[10,1]`).ID
	createTargetObjectGovernanceGrant(t, f.db, f.goneID, f.maintainer.userID, "place", place, []string{"manage_reports"}, "reports")
	report, err := f.db.CreateTargetReport(ctx, f.strangerID, model.CreateTargetReportInput{
		SubjectKind: "place", SubjectID: place, ReportType: "condition", Visibility: "public", AttributionMode: "named", Description: "Test", ObservedAt: effortTestStart})
	if err != nil {
		t.Fatal(err)
	}
	f.whileDeleted(func(when string, deleted bool) {
		for _, v := range []contentViewer{f.stranger, f.maintainer, f.admin} {
			for what, read := range map[string]func() (*model.TargetReport, error){
				"read": func() (*model.TargetReport, error) {
					return f.db.GetTargetReport(ctx, v.userID, v.admin, report.ID, nil)
				},
				"manage": func() (*model.TargetReport, error) {
					return f.db.GetTargetReportForManagement(ctx, v.userID, v.admin, report.ID)
				},
			} {
				_, err := read()
				if got, err := found(err); err != nil || got != (!deleted || v.admin) {
					t.Errorf("%s: %s can %s the report %t, error %v", when, v.name, what, got, err)
				}
			}
		}
	})
}

// A governance scope of the account is left to administrators. The roles in it
// stay.
func TestGovernanceScopesOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	scope, err := f.db.CreateGovernanceScope(ctx, f.goneID, model.GovernanceScopeCreate{Kind: "user_space", OwnerScope: "user", OriginKey: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AddGovernanceActorRole(ctx, f.goneID, scope.ID, model.GovernanceActorRoleCreate{
		ActorType: "user", ActorUserID: &f.maintainer.userID, Role: "maintainer", Permissions: []string{"manage_roles"}}); err != nil {
		t.Fatal(err)
	}
	f.whileDeleted(func(when string, deleted bool) {
		for _, v := range []contentViewer{f.maintainer, f.admin, f.stranger} {
			want := v.admin || v.name == "maintainer" && !deleted
			_, err := f.db.GetGovernanceScope(ctx, v.userID, v.admin, scope.ID)
			if got, err := found(err); err != nil || got != want {
				t.Errorf("%s: %s reads the scope %t, error %v; want %t", when, v.name, got, err, want)
			}
			list, err := f.db.ListGovernanceScopes(ctx, v.userID, v.admin, model.GovernanceScopeFilter{Limit: 1000})
			if err != nil || slices.ContainsFunc(list, func(s model.GovernanceScope) bool { return s.ID == scope.ID }) != want {
				t.Errorf("%s: %s has the scope in the list %t, error %v; want %t", when, v.name, !want, err, want)
			}
		}
		_, err := f.db.UpdateGovernanceScope(ctx, f.maintainer.userID, scope.ID, model.GovernanceScopeUpdate{})
		if got, err := found(err); err != nil || got != !deleted {
			t.Errorf("%s: maintainer changes the scope %t, error %v", when, got, err)
		}
		var roles int
		if err := f.db.Pool.QueryRow(ctx, `SELECT count(*) FROM governance_actor_roles WHERE scope_id = $1 AND revoked_at IS NULL AND actor_user_id = $2`,
			scope.ID, f.maintainer.userID).Scan(&roles); err != nil || roles != 1 {
			t.Errorf("%s: %d roles of the maintainer, error %v; want one", when, roles, err)
		}
	})
}

// Whoever manages a collection cannot change a hidden entry, but can remove it.
func TestChangingMemberOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	ctx := t.Context()
	collection := createTargetCollectionFixture(t, f.db, f.strangerID, "Own tour", "private", nil)
	place := createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[10,1]`).ID
	member, err := f.db.AddTargetCollectionMember(ctx, f.strangerID, collection.ID, model.TargetCollectionMemberCreate{MemberKind: "place", MemberID: &place, OriginKey: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	order := 7
	f.whileDeleted(func(when string, deleted bool) {
		for _, admin := range []bool{false, true} {
			_, err := f.db.UpdateTargetCollectionMember(ctx, f.strangerID, admin, collection.ID, member.ID, model.TargetCollectionMemberUpdate{SortOrder: &order})
			if got, err := found(err); err != nil || got != (!deleted || admin) {
				t.Errorf("%s: entry changed %t, administrator %t, error %v", when, got, admin, err)
			}
		}
	})
	f.deleteAccount(f.goneID)
	if err := f.db.RemoveTargetCollectionMember(ctx, f.strangerID, collection.ID, member.ID); err != nil {
		t.Errorf("remove the entry: %v", err)
	}
}

// Somebody who had a grant can no longer share a report through the scope of a
// deleted account.
func TestSharingThroughScopeOfDeletedAccount(t *testing.T) {
	f := newSharedContentFixture(t)
	place := createTargetPlaceFixture(t, f.db, f.goneID, "Test place", "public", nil, `[10,1]`).ID
	granted := f.viewers[slices.IndexFunc(f.viewers, func(v contentViewer) bool { return v.name == "granted" })].userID
	f.whileDeleted(func(when string, deleted bool) {
		err := f.db.validateTargetOverlayAccessScopeForSubject(t.Context(), granted, "place", place, "shared", &f.scopeID)
		if deleted != errors.Is(err, ErrTargetOverlayValidation) || !deleted && err != nil {
			t.Errorf("%s: error %v, want the scope refused %t", when, err, deleted)
		}
	})
}
