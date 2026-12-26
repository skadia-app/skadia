package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// setZone draws a zone of 50 m around [7,47].
const (
	placeInZone    = `{"type":"Point","coordinates":[7,47]}`
	placeOffZone   = `{"type":"Point","coordinates":[7.1,47.1]}`
	regionInZone   = `{"type":"Polygon","coordinates":[[[6.99,46.99],[7.01,46.99],[7.01,47.01],[6.99,47.01],[6.99,46.99]]]}`
	regionOffZone  = `{"type":"Polygon","coordinates":[[[7.1,47.1],[7.11,47.1],[7.11,47.11],[7.1,47.11],[7.1,47.1]]]}`
	movedOffZone   = `{"type":"Point","coordinates":[7.2,47.2]}`
	regionMovedOff = `{"type":"Polygon","coordinates":[[[7.2,47.2],[7.21,47.2],[7.21,47.21],[7.2,47.21],[7.2,47.2]]]}`
)

// targetZoneKind runs the same steps for places and regions.
type targetZoneKind struct {
	targetObjectKind
	inside, outside, moved string
}

var targetZoneKinds = []targetZoneKind{
	{targetPlaces, placeInZone, placeOffZone, movedOffZone},
	{targetRegions, regionInZone, regionOffZone, regionMovedOff},
}

func (f *segmentZoneFixture) createTarget(t *testing.T, k targetZoneKind, visibility, shape string, confirmed bool) (string, error) {
	t.Helper()
	input := model.TargetObjectCreate{
		Name: "zone " + uuid.NewString()[:8], GeometryGeoJSON: shape, Visibility: visibility, OriginKey: "manual", PrivacyZoneConfirmed: confirmed,
	}
	if visibility == "shared" {
		input.AccessScopeID = &f.scopeID
	}
	var object model.TargetObject
	var subkind string
	err := f.db.createTargetObject(t.Context(), k.targetObjectKind, f.ownerID, input, "custom", &object, &subkind)
	return object.ID, err
}

func (f *segmentZoneFixture) mustCreateTarget(t *testing.T, k targetZoneKind, visibility, shape string) string {
	t.Helper()
	id, err := f.createTarget(t, k, visibility, shape, true)
	if err != nil {
		t.Fatalf("create a %s %s: %v", visibility, k.kind, err)
	}
	return id
}

func (f *segmentZoneFixture) updateTarget(t *testing.T, k targetZoneKind, actorID, id string, input model.TargetObjectUpdate) error {
	t.Helper()
	var object model.TargetObject
	var subkind string
	return f.db.updateTargetObject(t.Context(), k.targetObjectKind, actorID, id, input, nil, &object, &subkind)
}

