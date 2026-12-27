package database

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// governanceAuthorityFixture is an object of owner, bound with every right to a
// scope of owner in which manager may manage roles and edit metadata. Manager
// has a scope of their own in which member holds a role.
type governanceAuthorityFixture struct {
	db                     *DB
	owner, manager, member string
	placeID, collectionID  string
	ownerScope             string
	ownerBinding           string
	managerRole            string
	managerScope           string
}

func newGovernanceAuthorityFixture(t *testing.T, memberPermissions ...string) governanceAuthorityFixture {
	t.Helper()
	return newGovernanceTargetFixture(t, "place", memberPermissions...)
}

// Collections let roles pass on every permission while the target remains
// user-owned, including permissions reserved to the owner of a place.
func newGovernanceTargetFixture(t *testing.T, kind string, memberPermissions ...string) governanceAuthorityFixture {
	t.Helper()
	db, owner := segmentPRTestDB(t)
	f := governanceAuthorityFixture{
		db:      db,
		owner:   owner,
		manager: insertObjectAccessTestUser(t, db),
		member:  insertObjectAccessTestUser(t, db),
	}
	switch kind {
	case "place":
		f.placeID = createTargetPlaceFixture(t, db, owner, "hut on the ridge", "public", nil, `[8,49]`).ID
	case "collection":
		f.collectionID = createTargetCollectionFixture(t, db, owner, "huts on the ridge", "public", nil).ID
	default:
		t.Fatalf("unsupported target kind %q", kind)
	}
	_, id := f.target()
	f.ownerScope = createGovernanceScopeFixture(t, db, owner, "", "").ID
	f.ownerBinding = addGovernanceBindingFixture(t, db, owner, f.ownerScope, kind, id, "full").ID
	f.managerRole = addGovernanceRoleFixture(t, db, owner, f.ownerScope, f.manager, []string{"manage_roles", "edit_metadata"}).ID
	f.managerScope = createGovernanceScopeFixture(t, db, f.manager, "", "").ID
	if len(memberPermissions) > 0 {
		addGovernanceRoleFixture(t, db, f.manager, f.managerScope, f.member, memberPermissions)
	}
	return f
}

func (f governanceAuthorityFixture) target() (string, string) {
	if f.collectionID != "" {
		return "collection", f.collectionID
	}
	return "place", f.placeID
}

// rights are the permissions the target response shows the user.
func (f governanceAuthorityFixture) rights(t *testing.T, userID string) []string {
	t.Helper()
	if f.collectionID != "" {
		collection, err := f.db.GetTargetCollection(t.Context(), userID, f.collectionID, nil, false)
		if err != nil {
			t.Fatalf("GetTargetCollection: %v", err)
		}
		return collection.EffectivePermissions
	}
	place, err := f.db.GetTargetPlace(context.Background(), userID, f.placeID, nil)
	if err != nil {
		t.Fatalf("GetTargetPlace: %v", err)
	}
	return place.EffectivePermissions
}

func (f governanceAuthorityFixture) assertRights(t *testing.T, who, userID string, want ...string) {
	t.Helper()
	got := f.rights(t, userID)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s holds %v on the target, want %v", who, got, want)
	}
}

func (f governanceAuthorityFixture) can(t *testing.T, userID, permission string) bool {
	t.Helper()
	kind, id := f.target()
	ok, err := f.db.CanEditTarget(context.Background(), userID, kind, id, permission)
	if err != nil {
		t.Fatalf("CanEditTarget %s: %v", permission, err)
	}
	return ok
}

func (f governanceAuthorityFixture) bindToManagerScope(t *testing.T, permissionsScope string) *model.GovernanceScopeTargetBinding {
	t.Helper()
	kind, id := f.target()
	return addGovernanceBindingFixture(t, f.db, f.manager, f.managerScope, kind, id, permissionsScope)
}

// derived is the stored row of the user for the target in the scope.
func (f governanceAuthorityFixture) derived(t *testing.T, userID, scopeID string) *model.GovernanceActorTarget {
	t.Helper()
	kind, id := f.target()
	rows, err := f.db.ListGovernanceEffectiveTargets(context.Background(),
		model.GovernanceActor{ActorType: "user", ActorUserID: &userID},
		model.GovernanceEffectiveTargetFilter{TargetKind: kind, TargetID: id})
	if err != nil {
		t.Fatalf("ListGovernanceEffectiveTargets: %v", err)
	}
	for i := range rows {
		if rows[i].ScopeID == scopeID {
			return &rows[i]
		}
	}
	return nil
}

var everyGovernancePermission = governanceOwnerPermissions()

