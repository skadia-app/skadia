package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// grantRole gives helper a role in the owner's scope in the name of actor.
func (f governanceAuthorityFixture) grantRole(actor, helper string, until *time.Time, permissions ...string) (*model.GovernanceActorRole, error) {
	return f.db.AddGovernanceActorRole(context.Background(), actor, f.ownerScope, model.GovernanceActorRoleCreate{
		ActorType:   "user",
		ActorUserID: &helper,
		Role:        "maintainer",
		Permissions: permissions,
		ValidUntil:  until,
	})
}

func (f governanceAuthorityFixture) changeRole(actor, roleID string, change model.GovernanceActorRoleUpdate) error {
	_, err := f.db.UpdateGovernanceActorRole(context.Background(), actor, f.ownerScope, roleID, change)
	return err
}

// changeScope changes the owner's scope in the name of actor.
func (f governanceAuthorityFixture) changeScope(actor string, change model.GovernanceScopeUpdate) error {
	_, err := f.db.UpdateGovernanceScope(context.Background(), actor, f.ownerScope, change)
	return err
}

func (f governanceAuthorityFixture) ownerRole(t *testing.T) string {
	t.Helper()
	var id string
	if err := f.db.Pool.QueryRow(context.Background(), `
		SELECT id FROM governance_actor_roles WHERE scope_id = $1 AND actor_user_id = $2 AND role = 'owner'`, f.ownerScope, f.owner).Scan(&id); err != nil {
		t.Fatalf("owner role: %v", err)
	}
	return id
}

// A manager gives others the permissions the owner of the scope gave them,
// without the right to manage roles.
func TestGovernanceManagerGivesOnlyWhatTheOwnerGaveThem(t *testing.T) {
	f := newGovernanceAuthorityFixture(t)
	helper := insertObjectAccessTestUser(t, f.db)
	for name, permissions := range map[string][]string{
		"the right to manage roles":       {"manage_roles"},
		"a right the manager lacks":       {"edit_geometry"},
		"a right held and one not held":   {"edit_metadata", "publish"},
		"every right":                     everyGovernancePermission,
		"a right held and managing roles": {"edit_metadata", "manage_roles"},
	} {
		if _, err := f.grantRole(f.manager, helper, nil, permissions...); !errors.Is(err, ErrTargetValidation) {
			t.Errorf("%s given by the manager: %v, want ErrTargetValidation", name, err)
		}
	}
	if _, err := f.grantRole(f.manager, f.manager, nil, "edit_metadata"); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("role the manager gives themselves: %v, want ErrTargetValidation", err)
	}
	f.assertRights(t, "the helper after the refused roles", helper)

	if _, err := f.grantRole(f.manager, helper, nil, "edit_metadata"); err != nil {
		t.Fatalf("a right the manager holds: %v", err)
	}
	f.assertRights(t, "the helper", helper, "edit_metadata")
	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
}

// A role given by a manager ends no later than the manager's own.
func TestGovernanceManagerGivesNoRoleThatOutlastsTheirOwn(t *testing.T) {
	f := newGovernanceAuthorityFixture(t)
	helper := insertObjectAccessTestUser(t, f.db)
	end := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("end the manager's role: %v", err)
	}
	later, sooner := end.Add(time.Hour), end.Add(-30*time.Minute)

	if _, err := f.grantRole(f.manager, helper, nil, "edit_metadata"); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("role without an end: %v, want ErrTargetValidation", err)
	}
	if _, err := f.grantRole(f.manager, helper, &later, "edit_metadata"); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("role that ends after the manager's: %v, want ErrTargetValidation", err)
	}
	role, err := f.grantRole(f.manager, helper, &sooner, "edit_metadata")
	if err != nil {
		t.Fatalf("role that ends before the manager's: %v", err)
	}
	if err := f.changeRole(f.manager, role.ID, model.GovernanceActorRoleUpdate{ValidUntil: &later}); !errors.Is(err, ErrTargetValidation) {
		t.Errorf("own grant extended past the manager's role: %v, want ErrTargetValidation", err)
	}
	if err := f.changeRole(f.manager, role.ID, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Errorf("own grant extended to the end of the manager's role: %v", err)
	}
	f.assertRights(t, "the helper", helper, "edit_metadata")
}

