package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f governanceAuthorityFixture) changeBinding(actor, scopeID, bindingID string, change model.GovernanceScopeTargetBindingUpdate) error {
	_, err := f.db.UpdateGovernanceScopeTargetBinding(context.Background(), actor, scopeID, bindingID, change)
	return err
}

// The owner binds a private collection narrowly and for a while to a scope of
// somebody else. Whoever manages that scope narrows or ends the binding;
// widening its permissions scope or its period is left to its author and to
// the owner of the collection.
func TestGovernanceBindingIsWidenedByItsAuthorOrTheOwnerOfTheObject(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t, "edit_metadata", "edit_geometry")
	collection := createTargetCollectionFixture(t, f.db, f.owner, "huts below the pass", "private", nil).ID
	addGovernanceRoleFixture(t, f.db, f.manager, f.managerScope, f.owner, []string{"manage_roles"})
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	end := start.Add(2 * time.Hour)
	binding, err := f.db.AddGovernanceScopeTargetBinding(ctx, f.owner, f.managerScope, model.GovernanceScopeTargetBindingCreate{
		TargetKind:       "collection",
		TargetID:         collection,
		BindingReason:    "manual_delegation",
		PermissionsScope: "metadata",
		Source:           "owner_assignment",
		ValidFrom:        &start,
		ValidUntil:       &end,
	})
	if err != nil {
		t.Fatalf("the owner binds the collection to the manager's scope: %v", err)
	}
	rights := func(userID string) []string {
		t.Helper()
		got, err := f.db.GetTargetCollection(ctx, userID, collection, nil, false)
		if err != nil {
			t.Fatalf("GetTargetCollection: %v", err)
		}
		return got.EffectivePermissions
	}
	if got := rights(f.member); len(got) != 1 || got[0] != "edit_metadata" {
		t.Fatalf("the member holds %v on the collection, want [edit_metadata]", got)
	}

	full, geometry := "full", "geometry"
	far, earlier := end.Add(50*365*24*time.Hour), start.Add(-time.Hour)
	for name, change := range map[string]model.GovernanceScopeTargetBindingUpdate{
		"every permission":       {PermissionsScope: &full},
		"another narrow scope":   {PermissionsScope: &geometry},
		"a later end":            {ValidUntil: &far},
		"an earlier start":       {ValidFrom: &earlier},
		"scope and end together": {PermissionsScope: &full, ValidUntil: &far},
	} {
		if err := f.changeBinding(f.manager, f.managerScope, binding.ID, change); !errors.Is(err, ErrTargetValidation) {
			t.Errorf("%s set by the manager of the scope: %v, want ErrTargetValidation", name, err)
		}
	}
	if got := rights(f.member); len(got) != 1 || got[0] != "edit_metadata" {
		t.Errorf("the member holds %v on the collection after the refused changes, want [edit_metadata]", got)
	}

	// The owner of the collection widens it, the manager of the scope narrows it.
	later := end.Add(time.Hour)
	if err := f.changeBinding(f.owner, f.managerScope, binding.ID, model.GovernanceScopeTargetBindingUpdate{PermissionsScope: &full, ValidUntil: &later, ValidFrom: &earlier}); err != nil {
		t.Fatalf("the owner of the collection widens the binding: %v", err)
	}
	if got := rights(f.member); len(got) != 2 {
		t.Errorf("the member holds %v on the collection after the owner widened the binding, want two rights", got)
	}
	metadata, sooner := "metadata", end.Add(-30*time.Minute)
	if err := f.changeBinding(f.manager, f.managerScope, binding.ID, model.GovernanceScopeTargetBindingUpdate{PermissionsScope: &metadata, ValidUntil: &sooner}); err != nil {
		t.Errorf("the manager of the scope narrows the binding: %v", err)
	}
	if got := rights(f.member); len(got) != 1 || got[0] != "edit_metadata" {
		t.Errorf("the member holds %v on the collection after the manager narrowed the binding, want [edit_metadata]", got)
	}
	now := time.Now().UTC()
	if err := f.changeBinding(f.manager, f.managerScope, binding.ID, model.GovernanceScopeTargetBindingUpdate{RevokedAt: &now}); err != nil {
		t.Errorf("the manager of the scope ends the binding: %v", err)
	}
	if _, err := f.db.GetTargetCollection(ctx, f.member, collection, nil, false); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("the member reads the private collection after the binding ended: %v, want ErrTargetNotFound", err)
	}
}

// The author of a binding widens it without owning the object. What it passes
// on stays what the author holds.
func TestGovernanceBindingIsWidenedByItsAuthor(t *testing.T) {
	f := newGovernanceAuthorityFixture(t, "edit_metadata", "edit_geometry")
	binding := f.bindToManagerScope(t, "reports")
	f.assertRights(t, "the member before", f.member)

	full := "full"
	if err := f.changeBinding(f.manager, f.managerScope, binding.ID, model.GovernanceScopeTargetBindingUpdate{PermissionsScope: &full}); err != nil {
		t.Fatalf("the author widens the binding: %v", err)
	}
	f.assertRights(t, "the member", f.member, "edit_metadata")
}

// Whoever manages a scope shortens its period; only its owner extends it.
func TestGovernanceScopePeriodIsExtendedByItsOwner(t *testing.T) {
	f := newGovernanceAuthorityFixture(t)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	end := start.Add(3 * time.Hour)
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ValidFrom: &start, ValidUntil: &end}); err != nil {
		t.Fatalf("the owner sets the period: %v", err)
	}
	far, earlier := end.Add(50*365*24*time.Hour), start.Add(-time.Hour)
	if err := f.changeScope(f.manager, model.GovernanceScopeUpdate{ValidUntil: &far}); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("a later end set by the manager: %v, want ErrTargetValidation", err)
	}
	if err := f.changeScope(f.manager, model.GovernanceScopeUpdate{ValidFrom: &earlier}); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("an earlier start set by the manager: %v, want ErrTargetValidation", err)
	}
	sooner := end.Add(-time.Hour)
	if err := f.changeScope(f.manager, model.GovernanceScopeUpdate{ValidUntil: &sooner}); err != nil {
		t.Errorf("an earlier end set by the manager: %v", err)
	}
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ValidUntil: &far, ValidFrom: &earlier}); err != nil {
		t.Errorf("the owner extends the period: %v", err)
	}
	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
}