// A binding made by a manager gives the roles of that scope at most what the
// owner of the object gave the manager, and never the right to manage roles.
func TestGovernanceManagerBindingIsLimitedToTheManagersRights(t *testing.T) {
	f := newGovernanceAuthorityFixture(t, everyGovernancePermission...)
	f.bindToManagerScope(t, "full")

	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
	f.assertRights(t, "the member", f.member, "edit_metadata")
	for _, permission := range []string{"edit_geometry", "publish", "hide_or_archive", "manage_roles"} {
		if f.can(t, f.member, permission) {
			t.Errorf("the member may %s through the manager's binding", permission)
		}
	}
	if !f.can(t, f.member, "edit_metadata") {
		t.Error("the member may not edit metadata, which the manager holds")
	}
	if !f.can(t, f.owner, "publish") {
		t.Error("the owner lost a right on their own place")
	}
}

// The binding of the manager is narrower than what the manager holds: the
// narrower of the two counts.
func TestGovernanceManagerBindingKeepsItsOwnPermissionsScope(t *testing.T) {
	f := newGovernanceAuthorityFixture(t, "edit_metadata", "manage_reports")
	f.bindToManagerScope(t, "reports")

	f.assertRights(t, "the member", f.member)
}

// What a manager bound stops when the owner takes the manager's role away, for
// the manager and for everyone with a role in the manager's scope.
func TestGovernanceManagerBindingEndsWithTheManagersRole(t *testing.T) {
	ctx := context.Background()
	ended := map[string]func(t *testing.T, f governanceAuthorityFixture){
		"role revoked": func(t *testing.T, f governanceAuthorityFixture) {
			now := time.Now().UTC()
			if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
				t.Fatalf("revoke the role: %v", err)
			}
		},
		"role expired": func(t *testing.T, f governanceAuthorityFixture) {
			past := time.Now().UTC().Add(-time.Minute)
			if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &past}); err != nil {
				t.Fatalf("end the role: %v", err)
			}
		},
		"role without the right to manage": func(t *testing.T, f governanceAuthorityFixture) {
			if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{Permissions: []string{"edit_metadata"}}); err != nil {
				t.Fatalf("narrow the role: %v", err)
			}
		},
		"owner binding revoked": func(t *testing.T, f governanceAuthorityFixture) {
			now := time.Now().UTC()
			if _, err := f.db.UpdateGovernanceScopeTargetBinding(ctx, f.owner, f.ownerScope, f.ownerBinding, model.GovernanceScopeTargetBindingUpdate{RevokedAt: &now}); err != nil {
				t.Fatalf("revoke the binding: %v", err)
			}
		},
		"owner scope archived": func(t *testing.T, f governanceAuthorityFixture) {
			now := time.Now().UTC()
			if _, err := f.db.UpdateGovernanceScope(ctx, f.owner, f.ownerScope, model.GovernanceScopeUpdate{ArchivedAt: &now}); err != nil {
				t.Fatalf("archive the scope: %v", err)
			}
		},
	}
	for name, end := range ended {
		t.Run(name, func(t *testing.T) {
			f := newGovernanceAuthorityFixture(t, "edit_metadata")
			f.bindToManagerScope(t, "full")
			f.assertRights(t, "the member before", f.member, "edit_metadata")

			end(t, f)

			f.assertRights(t, "the member", f.member)
			if f.can(t, f.manager, "manage_roles") {
				t.Error("the manager may still manage roles on the place")
			}
			if name != "role without the right to manage" {
				f.assertRights(t, "the manager", f.manager)
			}
			if !f.can(t, f.owner, "manage_roles") {
				t.Error("the owner lost a right on their own place")
			}
		})
	}
}

// A role with an end passes its end on: the stored row of the member ends no
// later than the manager's role, so it lapses without anything being written.
func TestGovernanceManagerBindingCarriesTheEndOfTheManagersRole(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t, "edit_metadata")
	end := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("end the role: %v", err)
	}
	f.bindToManagerScope(t, "full")

	row := f.derived(t, f.member, f.managerScope)
	if row == nil {
		t.Fatal("the member has no row for the place while the manager's role is valid")
	}
	if row.ValidUntil == nil || row.ValidUntil.After(end) {
		t.Errorf("the member's row ends %v, want no later than the manager's role at %v", row.ValidUntil, end)
	}
}