// A manager changes the roles they gave to others, and no other: not their
// own, not the owner's, not one somebody else gave.
func TestGovernanceManagerChangesOnlyRolesTheyGave(t *testing.T) {
	f := newGovernanceTargetFixture(t, "collection")
	helper, other := insertObjectAccessTestUser(t, f.db), insertObjectAccessTestUser(t, f.db)
	now := time.Now().UTC()
	far := now.Add(50 * 365 * 24 * time.Hour)
	end := now.Add(time.Hour)
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("end the manager's role: %v", err)
	}
	fromOwner, err := f.grantRole(f.owner, other, nil, "edit_geometry")
	if err != nil {
		t.Fatalf("role from the owner: %v", err)
	}
	sooner := end.Add(-30 * time.Minute)
	own, err := f.grantRole(f.manager, helper, &sooner, "edit_metadata")
	if err != nil {
		t.Fatalf("role from the manager: %v", err)
	}

	refused := map[string]struct {
		role   string
		change model.GovernanceActorRoleUpdate
	}{
		"own role with every right":         {f.managerRole, model.GovernanceActorRoleUpdate{Permissions: everyGovernancePermission}},
		"own role with a later end":         {f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &far}},
		"owner's role revoked":              {f.ownerRole(t), model.GovernanceActorRoleUpdate{RevokedAt: &now}},
		"owner's role with fewer rights":    {f.ownerRole(t), model.GovernanceActorRoleUpdate{Permissions: []string{"edit_metadata"}}},
		"role from the owner revoked":       {fromOwner.ID, model.GovernanceActorRoleUpdate{RevokedAt: &now}},
		"role from the owner with a right":  {fromOwner.ID, model.GovernanceActorRoleUpdate{Permissions: []string{"edit_geometry", "edit_metadata"}}},
		"own grant with a right not held":   {own.ID, model.GovernanceActorRoleUpdate{Permissions: []string{"edit_metadata", "publish"}}},
		"own grant with the managing right": {own.ID, model.GovernanceActorRoleUpdate{Permissions: []string{"edit_metadata", "manage_roles"}}},
	}
	for name, tc := range refused {
		if err := f.changeRole(f.manager, tc.role, tc.change); !errors.Is(err, ErrTargetValidation) {
			t.Errorf("%s by the manager: %v, want ErrTargetValidation", name, err)
		}
	}
	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
	f.assertRights(t, "the owner's other grantee", other, "edit_geometry")
	if !f.can(t, f.owner, "manage_roles") {
		t.Error("the owner lost the right to manage roles")
	}

	// Narrowing and ending what the manager gave stays free.
	soonest := sooner.Add(-10 * time.Minute)
	if err := f.changeRole(f.manager, own.ID, model.GovernanceActorRoleUpdate{ValidUntil: &soonest}); err != nil {
		t.Errorf("own grant shortened: %v", err)
	}
	now = time.Now().UTC()
	if err := f.changeRole(f.manager, own.ID, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Errorf("own grant revoked: %v", err)
	}
	f.assertRights(t, "the helper after the manager revoked", helper)
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Errorf("the owner revokes the manager's role: %v", err)
	}
}

// What a manager gave counts while the manager's own role does. A role the
// owner grants the manager afresh does not bring earlier grants back.
func TestGovernanceRolesGivenByAManagerEndWithTheManagersRole(t *testing.T) {
	for name, change := range map[string]func(now time.Time) model.GovernanceActorRoleUpdate{
		"role revoked": func(now time.Time) model.GovernanceActorRoleUpdate {
			return model.GovernanceActorRoleUpdate{RevokedAt: &now}
		},
		"role expired": func(now time.Time) model.GovernanceActorRoleUpdate {
			past := now.Add(-time.Minute)
			return model.GovernanceActorRoleUpdate{ValidUntil: &past}
		},
		"role without the right to manage": func(time.Time) model.GovernanceActorRoleUpdate {
			return model.GovernanceActorRoleUpdate{Permissions: []string{"edit_metadata"}}
		},
		"role without the right given": func(time.Time) model.GovernanceActorRoleUpdate {
			return model.GovernanceActorRoleUpdate{Permissions: []string{"manage_roles"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGovernanceAuthorityFixture(t)
			helper := insertObjectAccessTestUser(t, f.db)
			if _, err := f.grantRole(f.manager, helper, nil, "edit_metadata"); err != nil {
				t.Fatalf("role from the manager: %v", err)
			}
			f.assertRights(t, "the helper before", helper, "edit_metadata")

			if err := f.changeRole(f.owner, f.managerRole, change(time.Now().UTC())); err != nil {
				t.Fatalf("change the manager's role: %v", err)
			}
			f.assertRights(t, "the helper", helper)

			if name != "role revoked" {
				return
			}
			if _, err := f.grantRole(f.owner, f.manager, nil, "manage_roles", "edit_metadata"); err != nil {
				t.Fatalf("new role for the manager: %v", err)
			}
			f.assertRights(t, "the helper after the manager's new role", helper)
			if _, err := f.grantRole(f.manager, helper, nil, "edit_metadata"); err != nil {
				t.Fatalf("the manager gives the role again: %v", err)
			}
			f.assertRights(t, "the helper after the manager gave the role again", helper, "edit_metadata")
		})
	}
}

// The owner shortens the manager's role after the manager gave a role without
// an end: the stored row of the grantee ends with the manager's role.
func TestGovernanceRoleGivenByAManagerCarriesTheEndOfTheirRole(t *testing.T) {
	f := newGovernanceAuthorityFixture(t)
	helper := insertObjectAccessTestUser(t, f.db)
	if _, err := f.grantRole(f.manager, helper, nil, "edit_metadata"); err != nil {
		t.Fatalf("role from the manager: %v", err)
	}
	end := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("end the manager's role: %v", err)
	}

	row := f.derived(t, helper, f.ownerScope)
	if row == nil {
		t.Fatal("the helper has no row for the place while the manager's role is valid")
	}
	if row.ValidUntil == nil || !row.ValidUntil.Equal(end) {
		t.Errorf("the helper's row ends %v, want the end of the manager's role %v", row.ValidUntil, end)
	}
}

