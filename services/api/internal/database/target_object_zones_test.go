package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"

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