// A role the owner grants afresh does not bring an earlier binding of the
// manager back. The manager binds again; the old binding stays stored.
func TestGovernanceManagerBindingStaysEndedWhenTheRoleIsGrantedAgain(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t, "edit_metadata")
	old := f.bindToManagerScope(t, "full")
	now := time.Now().UTC()
	if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{RevokedAt: &now}); err != nil {
		t.Fatalf("revoke the role: %v", err)
	}
	addGovernanceRoleFixture(t, f.db, f.owner, f.ownerScope, f.manager, []string{"manage_roles", "edit_metadata"})

	f.assertRights(t, "the manager with the new role", f.manager, "edit_metadata", "manage_roles")
	f.assertRights(t, "the member after the new role", f.member)
	var kept int
	if err := f.db.Pool.QueryRow(ctx, `SELECT count(*) FROM governance_scope_target_bindings WHERE id = $1 AND revoked_at IS NULL`, old.ID).Scan(&kept); err != nil || kept != 1 {
		t.Errorf("the earlier binding is stored %d times (%v), want it kept unchanged", kept, err)
	}

	f.bindToManagerScope(t, "full")
	f.assertRights(t, "the member after the manager bound again", f.member, "edit_metadata")
}

// Rights that reach an account through a manager's binding do not let it bind
// the object to a further scope.
func TestGovernanceRightsFromAManagerBindingDoNotAllowBindingOn(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t, everyGovernancePermission...)
	f.bindToManagerScope(t, "full")
	memberScope := createGovernanceScopeFixture(t, f.db, f.member, "place", f.placeID)

	_, err := f.db.AddGovernanceScopeTargetBinding(ctx, f.member, memberScope.ID, model.GovernanceScopeTargetBindingCreate{
		TargetKind:       "place",
		TargetID:         f.placeID,
		BindingReason:    "manual_delegation",
		PermissionsScope: "full",
		Source:           "owner_assignment",
	})
	if !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("binding by the member: %v, want ErrTargetNotFound", err)
	}
}

// Owner and manager both bound the collection in the owner's scope. The manager's
// role ends soon; the roles of others in that scope keep their open end.
func TestGovernanceManagerBindingDoesNotShortenOwnerBindings(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceTargetFixture(t, "collection")
	end := time.Now().UTC().Add(time.Hour)
	if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("end the role: %v", err)
	}
	addGovernanceRoleFixture(t, f.db, f.owner, f.ownerScope, f.member, []string{"edit_metadata", "edit_geometry"})
	addGovernanceBindingFixture(t, f.db, f.manager, f.ownerScope, "collection", f.collectionID, "full")

	row := f.derived(t, f.member, f.ownerScope)
	if row == nil {
		t.Fatal("the member has no row for the collection in the owner's scope")
	}
	if row.ValidUntil != nil {
		t.Errorf("the member's row ends %v, want the open end of the owner's binding", row.ValidUntil)
	}
	f.assertRights(t, "the member", f.member, "edit_metadata", "edit_geometry")
}

// Owner bindings pass on every right: a manager grants a role in the owner's
// scope and binds the place to a scope of their own, and the owner keeps every
// right on the place.
func TestGovernanceOwnerBindingsAndRoleManagement(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t)
	helper := insertObjectAccessTestUser(t, f.db)

	if _, err := f.db.AddGovernanceActorRole(ctx, f.manager, f.ownerScope, model.GovernanceActorRoleCreate{
		ActorType:   "user",
		ActorUserID: &helper,
		Role:        "maintainer",
		Permissions: []string{"edit_metadata"},
	}); err != nil {
		t.Fatalf("the manager grants a role in the owner's scope: %v", err)
	}
	f.assertRights(t, "the helper", helper, "edit_metadata")
	f.assertRights(t, "the manager", f.manager, "edit_metadata", "manage_roles")
	f.bindToManagerScope(t, "metadata")
	for _, permission := range everyGovernancePermission {
		if !f.can(t, f.owner, permission) {
			t.Errorf("the owner may not %s on their own place", permission)
		}
	}
}

// A binding of the owner that is younger than the manager's binding does not
// count for it. The manager binds again.
func TestGovernanceManagerBindingRestsOnOlderOwnerBindings(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t, "edit_metadata")
	f.bindToManagerScope(t, "full")
	f.assertRights(t, "the member before", f.member, "edit_metadata")
	now := time.Now().UTC()
	if _, err := f.db.UpdateGovernanceScopeTargetBinding(ctx, f.owner, f.ownerScope, f.ownerBinding, model.GovernanceScopeTargetBindingUpdate{RevokedAt: &now}); err != nil {
		t.Fatalf("revoke the owner's binding: %v", err)
	}
	addGovernanceBindingFixture(t, f.db, f.owner, f.ownerScope, "place", f.placeID, "full")

	f.assertRights(t, "the manager with the new owner binding", f.manager, "edit_metadata", "manage_roles")
	f.assertRights(t, "the member after the new owner binding", f.member)

	f.bindToManagerScope(t, "full")
	f.assertRights(t, "the member after the manager bound again", f.member, "edit_metadata")
}