// A stored role that names more than its author holds gives what the author
// holds. It does not let its holder manage the scope or bind the place.
func TestGovernanceStoredRoleGivesWhatItsAuthorHolds(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t)
	helper := insertObjectAccessTestUser(t, f.db)
	if _, err := f.db.Pool.Exec(ctx, `
		INSERT INTO governance_actor_roles (scope_id, actor_type, actor_user_id, role, permissions, created_by)
		VALUES ($1, 'user', $2, 'maintainer', $3, $4)`, f.ownerScope, helper, everyGovernancePermission, f.manager); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.UpdateGovernanceScope(ctx, f.owner, f.ownerScope, model.GovernanceScopeUpdate{}); err != nil {
		t.Fatalf("derive the rights: %v", err)
	}

	f.assertRights(t, "the helper", helper, "edit_metadata")
	other := insertObjectAccessTestUser(t, f.db)
	if _, err := f.grantRole(helper, other, nil, "edit_metadata"); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("role given by the helper: %v, want ErrTargetNotFound", err)
	}
	helperScope := createGovernanceScopeFixture(t, f.db, helper, "place", f.placeID)
	if _, err := f.db.AddGovernanceScopeTargetBinding(ctx, helper, helperScope.ID, model.GovernanceScopeTargetBindingCreate{
		TargetKind: "place", TargetID: f.placeID, BindingReason: "manual_delegation", PermissionsScope: "full", Source: "owner_assignment",
	}); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("binding by the helper: %v, want ErrTargetNotFound", err)
	}
}

// A right a manager received from another manager is not theirs to pass on
// with a binding.
func TestGovernanceManagerBindingPassesOnOnlyRightsFromTheOwner(t *testing.T) {
	f := newGovernanceTargetFixture(t, "collection", "edit_metadata", "edit_geometry")
	second := insertObjectAccessTestUser(t, f.db)
	if _, err := f.grantRole(f.owner, second, nil, "manage_roles", "edit_geometry"); err != nil {
		t.Fatalf("role for the second manager: %v", err)
	}
	if _, err := f.grantRole(second, f.manager, nil, "edit_geometry"); err != nil {
		t.Fatalf("role from the second manager: %v", err)
	}
	f.assertRights(t, "the manager", f.manager, "edit_geometry", "edit_metadata", "manage_roles")
	f.bindToManagerScope(t, "full")

	f.assertRights(t, "the member", f.member, "edit_metadata")
}

