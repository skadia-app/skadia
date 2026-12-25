package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// A scope gives rights only inside its validity window, as roles and bindings
// do. Outside the window only its owner manages it, and nobody once it is
// archived.
func TestGovernanceScopeCountsOnlyInsideItsValidityWindow(t *testing.T) {
	ctx := context.Background()
	windows := map[string]struct {
		change       func() model.GovernanceScopeUpdate
		ownerManages bool
	}{
		"ended": {func() model.GovernanceScopeUpdate {
			return model.GovernanceScopeUpdate{ValidUntil: new(time.Now().UTC().Add(-time.Minute))}
		}, true},
		"not started": {func() model.GovernanceScopeUpdate {
			return model.GovernanceScopeUpdate{ValidFrom: new(time.Now().UTC().Add(time.Hour))}
		}, true},
		"archived": {func() model.GovernanceScopeUpdate {
			return model.GovernanceScopeUpdate{ArchivedAt: new(time.Now().UTC())}
		}, false},
	}
	for name, window := range windows {
		t.Run(name, func(t *testing.T) {
			f := newGovernanceAuthorityFixture(t)
			f.assertRights(t, "the manager before", f.manager, "edit_metadata", "manage_roles")

			if _, err := f.db.UpdateGovernanceScope(ctx, f.owner, f.ownerScope, window.change()); err != nil {
				t.Fatalf("UpdateGovernanceScope: %v", err)
			}

			f.assertRights(t, "the manager", f.manager)
			for who, userID := range map[string]string{"owner": f.owner, "manager": f.manager} {
				manages := userID == f.owner && window.ownerManages
				_, err := f.db.AddGovernanceActorRole(ctx, userID, f.ownerScope, model.GovernanceActorRoleCreate{
					ActorType:   "user",
					ActorUserID: &f.member,
					Role:        "maintainer",
					Permissions: []string{"edit_metadata"},
				})
				if manages && err != nil || !manages && !errors.Is(err, ErrTargetNotFound) {
					t.Errorf("role granted by the %s: %v, managing %t", who, err, manages)
				}
				_, err = f.db.UpdateGovernanceScope(ctx, userID, f.ownerScope, model.GovernanceScopeUpdate{})
				if manages && err != nil || !manages && !errors.Is(err, ErrTargetNotFound) {
					t.Errorf("scope updated by the %s: %v, managing %t", who, err, manages)
				}
			}
			f.assertRights(t, "the member", f.member)
			if !f.can(t, f.owner, "publish") {
				t.Error("the owner lost a right on their own place")
			}
		})
	}
}

// A scope with an end passes it on: stored rows end no later than the scope.
func TestGovernanceScopeEndLimitsTheStoredRows(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceAuthorityFixture(t)
	end := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if _, err := f.db.UpdateGovernanceScope(ctx, f.owner, f.ownerScope, model.GovernanceScopeUpdate{ValidUntil: &end}); err != nil {
		t.Fatalf("UpdateGovernanceScope: %v", err)
	}

	row := f.derived(t, f.manager, f.ownerScope)
	if row == nil {
		t.Fatal("the manager has no row for the place while the scope is valid")
	}
	if row.ValidUntil == nil || !row.ValidUntil.Equal(end) {
		t.Errorf("the manager's row ends %v, want the end of the scope at %v", row.ValidUntil, end)
	}
}
