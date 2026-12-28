package database

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestProjectionDefinition(t *testing.T) {
	pool, _ := strict.Open(t)
	var body string
	if err := pool.QueryRow(dbaccount.AsGuest(t.Context()), "SELECT prosrc FROM pg_proc WHERE oid='public.skadia_refresh_target_rights(text[],uuid[])'::regprocedure").Scan(&body); err != nil {
		t.Fatal(err)
	}
	plain := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	want := governanceTargetRightsSQL("SELECT * FROM unnest($1, $2) AS targets(target_kind, target_id)")
	if !strings.Contains(plain(body), plain(want)) || !strings.Contains(body, fmt.Sprintf("pg_advisory_xact_lock(%d)", LockGovernanceDerivation)) {
		t.Fatal("align the projection routine with the derivation and lock")
	}
}

func strictDB(t *testing.T) *DB {
	t.Helper()
	pool, sw := strict.Open(t)
	return &DB{Pool: pool, Accounts: sw}
}

func TestAccountRunAndRanks(t *testing.T) {
	f := newEffortCountingFixture(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), f.ownerID)
	other := f.user()
	for i, id := range []string{f.ownerID, other} {
		activity := f.activity(id, "public", effortTestStart)
		f.effort(activity, effortTestStart, 60+10*i)
	}
	if err := db.RebuildSegmentCourseEligibilityProjection(ctx, f.segmentID); err != nil {
		t.Fatal(err)
	}
	scope := SegmentRecalculationScope{SegmentID: f.segmentID, Audience: SegmentViewers, OperationID: uuid.NewString()}
	var first string
	for range 2 {
		id, total, err := db.SeedSegmentRecalculationRun(ctx, f.ownerID, scope, "test", nil)
		if err != nil || total < 2 || first != "" && id != first {
			t.Fatal(id, total, err)
		}
		first = id
	}
	for _, want := range []int{2, 1, 2} {
		f.exec("UPDATE users SET deleted_at=CASE WHEN $2 THEN now() END WHERE id=$1", other, want == 1)
		if err := db.UpdateSegmentEffortRanks(ctx, f.segmentID); err != nil {
			t.Fatal(err)
		}
		efforts, err := db.GetSegmentLeaderboard(ctx, f.segmentID, "", nil, "", "")
		if err != nil || len(efforts) != want {
			t.Fatal(len(efforts), err)
		}
		for i, e := range efforts {
			if e.RankOverall == nil || *e.RankOverall != i+1 {
				t.Fatal("rank", i)
			}
		}
		var count, athletes int
		if err := db.Pool.QueryRow(ctx, "SELECT effort_count,athlete_count FROM segments WHERE id=$1", f.segmentID).Scan(&count, &athletes); err != nil || count != want || athletes != want {
			t.Fatal(count, athletes, err)
		}
	}
	f.exec("UPDATE segments SET visibility='private' WHERE id=$1", f.segmentID)
	if _, _, err := db.SeedSegmentRecalculationRun(dbaccount.As(t.Context(), other), other, scope, "test", nil); err == nil {
		t.Fatal("private segment")
	}
}

func TestAccountProjection(t *testing.T) {
	fixture, owner := segmentPRTestDB(t)
	other := insertObjectAccessTestUser(t, fixture)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), owner)
	place, err := db.CreateTargetPlace(ctx, owner, model.TargetPlaceCreate{Name: "shared", PlaceKind: "custom", GeometryGeoJSON: `{"type":"Point","coordinates":[8,49]}`, Visibility: "public", OriginKey: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := db.CreateGovernanceScope(ctx, owner, model.GovernanceScopeCreate{Kind: "user_space", OwnerScope: "user", OriginKey: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGovernanceActorRole(ctx, owner, scope.ID, model.GovernanceActorRoleCreate{ActorType: "user", ActorUserID: &other, Role: "maintainer", Permissions: []string{"edit_metadata", "manage_members"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGovernanceScopeTargetBinding(ctx, owner, scope.ID, model.GovernanceScopeTargetBindingCreate{TargetKind: "place", TargetID: place.ID, BindingReason: "manual_delegation", PermissionsScope: "metadata", Source: "owner_assignment"}); err != nil {
		t.Fatal(err)
	}
	for permission, want := range map[string]bool{"edit_metadata": true, "manage_members": false} {
		if got, err := db.CanEditTarget(dbaccount.As(t.Context(), other), other, "place", place.ID, permission); err != nil || got != want {
			t.Fatal(permission, got, err)
		}
	}

	editor := dbaccount.As(t.Context(), other)
	if _, err := db.UpdateTargetPlace(editor, other, place.ID, model.TargetPlaceUpdate{Name: new("updated")}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateTargetPlace(editor, other, place.ID, model.TargetPlaceUpdate{Visibility: new("private")}); !errors.Is(err, ErrTargetNotFound) {
		t.Fatal(err)
	}
	for _, visibility := range []string{"private", "public"} {
		if _, err := db.UpdateTargetPlace(ctx, owner, place.ID, model.TargetPlaceUpdate{Visibility: &visibility}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{owner, other} {
		if _, err := db.CreateTargetUserContent(dbaccount.As(t.Context(), id), id, model.CreateTargetUserContentInput{SubjectKind: "place", SubjectID: place.ID, ContentKind: "comment", Payload: []byte(`{"text":"Test"}`), Visibility: "public"}); err != nil {
			t.Fatal(err)
		}
	}
	if summary, err := db.GetTargetOverlaySummary(ctx, "place", place.ID, nil); err != nil || summary == nil || summary.PublicCommentCount != 2 {
		t.Fatal("comments", err)
	}
	collection, err := db.CreateTargetCollection(editor, other, model.TargetCollectionCreate{Name: "tour", CollectionKind: "private_map", Visibility: "public", OriginKey: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddTargetCollectionMember(editor, other, collection.ID, model.TargetCollectionMemberCreate{MemberKind: "place", MemberID: &place.ID, OriginKey: "manual", Role: "member"}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := fixture.Pool.QueryRow(ctx, "SELECT owner_member_count FROM target_collection_summary_projection WHERE collection_id=$1", collection.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestAccountZoneConfirmation(t *testing.T) {
	f := newEffortCountingFixture(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), f.ownerID)
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active)
 SELECT $1,'Zone','circle',ST_StartPoint(track),100,true FROM segment_versions WHERE id=$2`, f.ownerID, f.versionID)
	for _, confirmed := range []bool{false, true, true} {
		err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return confirmSegmentZoneOverlapTx(ctx, tx, f.segmentID, f.ownerID, confirmed) })
		if !confirmed && !errors.Is(err, ErrPrivacyZoneConfirmationRequired) || confirmed && err != nil {
			t.Fatal(confirmed, err)
		}
	}
}