// targetRows is everything stored about the places and regions of the owner.
func (f *segmentZoneFixture) targetRows(t *testing.T) string {
	t.Helper()
	var rows string
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT COALESCE(string_agg(o::text, E'\n' ORDER BY o::text), '') FROM (
			SELECT to_jsonb(p) o FROM target_places p WHERE owner_user_id = $1
			UNION ALL SELECT to_jsonb(r) FROM target_regions r WHERE owner_user_id = $1
			UNION ALL SELECT to_jsonb(s) FROM target_object_search_projection s WHERE owner_user_id = $1
		) rows`, f.ownerID).Scan(&rows); err != nil {
		t.Fatalf("load places and regions: %v", err)
	}
	return rows
}

func TestCreatingTargetObjectInZoneNeedsConfirmation(t *testing.T) {
	for _, k := range targetZoneKinds {
		for _, visibility := range []string{"public", "shared"} {
			t.Run(visibility+" "+k.kind, func(t *testing.T) {
				f := newSegmentZoneFixture(t)
				f.setZone(t, true)
				if _, err := f.createTarget(t, k, visibility, k.inside, false); !errors.Is(err, ErrPrivacyZoneConfirmationRequired) {
					t.Fatalf("in the zone: %v, want ErrPrivacyZoneConfirmationRequired", err)
				}
				if rows := f.targetRows(t); rows != "" {
					t.Fatalf("the refused %s was stored: %s", k.kind, rows)
				}
				if _, err := f.createTarget(t, k, visibility, k.inside, true); err != nil {
					t.Errorf("with confirmation: %v", err)
				}
				if _, err := f.createTarget(t, k, visibility, k.outside, false); err != nil {
					t.Errorf("outside of the zone: %v", err)
				}
				if _, err := f.createTarget(t, k, "private", k.inside, false); err != nil {
					t.Errorf("private: %v", err)
				}
				f.setZone(t, false)
				if _, err := f.createTarget(t, k, visibility, k.inside, false); err != nil {
					t.Errorf("without an active zone: %v", err)
				}
			})
		}
	}
}

func TestChangingTargetObjectInZoneNeedsConfirmation(t *testing.T) {
	for _, k := range targetZoneKinds {
		f := newSegmentZoneFixture(t)
		otherScope := createTargetObjectAccessScope(t, f.db, f.ownerID, insertObjectAccessTestUser(t, f.db))
		f.setZone(t, true)
		private, shared, public := "private", "shared", "public"
		for _, tc := range []struct {
			name, visibility, shape string
			change                  model.TargetObjectUpdate
			asks                    bool
		}{
			{"private to public", private, k.inside, model.TargetObjectUpdate{Visibility: &public}, true},
			{"private to shared", private, k.inside, model.TargetObjectUpdate{Visibility: &shared, AccessScopeID: &f.scopeID}, true},
			{"shared to public", shared, k.inside, model.TargetObjectUpdate{Visibility: &public}, true},
			{"shared with others", shared, k.inside, model.TargetObjectUpdate{AccessScopeID: &otherScope.ID}, true},
			{"public moved into the zone", public, k.outside, model.TargetObjectUpdate{GeometryGeoJSON: &k.inside}, true},
			{"shared moved into the zone", shared, k.outside, model.TargetObjectUpdate{GeometryGeoJSON: &k.inside}, true},
			{"private to public outside", private, k.outside, model.TargetObjectUpdate{Visibility: &public}, false},
			{"public moved outside", public, k.outside, model.TargetObjectUpdate{GeometryGeoJSON: &k.moved}, false},
			{"public moved out of the zone", public, k.inside, model.TargetObjectUpdate{GeometryGeoJSON: &k.moved}, false},
			{"private moved into the zone", private, k.outside, model.TargetObjectUpdate{GeometryGeoJSON: &k.inside}, false},
			{"public to shared", public, k.inside, model.TargetObjectUpdate{Visibility: &shared, AccessScopeID: &f.scopeID}, false},
			{"public to private", public, k.inside, model.TargetObjectUpdate{Visibility: &private}, false},
			{"renamed, the rest sent as it was", shared, k.inside, model.TargetObjectUpdate{
				Name: new("New name"), Visibility: &shared, AccessScopeID: &f.scopeID, GeometryGeoJSON: &k.inside,
			}, false},
		} {
			t.Run(k.kind+" "+tc.name, func(t *testing.T) {
				id := f.mustCreateTarget(t, k, tc.visibility, tc.shape)
				before := f.targetRows(t)
				err := f.updateTarget(t, k, f.ownerID, id, tc.change)
				if !tc.asks {
					if err != nil || f.targetRows(t) == before {
						t.Fatalf("%v, want a change without a question", err)
					}
					return
				}
				if !errors.Is(err, ErrPrivacyZoneConfirmationRequired) {
					t.Fatalf("%v, want ErrPrivacyZoneConfirmationRequired", err)
				}
				if f.targetRows(t) != before {
					t.Fatal("the refused change was stored")
				}
				tc.change.PrivacyZoneConfirmed = true
				if err := f.updateTarget(t, k, f.ownerID, id, tc.change); err != nil || f.targetRows(t) == before {
					t.Fatalf("with confirmation: %v, want a change", err)
				}
			})
		}
	}
}

// Who sees a place or region of a user, and its shape, is up to that user
// alone. The answer to others does not depend on the zones.
func TestRolesDoNotShowTargetObjectsOfUsersMore(t *testing.T) {
	all := []string{"edit_geometry", "edit_metadata", "publish"}
	for _, k := range targetZoneKinds {
		t.Run(k.kind, func(t *testing.T) {
			f := newSegmentZoneFixture(t)
			f.setZone(t, true)
			editorID, viewerID := insertObjectAccessTestUser(t, f.db), insertObjectAccessTestUser(t, f.db)
			inside, outside := f.mustCreateTarget(t, k, "private", k.inside), f.mustCreateTarget(t, k, "private", k.outside)
			organization := f.mustCreateTarget(t, k, "private", k.outside)
			for _, id := range []string{inside, outside, organization} {
				createTargetObjectGovernanceGrant(t, f.db, f.ownerID, editorID, k.kind, id, all, "full")
			}
			createTargetObjectGovernanceGrant(t, f.db, f.ownerID, viewerID, k.kind, inside, []string{"edit_geometry"}, "geometry")
			ref := uuid.NewString()
			if _, err := f.db.Pool.Exec(t.Context(), `
				WITH object AS (
					UPDATE `+k.table+` SET lifecycle_owner_kind = 'organization', lifecycle_owner_ref = $2, owner_user_id = NULL WHERE id = $1
				)
				UPDATE target_object_search_projection SET lifecycle_owner_kind = 'organization', owner_user_id = NULL WHERE object_id = $1
			`, organization, ref); err != nil {
				t.Fatalf("hand the object to an organization: %v", err)
			}
			t.Cleanup(func() {
				_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM `+k.table+` WHERE id = $1`, organization)
			})

			for where, id := range map[string]string{"in the zone": inside, "outside": outside} {
				for what, change := range map[string]model.TargetObjectUpdate{
					"publish": {Visibility: new("public")}, "move": {GeometryGeoJSON: &k.moved},
					"publish with confirmation": {Visibility: new("public"), PrivacyZoneConfirmed: true},
				} {
					if err := f.updateTarget(t, k, editorID, id, change); !errors.Is(err, ErrTargetNotFound) {
						t.Errorf("%s %s: %v, want ErrTargetNotFound", what, where, err)
					}
				}
				if err := f.updateTarget(t, k, editorID, id, model.TargetObjectUpdate{Name: new("Renamed")}); err != nil {
					t.Errorf("rename %s: %v", where, err)
				}
			}
			for what, change := range map[string]model.TargetObjectUpdate{"publish": {Visibility: new("public")}, "move": {GeometryGeoJSON: &k.moved}} {
				if err := f.updateTarget(t, k, editorID, organization, change); err != nil {
					t.Errorf("%s the object of an organization: %v", what, err)
				}
			}

			// What stays as it is needs no permission of its own, but some role.
			same := model.TargetObjectUpdate{GeometryGeoJSON: &k.moved, Visibility: new("public")}
			if err := f.updateTarget(t, k, editorID, organization, same); err != nil {
				t.Errorf("send back the stored values: %v", err)
			}
			if err := f.updateTarget(t, k, viewerID, organization, same); !errors.Is(err, ErrTargetNotFound) {
				t.Errorf("send back the stored values without a role: %v, want ErrTargetNotFound", err)
			}

			actor := model.GovernanceActor{ActorType: "user", ActorUserID: &editorID}
			targets, err := f.db.ListGovernanceEffectiveTargets(t.Context(), actor, model.GovernanceEffectiveTargetFilter{})
			if err != nil {
				t.Fatal(err)
			}
			granted := map[string][]string{}
			for _, target := range targets {
				granted[target.TargetID] = target.Permissions
			}
			want := map[string][]string{inside: {"edit_metadata"}, outside: {"edit_metadata"}, organization: all}
			if fmt.Sprint(granted) != fmt.Sprint(want) {
				t.Errorf("permissions of the editor = %v, want %v", granted, want)
			}
			targets, err = f.db.ListGovernanceEffectiveTargets(t.Context(), actor, model.GovernanceEffectiveTargetFilter{Permission: "publish"})
			if err != nil || len(targets) != 1 || targets[0].TargetID != organization {
				t.Errorf("objects the editor may publish = %v, %v; want the one of the organization", targets, err)
			}
			if targets, err := f.db.ListGovernanceEffectiveTargets(t.Context(), model.GovernanceActor{ActorType: "user", ActorUserID: &viewerID}, model.GovernanceEffectiveTargetFilter{}); err != nil || len(targets) != 0 {
				t.Errorf("permissions of the viewer = %v, %v; want none", targets, err)
			}

			for id, want := range map[string][]string{inside: {"edit_metadata"}, organization: all} {
				var object model.TargetObject
				var subkind string
				if err := f.db.getTargetObject(t.Context(), k.targetObjectKind, editorID, id, nil, false, &object, &subkind); err != nil || !slices.Equal(object.EffectivePermissions, want) {
					t.Errorf("the editor sees the permissions %v, %v; want %v", object.EffectivePermissions, err, want)
				}
			}
			var object model.TargetObject
			var subkind string
			if err := f.db.getTargetObject(t.Context(), k.targetObjectKind, viewerID, inside, nil, false, &object, &subkind); err != nil || len(object.EffectivePermissions) != 0 {
				t.Errorf("the viewer sees the object with %v, %v; want it without permissions", object.EffectivePermissions, err)
			}
		})
	}
}