// The manager holds the right to manage roles and the right passed on from two
// roles with different ends. The stored row of the member ends with the
// earlier of the two, whichever it is.
func TestGovernanceManagerBindingEndsWithTheEarlierOfTheManagersRoles(t *testing.T) {
	ctx := context.Background()
	soon := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	later := soon.Add(time.Hour)
	for name, ends := range map[string]struct{ manageRoles, editMetadata time.Time }{
		"the right to manage roles ends first": {manageRoles: soon, editMetadata: later},
		"the right passed on ends first":       {manageRoles: later, editMetadata: soon},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGovernanceAuthorityFixture(t, "edit_metadata")
			if _, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{
				Permissions: []string{"manage_roles"},
				ValidUntil:  &ends.manageRoles,
			}); err != nil {
				t.Fatalf("narrow the manager's role: %v", err)
			}
			if _, err := f.db.AddGovernanceActorRole(ctx, f.owner, f.ownerScope, model.GovernanceActorRoleCreate{
				ActorType:   "user",
				ActorUserID: &f.manager,
				Role:        "maintainer",
				Permissions: []string{"edit_metadata"},
				ValidUntil:  &ends.editMetadata,
			}); err != nil {
				t.Fatalf("grant the second role: %v", err)
			}
			f.bindToManagerScope(t, "full")

			row := f.derived(t, f.member, f.managerScope)
			if row == nil {
				t.Fatal("the member has no row for the place while both roles of the manager are valid")
			}
			if row.ValidUntil == nil || !row.ValidUntil.Equal(soon) {
				t.Errorf("the member's row ends %v, want the earlier end %v", row.ValidUntil, soon)
			}
		})
	}
}

// A change to a scope, role or binding waits for the lock under which rights
// are derived, so that no derivation misses a change made beside it.
func TestGovernanceChangesTakeTurns(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t)
	changes := map[string]func() error{
		"scope update": func() error {
			_, err := f.db.UpdateGovernanceScope(ctx, f.owner, f.ownerScope, model.GovernanceScopeUpdate{})
			return err
		},
		"role grant": func() error {
			_, err := f.db.AddGovernanceActorRole(ctx, f.owner, f.ownerScope, model.GovernanceActorRoleCreate{
				ActorType:   "user",
				ActorUserID: &f.member,
				Role:        "maintainer",
				Permissions: []string{"edit_metadata"},
			})
			return err
		},
		"role update": func() error {
			_, err := f.db.UpdateGovernanceActorRole(ctx, f.owner, f.ownerScope, f.managerRole, model.GovernanceActorRoleUpdate{Permissions: []string{"manage_roles"}})
			return err
		},
		"binding": func() error {
			_, err := f.db.AddGovernanceScopeTargetBinding(ctx, f.manager, f.managerScope, model.GovernanceScopeTargetBindingCreate{
				TargetKind:       "place",
				TargetID:         f.placeID,
				BindingReason:    "manual_delegation",
				PermissionsScope: "metadata",
				Source:           "owner_assignment",
			})
			return err
		},
		"binding update": func() error {
			_, err := f.db.UpdateGovernanceScopeTargetBinding(ctx, f.owner, f.ownerScope, f.ownerBinding, model.GovernanceScopeTargetBindingUpdate{})
			return err
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			tx, err := f.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			if err := lockGovernanceDerivationTx(ctx, tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- change() }()
			select {
			case err := <-done:
				t.Fatalf("the change did not wait for the lock (%v)", err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the change failed after the lock was free: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the change still waits although the lock is free")
			}
		})
	}
}

// A change waits for the change before it and is then checked against the
// state that change left behind.
func TestGovernanceChangeChecksTheManagerAfterWaiting(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t)
	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lockGovernanceDerivationTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE governance_actor_roles SET revoked_at = now() WHERE id = $1`, f.managerRole); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.db.AddGovernanceActorRole(ctx, f.manager, f.ownerScope, model.GovernanceActorRoleCreate{
			ActorType:   "user",
			ActorUserID: &f.member,
			Role:        "maintainer",
			Permissions: []string{"edit_metadata"},
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the change did not wait for the lock (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrTargetNotFound) {
			t.Fatalf("role granted by a manager whose role ended meanwhile: %v, want ErrTargetNotFound", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the change still waits although the lock is free")
	}
}