// The owner of the scope gives and changes every role in it.
func TestGovernanceOwnerOfTheScopeGivesAndChangesEveryRole(t *testing.T) {
	f := newGovernanceTargetFixture(t, "collection")
	helper, second := insertObjectAccessTestUser(t, f.db), insertObjectAccessTestUser(t, f.db)
	fromManager, err := f.grantRole(f.manager, helper, nil, "edit_metadata")
	if err != nil {
		t.Fatalf("role from the manager: %v", err)
	}
	if _, err := f.grantRole(f.owner, second, nil, everyGovernancePermission...); err != nil {
		t.Fatalf("the owner gives every right: %v", err)
	}
	f.assertRights(t, "the second manager", second, everyGovernancePermission...)
	if _, err := f.grantRole(second, helper, nil, "publish"); err != nil {
		t.Errorf("the second manager gives a right they hold: %v", err)
	}
	now := time.Now().UTC()
	if err := f.changeRole(f.owner, fromManager.ID, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Errorf("the owner revokes a role the manager gave: %v", err)
	}
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{Permissions: everyGovernancePermission}); err != nil {
		t.Errorf("the owner widens the manager's role: %v", err)
	}
	later := now.Add(time.Hour)
	if err := f.changeRole(f.owner, f.ownerRole(t), model.GovernanceActorRoleUpdate{ValidUntil: &later}); err != nil {
		t.Errorf("the owner changes their own role: %v", err)
	}
	f.assertRights(t, "the helper", helper, "publish")
	f.assertRights(t, "the manager", f.manager, everyGovernancePermission...)
}

// The owner of a scope manages it at any time until it is archived: also after
// its validity period, when their own role has ended with it.
func TestGovernanceOwnerManagesTheScopeAfterItsPeriod(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceTargetFixture(t, "collection")
	helper := insertObjectAccessTestUser(t, f.db)
	if _, err := f.grantRole(f.owner, helper, nil, "edit_geometry"); err != nil {
		t.Fatalf("role from the owner: %v", err)
	}
	// The period has run out, and with it the owner's role: it carries the end
	// the scope was created with.
	for _, stmt := range []string{
		`UPDATE governance_scopes SET valid_until = NOW() - INTERVAL '1 minute' WHERE id = $1`,
		`UPDATE governance_actor_roles SET valid_until = NOW() - INTERVAL '1 minute' WHERE scope_id = $1 AND role = 'owner'`,
	} {
		if _, err := f.db.Pool.Exec(ctx, stmt, f.ownerScope); err != nil {
			t.Fatalf("end the period: %v", err)
		}
	}
	if err := f.changeScope(f.manager, model.GovernanceScopeUpdate{}); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("the manager changes the scope after its period: %v, want ErrTargetNotFound", err)
	}

	now := time.Now().UTC()
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Fatalf("the owner revokes the manager's role after the period: %v", err)
	}
	later := now.Add(time.Hour)
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ValidUntil: &later}); err != nil {
		t.Fatalf("the owner extends the period after its end: %v", err)
	}
	f.assertRights(t, "the manager after the extension", f.manager)
	f.assertRights(t, "the helper after the extension", helper, "edit_geometry")

	past := time.Now().UTC().Add(-time.Minute)
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ValidUntil: &past}); err != nil {
		t.Fatalf("the owner ends the period: %v", err)
	}
	f.assertRights(t, "the helper after the second end", helper)
	archived := time.Now().UTC()
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ArchivedAt: &archived}); err != nil {
		t.Fatalf("the owner archives the scope after its period: %v", err)
	}
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{}); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("the owner changes the archived scope: %v, want ErrTargetNotFound", err)
	}
}

// A stored state in which the role of the owner has ended leaves the scope to
// its owner: they take back roles, give new ones and archive it.
func TestGovernanceOwnerManagesTheScopeWithoutARoleOfTheirOwn(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceTargetFixture(t, "collection", "edit_metadata")
	f.bindToManagerScope(t, "full")
	helper := insertObjectAccessTestUser(t, f.db)
	if _, err := f.db.Pool.Exec(ctx, `UPDATE governance_actor_roles SET revoked_at = NOW() WHERE id = $1`, f.ownerRole(t)); err != nil {
		t.Fatalf("end the owner's role: %v", err)
	}

	if _, err := f.grantRole(f.owner, helper, nil, "edit_geometry"); err != nil {
		t.Fatalf("the owner gives a role: %v", err)
	}
	f.assertRights(t, "the helper", helper, "edit_geometry")
	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
	f.assertRights(t, "the member", f.member, "edit_metadata")

	now := time.Now().UTC()
	if err := f.changeRole(f.owner, f.managerRole, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Fatalf("the owner revokes the manager's role: %v", err)
	}
	f.assertRights(t, "the manager after the owner revoked", f.manager)
	f.assertRights(t, "the member after the owner revoked", f.member)
	if err := f.changeScope(f.owner, model.GovernanceScopeUpdate{ArchivedAt: &now}); err != nil {
		t.Fatalf("the owner archives the scope: %v", err)
	}
	f.assertRights(t, "the helper after the archiving", helper)
}