func (f *segmentZoneFixture) targetVisibility(t *testing.T, k targetZoneKind, id string) string {
	t.Helper()
	visibility, _ := targetObjectState(t, f.db, k.targetObjectKind, id)
	return visibility
}

func targetRefIDs(refs []model.TargetObjectRef) []string {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.ID
	}
	slices.Sort(ids)
	return ids
}

// Every way a zone can grow makes the places and regions in the added area
// private.
func TestGrowingPrivacyZoneHidesPlacesAndRegions(t *testing.T) {
	update := func(change model.PrivacyZoneUpdate) func(*testing.T, *segmentZoneFixture, string) model.ZoneHidden {
		return func(t *testing.T, f *segmentZoneFixture, zoneID string) model.ZoneHidden {
			_, hidden, err := f.db.UpdatePrivacyZone(t.Context(), zoneID, f.ownerID, &change)
			if err != nil {
				t.Fatalf("UpdatePrivacyZone: %v", err)
			}
			return hidden
		}
	}
	for _, tc := range []struct {
		name string
		lng  float64 // of the zone there was before, 0 for none
		grow func(t *testing.T, f *segmentZoneFixture, zoneID string) model.ZoneHidden
	}{
		{"create", 0, func(t *testing.T, f *segmentZoneFixture, _ string) model.ZoneHidden {
			_, hidden, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
			if err != nil {
				t.Fatalf("CreatePrivacyZone: %v", err)
			}
			return hidden
		}},
		{"enlarge", 6.985, update(model.PrivacyZoneUpdate{RadiusM: new(1200)})},
		{"move", 6.9, update(model.PrivacyZoneUpdate{Lat: new(47.0), Lng: new(7.0)})},
		{"enable", 7, update(model.PrivacyZoneUpdate{IsActive: new(true)})},
		{"import", 0, func(t *testing.T, f *segmentZoneFixture, _ string) model.ZoneHidden {
			created, err := f.db.ImportPrivacyZones(t.Context(), f.ownerID, []model.PrivacyZone{{Name: "Imported", Lat: 47, Lng: 7, RadiusM: 50}})
			if err != nil || created != 1 {
				t.Fatalf("ImportPrivacyZones = %d, %v", created, err)
			}
			return model.ZoneHidden{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSegmentZoneFixture(t)
			zoneID := ""
			if tc.lng != 0 {
				zoneID, _ = f.addZone(t, tc.lng, 47, 50)
				f.updateZone(t, zoneID, model.PrivacyZoneUpdate{IsActive: new(tc.name != "enable")})
			}
			inside, private, outside := map[string][]string{}, map[string]string{}, map[string]string{}
			for _, k := range targetZoneKinds {
				inside[k.kind] = []string{f.mustCreateTarget(t, k, "public", k.inside), f.mustCreateTarget(t, k, "shared", k.inside)}
				slices.Sort(inside[k.kind])
				private[k.kind] = f.mustCreateTarget(t, k, "private", k.inside)
				outside[k.kind] = f.mustCreateTarget(t, k, "public", k.outside)
				if err := f.db.archiveTargetObject(t.Context(), k.targetObjectKind, f.ownerID, f.mustCreateTarget(t, k, "public", k.inside)); err != nil {
					t.Fatal(err)
				}
			}
			hidden := tc.grow(t, f, zoneID)
			for i, k := range targetZoneKinds {
				if named := targetRefIDs([][]model.TargetObjectRef{hidden.Places, hidden.Regions}[i]); tc.name != "import" && !slices.Equal(named, inside[k.kind]) {
					t.Errorf("the answer names the %ss %v, want %v", k.kind, named, inside[k.kind])
				}
				for _, id := range append(inside[k.kind], private[k.kind]) {
					if got := f.targetVisibility(t, k, id); got != "private" {
						t.Errorf("%s in the zone is %s", k.kind, got)
					}
				}
				if got := f.targetVisibility(t, k, outside[k.kind]); got != "public" {
					t.Errorf("%s outside of the zone is %s", k.kind, got)
				}
			}
			var key string
			var count int
			if err := f.db.Pool.QueryRow(t.Context(), `
				SELECT data->>'message_key', (data->'message_params'->>'count')::int FROM notifications WHERE user_id = $1
			`, f.ownerID).Scan(&key, &count); err != nil {
				t.Fatalf("load the only notification: %v", err)
			}
			if key != "notifications.privacy.targetObjectsHidden" || count != 4 {
				t.Errorf("notification = %s with %d, want 4 places and regions", key, count)
			}
		})
	}
}

// Until the user reads it, one notification counts all of them.
func TestHiddenTargetObjectsAddUpInOneNotification(t *testing.T) {
	f := newSegmentZoneFixture(t)
	f.mustCreateTarget(t, targetZoneKinds[0], "public", placeInZone)
	f.mustCreateTarget(t, targetZoneKinds[1], "public", regionOffZone)
	f.create(t, "public", segmentZoneInside)
	f.addZone(t, 7, 47, 50)
	f.addZone(t, 7.105, 47.105, 50)
	var got string
	if err := f.db.Pool.QueryRow(t.Context(), `
		SELECT string_agg(concat_ws('|', data->>'message_key', data->'message_params'->>'count', body), E'\n' ORDER BY data->>'message_key')
		FROM notifications WHERE user_id = $1`, f.ownerID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "notifications.privacy.segmentsHidden|1|" + segmentsHiddenNotice.body + "1\n" +
		"notifications.privacy.targetObjectsHidden|2|" + targetObjectsHiddenNotice.body + "2"; got != want {
		t.Errorf("notifications = %s\nwant %s", got, want)
	}
}

// Nobody but the owner finds a hidden place or region anywhere.
func TestZoneHiddenTargetObjectsAreGoneForOthers(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	strangerID, memberID := insertObjectAccessTestUser(t, db), insertObjectAccessTestUser(t, db)
	scope := createTargetObjectAccessScope(t, db, f.ownerID, memberID)
	place := createTargetPlaceFixture(t, db, f.ownerID, "zone place", "public", nil, `[7,47]`)
	region := createTargetRegionFixture(t, db, f.ownerID, "zone region", "shared", &scope.ID, `[[[6.99,46.99],[7.01,46.99],[7.01,47.01],[6.99,46.99]]]`)
	collection := createTargetCollectionFixture(t, db, strangerID, "of another account", "public", nil)
	addTargetCollectionMemberFixture(t, db, strangerID, collection.ID, "place", place.ID, "parking")

	check := func(step string, places, regions map[string]bool) {
		t.Helper()
		for name, viewer := range map[string]struct {
			userID string
			scopes []string
		}{"nobody": {}, "stranger": {userID: strangerID}, "member": {memberID, []string{scope.ID}}, "owner": {userID: f.ownerID}} {
			for i, want := range []bool{places[name], regions[name]} {
				k, id := targetZoneKinds[i], []string{place.ID, region.ID}[i]
				var object model.TargetObject
				var subkind string
				err := db.getTargetObject(t.Context(), k.targetObjectKind, viewer.userID, id, viewer.scopes, false, &object, &subkind)
				if want != (err == nil) || err != nil && !errors.Is(err, ErrTargetNotFound) {
					t.Errorf("%s: %s reads the %s: %v, want %t", step, name, k.kind, err, want)
				}
				overlays, err := db.CanViewTargetOverlaySubject(t.Context(), viewer.userID, false, k.kind, id, viewer.scopes)
				if err != nil || overlays != want {
					t.Errorf("%s: %s sees what belongs to the %s: %t, %v; want %t", step, name, k.kind, overlays, err, want)
				}
				listed, err := listTargetObjects(t.Context(), db, k.targetObjectKind, model.ListTargetObjectsParams{
					UserID: viewer.userID, VisibleAccessScopeIDs: viewer.scopes, Limit: 100,
					BBox: &model.GeoBBox{MinLon: 6.95, MinLat: 46.95, MaxLon: 7.05, MaxLat: 47.05},
				}, func(o model.TargetObject, _ string) string { return o.ID })
				if err != nil || slices.Contains(listed, id) != want {
					t.Errorf("%s: %s finds the %s on the map: %v, %v; want %t", step, name, k.kind, listed, err, want)
				}
			}
		}
		detail, err := db.GetTargetCollection(t.Context(), "", collection.ID, nil, true)
		if err != nil || len(detail.Members) == 1 != places["nobody"] {
			t.Errorf("%s: collection = %+v, %v; want the place in it: %t", step, detail, err, places["nobody"])
		}
		summaries, err := db.ListTargetCollections(t.Context(), model.ListTargetCollectionsParams{UserID: strangerID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if count := findTargetCollectionSummary(t, summaries, collection.ID).PublicMemberCount; count == 1 != places["nobody"] {
			t.Errorf("%s: the collection counts %d members", step, count)
		}
	}
	check("before", map[string]bool{"nobody": true, "stranger": true, "member": true, "owner": true}, map[string]bool{"member": true, "owner": true})
	f.addZone(t, 7, 47, 50)
	check("in the zone", map[string]bool{"owner": true}, map[string]bool{"owner": true})
}

func TestZoneChangeKeepsOtherTargetObjects(t *testing.T) {
	f := newSegmentZoneFixture(t)
	places, regions := targetZoneKinds[0], targetZoneKinds[1]
	// The zone has a radius of 50 m; one degree of longitude is about 76 km here.
	near := f.mustCreateTarget(t, places, "public", `{"type":"Point","coordinates":[7.00073,47]}`)
	organization := f.mustCreateTarget(t, places, "public", placeInZone)
	if _, err := f.db.Pool.Exec(t.Context(), `
		UPDATE target_places SET owner_user_id = NULL, lifecycle_owner_kind = 'organization', lifecycle_owner_ref = $2 WHERE id = $1`,
		organization, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.db.Pool.Exec(context.Background(), `DELETE FROM target_places WHERE id = $1`, organization)
	})
	partly := f.mustCreateTarget(t, regions, "public", `{"type":"Polygon","coordinates":[[[7.0001,46.99],[7.01,46.99],[7.01,47.01],[7.0001,47.01],[7.0001,46.99]]]}`)
	f.addZone(t, 7, 47, 50)
	visibility := func(id string) (got string) {
		t.Helper()
		if err := f.db.Pool.QueryRow(t.Context(), `SELECT visibility FROM target_places WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := visibility(near); got != "public" {
		t.Errorf("the place next to the zone is %s", got)
	}
	if got := visibility(organization); got != "public" {
		t.Errorf("the place of an organization is %s", got)
	}
	if got := f.targetVisibility(t, regions, partly); got != "private" {
		t.Errorf("the region that lies partly in the zone is %s", got)
	}

	// A region that shares a border with the zone does not lie in it.
	f.clearZones(t)
	edge := f.mustCreateTarget(t, regions, "public", `{"type":"Polygon","coordinates":[[[7,46.99],[7.01,46.99],[7.01,47.01],[7,47.01],[7,46.99]]]}`)
	polygon := `{"type":"Polygon","coordinates":[[[6.99,46.99],[7,46.99],[7,47.01],[6.99,47.01],[6.99,46.99]]]}`
	if _, _, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Polygon", 47, 6.995, 200, model.DefaultPrivacyZoneColor, "polygon", &polygon); err != nil {
		t.Fatal(err)
	}
	if got := f.targetVisibility(t, regions, edge); got != "public" {
		t.Errorf("the region at the border of the zone is %s", got)
	}
}

// Decisions about earlier zones stay valid when other zones change.
func TestZoneChangeKeepsConfirmedTargetObjects(t *testing.T) {
	f := newSegmentZoneFixture(t)
	places, regions := targetZoneKinds[0], targetZoneKinds[1]
	zoneA, _ := f.addZone(t, 7, 47, 100)
	place := f.mustCreateTarget(t, places, "public", placeInZone)
	region := f.mustCreateTarget(t, regions, "public", `{"type":"Polygon","coordinates":[[[7,46.9995],[7.0018,46.9995],[7.0018,47.0005],[7,47.0005],[7,46.9995]]]}`)
	public := func(step string) {
		t.Helper()
		if place, region := f.targetVisibility(t, places, place), f.targetVisibility(t, regions, region); place != "public" || region != "public" {
			t.Fatalf("%s: the place is %s, the region %s", step, place, region)
		}
	}
	f.addZone(t, 7.2, 47.2, 100)
	public("zone elsewhere")
	f.updateZone(t, zoneA, model.PrivacyZoneUpdate{Name: new("Home"), Color: new("#112233")})
	public("zone renamed")
	f.addZone(t, 6.99738, 47, 100)
	public("zone next to the earlier one")
	f.addZone(t, 7, 47, 20)
	public("zone inside of the earlier one")
	f.updateZone(t, zoneA, model.PrivacyZoneUpdate{RadiusM: new(60)})
	public("smaller zone")
}

func TestListingOnlyOwnTargetObjects(t *testing.T) {
	f := newSegmentZoneFixture(t)
	adminID := insertObjectAccessTestUser(t, f.db)
	for _, k := range targetZoneKinds {
		private, public := f.mustCreateTarget(t, k, "private", k.inside), f.mustCreateTarget(t, k, "public", k.inside)
		for _, tc := range []struct {
			userID, mode string
			admin        bool
			want         []string
		}{
			{f.ownerID, "", false, []string{private, public}},
			{f.ownerID, "private", true, []string{private}},
			{adminID, "", true, nil},
			{"", "", false, nil},
		} {
			got, err := listTargetObjects(t.Context(), f.db, k.targetObjectKind, model.ListTargetObjectsParams{
				UserID: tc.userID, IsAdmin: tc.admin, OnlyOwn: true, VisibilityMode: tc.mode, Limit: 100,
			}, func(o model.TargetObject, _ string) string { return o.ID })
			slices.Sort(got)
			slices.Sort(tc.want)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("own %ss of %q, %q: %v, %v; want %v", k.kind, tc.userID, tc.mode, got, err, tc.want)
			}
		}
	}
}

// Whichever of a zone change and a step on a place or region comes second sees
// the first.
func TestZoneChangeAndTargetObjectStepAtTheSameTime(t *testing.T) {
	for _, k := range targetZoneKinds {
		f := newSegmentZoneFixture(t)
		db := f.db
		// Each step stops halfway at a row that the test holds.
		steps := map[string]struct {
			hold string
			id   string
			run  func(id string) (string, error)
		}{
			"create": {hold: `SELECT 1 FROM object_access_scopes WHERE id = '` + f.scopeID + `' FOR UPDATE`, run: func(string) (string, error) {
				return f.createTarget(t, k, "shared", k.inside, false)
			}},
			"create and publish": {hold: `SELECT 1 FROM object_access_scopes WHERE id = '` + f.scopeID + `' FOR UPDATE`, run: func(string) (string, error) {
				id, err := f.createTarget(t, k, "private", k.inside, false)
				if err != nil {
					return "", err
				}
				return id, f.updateTarget(t, k, f.ownerID, id, model.TargetObjectUpdate{Visibility: new("shared"), AccessScopeID: &f.scopeID})
			}},
			"publish": {id: f.mustCreateTarget(t, k, "private", k.inside), run: func(id string) (string, error) {
				return id, f.updateTarget(t, k, f.ownerID, id, model.TargetObjectUpdate{Visibility: new("public")})
			}},
			"move": {id: f.mustCreateTarget(t, k, "public", k.outside), run: func(id string) (string, error) {
				return id, f.updateTarget(t, k, f.ownerID, id, model.TargetObjectUpdate{GeometryGeoJSON: &k.inside})
			}},
		}
		for name, step := range steps {
			t.Run(name+" a "+k.kind+" waits for the zone", func(t *testing.T) {
				f.clearZones(t)
				tx := f.openZoneChange(t)
				done := make(chan error, 1)
				go func() {
					_, err := step.run(step.id)
					done <- err
				}()
				waitForBlockedBackend(t, db, tx.Conn().PgConn().PID())
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := <-done; !errors.Is(err, ErrPrivacyZoneConfirmationRequired) {
					t.Fatalf("step after the zone = %v, want a question", err)
				}
			})
			t.Run("zone waits for "+name+" a "+k.kind, func(t *testing.T) {
				f.clearZones(t)
				holder, err := db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(context.Background()) //nolint:errcheck
				hold := step.hold
				if hold == "" {
					hold = `SELECT 1 FROM target_object_search_projection WHERE object_id = '` + step.id + `' FOR UPDATE`
				}
				if _, err := holder.Exec(t.Context(), hold); err != nil {
					t.Fatal(err)
				}
				type stored struct {
					id  string
					err error
				}
				changed := make(chan stored, 1)
				go func() {
					id, err := step.run(step.id)
					changed <- stored{id, err}
				}()
				change := waitForBlockedBackend(t, db, holder.Conn().PgConn().PID())
				done := make(chan model.ZoneHidden, 1)
				go func() {
					_, hidden, err := db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
					if err != nil {
						t.Errorf("CreatePrivacyZone: %v", err)
					}
					done <- hidden
				}()
				waitForBlockedBackend(t, db, change)
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				object, hidden := <-changed, <-done
				if object.err != nil {
					t.Fatalf("step before the zone: %v", object.err)
				}
				if ids := targetRefIDs(append(hidden.Places, hidden.Regions...)); !slices.Equal(ids, []string{object.id}) {
					t.Fatalf("hidden = %v, want %s", ids, object.id)
				}
				if got := f.targetVisibility(t, k, object.id); got != "private" {
					t.Fatalf("the %s is %s", k.kind, got)
				}
			})
		}
	}
}

// Taking back a share and the last step of an account import write the same rows
// as a zone change. Whichever comes second leaves everything in the zone private.
func TestZoneChangeAndOtherWritersInBothOrders(t *testing.T) {
	for name, write := range map[string]func(ctx context.Context, f *segmentZoneFixture) error{
		"take back a share": func(ctx context.Context, f *segmentZoneFixture) error {
			return f.db.RevokeObjectAccessScope(ctx, f.scopeID, f.ownerID)
		},
		"rebuild the search rows": func(ctx context.Context, f *segmentZoneFixture) error {
			return pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				return RebuildOwnedTargetObjectProjectionsTx(ctx, tx, f.ownerID)
			})
		},
	} {
		setup := func(t *testing.T) (f *segmentZoneFixture, check func()) {
			f = newSegmentZoneFixture(t)
			ids := map[string][]string{}
			for _, k := range targetZoneKinds {
				ids[k.kind] = []string{f.mustCreateTarget(t, k, "shared", k.inside), f.mustCreateTarget(t, k, "public", k.inside)}
			}
			return f, func() {
				t.Helper()
				for _, k := range targetZoneKinds {
					for _, id := range ids[k.kind] {
						if got := f.targetVisibility(t, k, id); got != "private" {
							t.Errorf("%s in the zone is %s", k.kind, got)
						}
					}
				}
			}
		}
		t.Run(name+" waits for the zone", func(t *testing.T) {
			f, check := setup(t)
			tx := f.openZoneChange(t)
			done := make(chan error, 1)
			go func() { done <- write(t.Context(), f) }()
			waitForBlockedBackend(t, f.db, tx.Conn().PgConn().PID())
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			check()
		})
		t.Run("zone waits for "+name, func(t *testing.T) {
			f, check := setup(t)
			holder, err := f.db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background()) //nolint:errcheck
			if _, err := holder.Exec(t.Context(), `SELECT 1 FROM target_object_search_projection WHERE owner_user_id = $1 FOR UPDATE`, f.ownerID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 2)
			go func() { done <- write(t.Context(), f) }()
			writer := waitForBlockedBackend(t, f.db, holder.Conn().PgConn().PID())
			go func() {
				_, _, err := f.db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
				done <- err
			}()
			waitForBlockedBackend(t, f.db, writer)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
			check()
		})
	}
}

// Taking back a share and changing a collection at the same time as a zone
// cause no deadlock.
func TestZoneChangeWithOtherWritersOfPlaces(t *testing.T) {
	f := newSegmentZoneFixture(t)
	db := f.db
	collection := createTargetCollectionFixture(t, db, f.ownerID, "zone", "public", nil)
	for range 5 {
		scope := createTargetObjectAccessScope(t, db, f.ownerID, insertObjectAccessTestUser(t, db))
		f.scopeID = scope.ID
		for _, k := range targetZoneKinds {
			for range 5 {
				f.mustCreateTarget(t, k, "shared", k.inside)
			}
		}
		place := f.mustCreateTarget(t, targetZoneKinds[0], "public", placeInZone)
		f.clearZones(t)
		errs := make(chan error, 3)
		go func() {
			_, _, err := db.CreatePrivacyZone(t.Context(), f.ownerID, "Zone", 47, 7, 50, model.DefaultPrivacyZoneColor, "circle", nil)
			errs <- err
		}()
		go func() { errs <- db.RevokeObjectAccessScope(t.Context(), scope.ID, f.ownerID) }()
		go func() {
			_, err := db.AddTargetCollectionMember(t.Context(), f.ownerID, collection.ID, model.TargetCollectionMemberCreate{
				MemberKind: "place", MemberID: &place, Role: "parking",
			})
			errs <- err
		}()
		for range 3 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
		var visible int
		if err := db.Pool.QueryRow(t.Context(), `
			SELECT count(*) FROM target_object_search_projection WHERE owner_user_id = $1 AND visibility <> 'private'`, f.ownerID).Scan(&visible); err != nil || visible != 0 {
			t.Fatalf("%d places and regions in the zone are visible, %v", visible, err)
		}
	}
}

// visibilityTables are the tables that store who may see something. A new,
// larger, moved or enabled privacy zone has to make what lies in it private, so
// each needs an entry: how a zone change reaches it, or why it does not have to.
var visibilityTables = map[string]string{
	"segments":                             "hideSegmentsInAreaTx",
	"segment_versions":                     "hideSegmentsInAreaTx",
	"route_course_publications":            "snapshot; readers check the segment, which hideSegmentsInAreaTx hides",
	"route_course_profile_projection":      "projection of the segment, written by hideSegmentsInAreaTx",
	"target_places":                        "hideTargetObjectsInAreaTx",
	"target_regions":                       "hideTargetObjectsInAreaTx",
	"target_object_search_projection":      "projection of places and regions, written by hideTargetObjectsInAreaTx",
	"activities":                           "others get the track without the part in the zones (track_public)",
	"target_collections":                   "no position of its own; readers check each member",
	"target_collection_members":            "no position of its own; readers check the member",
	"target_collection_summary_projection": "numbers about a collection",
	"target_overlay_summary_projection":    "numbers about an object; readers check the object",
	"target_reports":                       "no position of its own; readers check the object it belongs to",
	"target_user_content":                  "no position of its own; readers check the object it belongs to",
	"target_activity_observations":         "written for segments only, or private by the import of an account",
	"governance_scopes":                    "roles, no position",
	"osm_ways":                             "how well a trail can be seen on the ground",
	"osm_ways_noded":                       "how well a trail can be seen on the ground",
}

func tablesWithVisibility(t *testing.T, q Querier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		SELECT DISTINCT c.relname::text
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND a.attnum > 0 AND NOT a.attisdropped AND a.attname LIKE '%visibility%'
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return tables
}

func TestEveryTableWithVisibilityRespectsPrivacyZones(t *testing.T) {
	db, _ := segmentPRTestDB(t)
	unknown := func(q Querier) (unknown []string) {
		for _, table := range tablesWithVisibility(t, q) {
			if visibilityTables[table] == "" {
				unknown = append(unknown, table)
			}
		}
		return unknown
	}
	for _, table := range unknown(db.Pool) {
		t.Errorf("%s stores who may see something; make sure that a new privacy zone hides it, and add it to visibilityTables", table)
	}
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	if _, err := tx.Exec(t.Context(), `CREATE TABLE test_viewpoints (id INT, sharing_visibility TEXT, geom geometry)`); err != nil {
		t.Fatal(err)
	}
	if got := unknown(tx); !slices.Contains(got, "test_viewpoints") {
		t.Errorf("a new table with a visibility is not noticed: %v", got)
	}
}
