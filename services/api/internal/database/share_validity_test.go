package database

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/accesssql"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// shareValidityFixture holds one access scope per state a share can be in. All
// link grants use the same token hash, so that one link shows which of them it
// opens.
type shareValidityFixture struct {
	db *DB

	ownerID        string // owns most scopes and the subject of the overlay checks
	deletedOwnerID string // account marked as deleted
	viewerID       string // has the account grants
	goneViewerID   string // has a grant and is marked as deleted
	otherID        string // has grants of its own, none of the viewer's
	strangerID     string // has no grant at all

	linkHash     string
	groupRef     string
	selectorHash string
	orgRef       string

	// scopes by state, see newShareValidityFixture.
	scopes map[string]string
	// segments are shared segments of the user-owned scopes, by the same name.
	segments map[string]string
}

var shareValidityScopeNames = []string{
	"account", "link", "both", "other", "partlyRevoked", "viewerOwned", "group", "deletedGrantee",
	"deletedOwner", "revokedScope", "revokedGrants", "noGrants",
	"organization", "organizationRevoked", "organizationRevokedGrants", "organizationNoGrants",
}

func newShareValidityFixture(t *testing.T) *shareValidityFixture {
	t.Helper()
	db := &DB{Pool: testdb.Open(t)}
	suffix := uuid.NewString()[:8]
	f := &shareValidityFixture{
		db:             db,
		ownerID:        insertObjectAccessTestUser(t, db),
		deletedOwnerID: insertObjectAccessTestUser(t, db),
		viewerID:       insertObjectAccessTestUser(t, db),
		goneViewerID:   insertObjectAccessTestUser(t, db),
		otherID:        insertObjectAccessTestUser(t, db),
		strangerID:     insertObjectAccessTestUser(t, db),
		linkHash:       "sha256:share-validity-" + suffix,
		groupRef:       "group:share-validity-" + suffix,
		selectorHash:   "selector-" + suffix,
		orgRef:         "org:share-validity-" + suffix,
		scopes:         map[string]string{},
		segments:       map[string]string{},
	}

	// Every scope starts valid, so that shared segments can be created the
	// usual way. The states are set afterwards.
	userScope := func(name, ownerID string) {
		t.Helper()
		f.scopes[name] = f.queryID(t, `
			INSERT INTO object_access_scopes (owner_kind, owner_user_id, scope_kind, label, created_by, created_at)
			VALUES ('user', $1, 'mixed', $2, $1, now() - interval '1 hour')
			RETURNING id::text`, ownerID, name)
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, f.scopes[name])
		})
	}
	refScope := func(name string) {
		t.Helper()
		f.scopes[name] = f.queryID(t, `
			INSERT INTO object_access_scopes (owner_kind, owner_ref, scope_kind, label, created_at)
			VALUES ('organization', $1, 'system', $2, now() - interval '1 hour')
			RETURNING id::text`, f.orgRef, name)
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM object_access_scopes WHERE id = $1`, f.scopes[name])
		})
	}

	userScope("account", f.ownerID)
	f.userGrant(t, "account", f.viewerID)
	userScope("link", f.ownerID)
	f.linkGrant(t, "link")
	userScope("both", f.ownerID)
	f.userGrant(t, "both", f.viewerID)
	f.linkGrant(t, "both")
	userScope("other", f.ownerID)
	f.userGrant(t, "other", f.otherID)
	userScope("partlyRevoked", f.ownerID)
	revokedViewerGrant := f.userGrant(t, "partlyRevoked", f.viewerID)
	f.userGrant(t, "partlyRevoked", f.otherID)
	userScope("viewerOwned", f.viewerID)
	f.userGrant(t, "viewerOwned", f.otherID)
	userScope("group", f.ownerID)
	f.groupGrant(t, "group")
	userScope("deletedGrantee", f.ownerID)
	f.userGrant(t, "deletedGrantee", f.goneViewerID)
	userScope("deletedOwner", f.deletedOwnerID)
	f.userGrant(t, "deletedOwner", f.viewerID)
	f.linkGrant(t, "deletedOwner")
	f.groupGrant(t, "deletedOwner")
	userScope("revokedScope", f.ownerID)
	f.userGrant(t, "revokedScope", f.viewerID)
	f.linkGrant(t, "revokedScope")
	f.groupGrant(t, "revokedScope")
	userScope("revokedGrants", f.ownerID)
	revokedGrants := []string{f.userGrant(t, "revokedGrants", f.viewerID), f.linkGrant(t, "revokedGrants")}
	userScope("noGrants", f.ownerID)
	placeholderGrant := f.userGrant(t, "noGrants", f.viewerID)
	refScope("organization")
	f.userGrant(t, "organization", f.viewerID)
	f.linkGrant(t, "organization")
	refScope("organizationRevoked")
	f.userGrant(t, "organizationRevoked", f.viewerID)
	refScope("organizationRevokedGrants")
	revokedGrants = append(revokedGrants, f.userGrant(t, "organizationRevokedGrants", f.viewerID), f.linkGrant(t, "organizationRevokedGrants"))
	refScope("organizationNoGrants")

	for _, name := range shareValidityScopeNames {
		ownerID := f.ownerID
		switch name {
		case "viewerOwned":
			ownerID = f.viewerID
		case "deletedOwner":
			ownerID = f.deletedOwnerID
		case "organization", "organizationRevoked", "organizationRevokedGrants", "organizationNoGrants":
			continue
		}
		scopeID := f.scopes[name]
		segment, err := db.CreateSegment(context.Background(), ownerID, objectAccessSegmentCreate("share validity "+name, "shared", &scopeID))
		if err != nil {
			t.Fatalf("create shared segment for scope %s: %v", name, err)
		}
		f.segments[name] = segment.ID
		t.Cleanup(func() {
			_, _ = db.Pool.Exec(context.Background(), `DELETE FROM segments WHERE id = $1`, segment.ID)
		})
	}

	// The states. They are written directly, so that the segments stay shared
	// and the readers have to apply the rule themselves.
	f.exec(t, `UPDATE object_access_grants SET revoked_at = now() WHERE id = ANY($1::uuid[])`,
		append(revokedGrants, revokedViewerGrant))
	f.exec(t, `DELETE FROM object_access_grants WHERE id = $1`, placeholderGrant)
	f.exec(t, `UPDATE object_access_scopes SET revoked_at = now() WHERE id = ANY($1::uuid[])`,
		[]string{f.scopes["revokedScope"], f.scopes["organizationRevoked"]})
	f.exec(t, `UPDATE users SET deleted_at = now() - interval '31 days', is_active = false WHERE id = ANY($1::uuid[])`,
		[]string{f.deletedOwnerID, f.goneViewerID})
	return f
}

func (f *shareValidityFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.db.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("share validity fixture: %v", err)
	}
}

func (f *shareValidityFixture) queryID(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var id string
	if err := f.db.Pool.QueryRow(context.Background(), sql, args...).Scan(&id); err != nil {
		t.Fatalf("share validity fixture: %v", err)
	}
	return id
}

func (f *shareValidityFixture) userGrant(t *testing.T, scope, userID string) string {
	t.Helper()
	return f.queryID(t, `
		INSERT INTO object_access_grants (access_scope_id, principal_kind, principal_user_id, created_at)
		VALUES ($1, 'user', $2, now() - interval '1 hour')
		RETURNING id::text`, f.scopes[scope], userID)
}

func (f *shareValidityFixture) groupGrant(t *testing.T, scope string) {
	t.Helper()
	f.exec(t, `
		INSERT INTO object_access_grants (access_scope_id, principal_kind, principal_ref, principal_selector_hash, created_at)
		VALUES ($1, 'group', $2, $3, now() - interval '1 hour')`, f.scopes[scope], f.groupRef, f.selectorHash)
}

func (f *shareValidityFixture) linkGrant(t *testing.T, scope string) string {
	t.Helper()
	return f.queryID(t, `
		INSERT INTO object_access_grants (access_scope_id, principal_kind, link_token_hash, created_at)
		VALUES ($1, 'link_token', $2, now() - interval '1 hour')
		RETURNING id::text`, f.scopes[scope], f.linkHash)
}

// names turns scope IDs into the sorted names of the fixture. An ID the fixture
// does not know fails the test.
func (f *shareValidityFixture) names(t *testing.T, scopeIDs []string) []string {
	t.Helper()
	names := make([]string, 0, len(scopeIDs))
	for _, id := range scopeIDs {
		i := slices.IndexFunc(shareValidityScopeNames, func(name string) bool { return f.scopes[name] == id })
		if i < 0 {
			t.Fatalf("scope %s is not part of the fixture", id)
		}
		names = append(names, shareValidityScopeNames[i])
	}
	slices.Sort(names)
	return names
}

func sortedNames(names ...string) []string {
	sorted := append([]string{}, names...)
	slices.Sort(sorted)
	return sorted
}

func TestShareValidityResolveVisibleAccessScopes(t *testing.T) {
	f := newShareValidityFixture(t)
	matching := []model.ObjectAccessPrincipalRef{{PrincipalKind: "group", PrincipalRef: f.groupRef, PrincipalSelectorHash: f.selectorHash}}
	otherSelector := []model.ObjectAccessPrincipalRef{{PrincipalKind: "group", PrincipalRef: f.groupRef, PrincipalSelectorHash: "another selector"}}
	otherKind := []model.ObjectAccessPrincipalRef{{PrincipalKind: "team", PrincipalRef: f.groupRef, PrincipalSelectorHash: f.selectorHash}}
	incomplete := []model.ObjectAccessPrincipalRef{{PrincipalKind: "group"}}
	blankHash := "  "

	tests := []struct {
		name        string
		viewerID    string
		seesDeleted bool
		linkHash    *string
		refs        []model.ObjectAccessPrincipalRef
		want        []string
	}{
		{name: "account", viewerID: f.viewerID, want: sortedNames("account", "both", "organization")},
		{name: "account that sees deleted accounts", viewerID: f.viewerID, seesDeleted: true, want: sortedNames("account", "both", "organization", "deletedOwner")},
		{name: "link", linkHash: &f.linkHash, want: sortedNames("link", "both", "organization")},
		{name: "link that sees deleted accounts", linkHash: &f.linkHash, seesDeleted: true, want: sortedNames("link", "both", "organization", "deletedOwner")},
		{name: "account and link", viewerID: f.viewerID, linkHash: &f.linkHash, want: sortedNames("account", "link", "both", "organization")},
		{name: "other account", viewerID: f.otherID, want: sortedNames("other", "partlyRevoked", "viewerOwned")},
		{name: "other account and link", viewerID: f.otherID, linkHash: &f.linkHash, want: sortedNames("other", "partlyRevoked", "viewerOwned", "link", "both", "organization")},
		{name: "account without grants", viewerID: f.strangerID, want: []string{}},
		{name: "owner has no grant on the own scopes", viewerID: f.ownerID, want: []string{}},
		{name: "unknown link", linkHash: new("sha256:unknown-" + uuid.NewString()), want: []string{}},
		{name: "group", refs: matching, want: sortedNames("group")},
		{name: "group that sees deleted accounts", refs: matching, seesDeleted: true, want: sortedNames("group", "deletedOwner")},
		{name: "account marked as deleted", viewerID: f.goneViewerID, want: sortedNames("deletedGrantee")},
		{name: "group with another selector", refs: otherSelector, want: []string{}},
		{name: "another kind with the same reference", refs: otherKind, want: []string{}},
		{name: "account, link and group", viewerID: f.viewerID, linkHash: &f.linkHash, refs: matching, want: sortedNames("account", "link", "both", "organization", "group")},
		{name: "nobody", want: nil},
		{name: "blank link and incomplete reference", linkHash: &blankHash, refs: incomplete, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.db.ResolveVisibleAccessScopes(t.Context(), tt.viewerID, tt.seesDeleted, tt.linkHash, tt.refs)
			if err != nil {
				t.Fatalf("ResolveVisibleAccessScopes: %v", err)
			}
			if tt.want == nil {
				if got != nil {
					t.Fatalf("scopes = %v, want nil", f.names(t, got))
				}
				return
			}
			if names := f.names(t, got); !slices.Equal(names, tt.want) {
				t.Fatalf("scopes = %v, want %v", names, tt.want)
			}
		})
	}
}

// The grant check that segment and overlay readers put into their queries.
func TestShareValidityViewGrant(t *testing.T) {
	f := newShareValidityFixture(t)
	tests := []struct {
		name        string
		userID      string
		seesDeleted bool
		want        []string
	}{
		{name: "account", userID: f.viewerID, want: sortedNames("account", "both", "organization")},
		{name: "account that sees deleted accounts", userID: f.viewerID, seesDeleted: true, want: sortedNames("account", "both", "organization", "deletedOwner")},
		{name: "other account", userID: f.otherID, want: sortedNames("other", "partlyRevoked", "viewerOwned")},
		{name: "account without grants", userID: f.strangerID, want: []string{}},
		{name: "account without grants that sees deleted accounts", userID: f.strangerID, seesDeleted: true, want: []string{}},
		{name: "owner has no grant on the own scopes", userID: f.ownerID, want: []string{}},
		{name: "account marked as deleted", userID: f.goneViewerID, want: sortedNames("deletedGrantee")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, name := range shareValidityScopeNames {
				var holds bool
				if err := f.db.Pool.QueryRow(t.Context(), `SELECT `+accesssql.ViewGrantSQL("$1", "$2", "$3::boolean"),
					f.scopes[name], tt.userID, tt.seesDeleted).Scan(&holds); err != nil {
					t.Fatalf("view grant on scope %s: %v", name, err)
				}
				if holds {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("scopes with a grant = %v, want %v", got, tt.want)
			}
		})
	}
}

// The same rule as it reaches the readers of shared segments.
func TestShareValiditySegmentReaders(t *testing.T) {
	f := newShareValidityFixture(t)
	linkScopes, err := f.db.ResolveVisibleAccessScopes(t.Context(), "", false, &f.linkHash, nil)
	if err != nil {
		t.Fatalf("ResolveVisibleAccessScopes: %v", err)
	}
	tests := []struct {
		name   string
		userID string
		admin  bool
		scopes []string
		want   []string
	}{
		{name: "account", userID: f.viewerID, want: sortedNames("account", "both", "viewerOwned")},
		{name: "other account", userID: f.otherID, want: sortedNames("other", "partlyRevoked", "viewerOwned")},
		{name: "account without grants", userID: f.strangerID, want: []string{}},
		{name: "link", scopes: linkScopes, want: sortedNames("link", "both")},
		{name: "account and link", userID: f.viewerID, scopes: linkScopes, want: sortedNames("account", "link", "both", "viewerOwned")},
		{name: "owner", userID: f.ownerID, want: sortedNames("account", "link", "both", "other", "partlyRevoked", "group", "deletedGrantee", "revokedScope", "revokedGrants", "noGrants")},
		{name: "administrator", userID: f.strangerID, admin: true, want: sortedNames("account", "link", "both", "other", "partlyRevoked", "viewerOwned", "group", "deletedGrantee", "deletedOwner", "revokedScope", "revokedGrants", "noGrants")},
	}
	segmentIDs := make([]string, 0, len(f.segments))
	for _, id := range f.segments {
		segmentIDs = append(segmentIDs, id)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listed, err := f.db.ListSegments(t.Context(), model.ListSegmentsParams{
				Limit: -1, VisibilityFilter: "shared", UserID: tt.userID, IsAdmin: tt.admin, VisibleAccessScopeIDs: tt.scopes,
			})
			if err != nil {
				t.Fatalf("ListSegments: %v", err)
			}
			exported, err := f.db.GetSegmentsForExportWithAccess(t.Context(), segmentIDs, tt.userID, tt.admin, tt.scopes)
			if err != nil {
				t.Fatalf("GetSegmentsForExportWithAccess: %v", err)
			}
			for reader, segments := range map[string][]model.Segment{"list": listed.Segments, "export": exported} {
				got := []string{}
				for name, id := range f.segments {
					if objectAccessSegmentListContains(segments, id) {
						got = append(got, name)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, tt.want) {
					t.Errorf("%s: segments = %v, want %v", reader, got, tt.want)
				}
			}
		})
	}
}

// What an account may attach to an object when it shares it.
func TestShareValidityScopeForShare(t *testing.T) {
	f := newShareValidityFixture(t)
	tests := []struct {
		name    string
		ownerID string
		want    []string
	}{
		{name: "owner", ownerID: f.ownerID, want: sortedNames("account", "link", "both", "other", "partlyRevoked", "group", "deletedGrantee")},
		{name: "account with a grant", ownerID: f.viewerID, want: sortedNames("viewerOwned")},
		{name: "account marked as deleted", ownerID: f.deletedOwnerID, want: sortedNames("deletedOwner")},
		{name: "account without grants", ownerID: f.strangerID, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			viaTargetOwner := []string{}
			for _, name := range shareValidityScopeNames {
				err := f.db.ValidateObjectAccessScopeForShare(t.Context(), f.scopes[name], tt.ownerID)
				if err == nil {
					got = append(got, name)
				} else if !errors.Is(err, ErrObjectAccessNotFound) {
					t.Fatalf("ValidateObjectAccessScopeForShare(%s): %v", name, err)
				}
				err = f.db.ValidateObjectAccessScopeForTargetOwner(t.Context(), f.scopes[name], "user", tt.ownerID, "")
				if err == nil {
					viaTargetOwner = append(viaTargetOwner, name)
				} else if !errors.Is(err, ErrObjectAccessNotFound) {
					t.Fatalf("ValidateObjectAccessScopeForTargetOwner(%s): %v", name, err)
				}
			}
			slices.Sort(got)
			slices.Sort(viaTargetOwner)
			if !slices.Equal(got, tt.want) {
				t.Errorf("valid scopes = %v, want %v", got, tt.want)
			}
			if !slices.Equal(viaTargetOwner, tt.want) {
				t.Errorf("valid scopes for a user as target owner = %v, want %v", viaTargetOwner, tt.want)
			}
		})
	}
}

func TestShareValidityScopeForTargetOwnerByReference(t *testing.T) {
	f := newShareValidityFixture(t)
	tests := []struct {
		name      string
		ownerKind string
		ownerRef  string
		want      []string
	}{
		{name: "organization", ownerKind: "organization", ownerRef: f.orgRef, want: sortedNames("organization")},
		{name: "another organization", ownerKind: "organization", ownerRef: f.orgRef + "-other", want: []string{}},
		{name: "another kind with the same reference", ownerKind: "system", ownerRef: f.orgRef, want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, name := range shareValidityScopeNames {
				err := f.db.ValidateObjectAccessScopeForTargetOwner(t.Context(), f.scopes[name], tt.ownerKind, "", tt.ownerRef)
				if err == nil {
					got = append(got, name)
				} else if !errors.Is(err, ErrObjectAccessNotFound) {
					t.Fatalf("ValidateObjectAccessScopeForTargetOwner(%s): %v", name, err)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("valid scopes = %v, want %v", got, tt.want)
			}
		})
	}
}

// What an account may attach to something it writes about the object of
// another account.
func TestShareValidityScopeForOverlaySubject(t *testing.T) {
	f := newShareValidityFixture(t)
	tests := []struct {
		name    string
		actorID string
		subject string // segment of the fixture; its creator owns the subject
		want    []string
	}{
		{name: "owner of the subject", actorID: f.ownerID, subject: "account", want: sortedNames("account", "link", "both", "other", "partlyRevoked", "group", "deletedGrantee")},
		{name: "account with a grant", actorID: f.viewerID, subject: "account", want: sortedNames("account", "both", "viewerOwned")},
		{name: "other account", actorID: f.otherID, subject: "account", want: sortedNames("other", "partlyRevoked")},
		{name: "account without grants", actorID: f.strangerID, subject: "account", want: []string{}},
		{name: "account with a grant, subject of an account marked as deleted", actorID: f.viewerID, subject: "deletedOwner", want: sortedNames("viewerOwned")},
		{name: "account marked as deleted on its own subject", actorID: f.deletedOwnerID, subject: "deletedOwner", want: []string{}},
		{name: "other account on a subject of the account that granted it", actorID: f.otherID, subject: "viewerOwned", want: sortedNames("viewerOwned")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, name := range shareValidityScopeNames {
				scopeID := f.scopes[name]
				err := f.db.validateTargetOverlayAccessScopeForSubject(t.Context(), tt.actorID, "course", f.segments[tt.subject], "shared", &scopeID)
				if err == nil {
					got = append(got, name)
				} else if !errors.Is(err, ErrTargetOverlayValidation) {
					t.Fatalf("validateTargetOverlayAccessScopeForSubject(%s): %v", name, err)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("valid scopes = %v, want %v", got, tt.want)
			}
		})
	}
}

// Shared objects of a scope fall back to private with its last grant, not
// before.
func TestShareValidityRevokingGrantsDemotesWithTheLastOne(t *testing.T) {
	f := newShareValidityFixture(t)
	ctx := t.Context()
	grants := func(scope string) []string {
		t.Helper()
		rows, err := f.db.Pool.Query(ctx, `
			SELECT id::text FROM object_access_grants
			WHERE access_scope_id = $1 AND revoked_at IS NULL
			ORDER BY principal_kind DESC`, f.scopes[scope])
		if err != nil {
			t.Fatalf("list grants: %v", err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan grant: %v", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("list grants: %v", err)
		}
		return ids
	}
	visibility := func(scope string) string {
		t.Helper()
		var visibility string
		if err := f.db.Pool.QueryRow(ctx, `SELECT visibility FROM segments WHERE id = $1`, f.segments[scope]).Scan(&visibility); err != nil {
			t.Fatalf("read segment: %v", err)
		}
		return visibility
	}

	both := grants("both")
	if len(both) != 2 {
		t.Fatalf("grants of the scope = %d, want 2", len(both))
	}
	if err := f.db.RevokeObjectAccessGrants(ctx, f.scopes["both"], f.ownerID, both[:1]); err != nil {
		t.Fatalf("revoke the first grant: %v", err)
	}
	if got := visibility("both"); got != "shared" {
		t.Fatalf("visibility with one grant left = %s, want shared", got)
	}
	if err := f.db.RevokeObjectAccessGrants(ctx, f.scopes["both"], f.ownerID, both[1:]); err != nil {
		t.Fatalf("revoke the last grant: %v", err)
	}
	if got := visibility("both"); got != "private" {
		t.Fatalf("visibility without a grant = %s, want private", got)
	}

	// A grant that was revoked before does not keep the segment shared.
	partly := grants("partlyRevoked")
	if len(partly) != 1 {
		t.Fatalf("grants left in the partly revoked scope = %d, want 1", len(partly))
	}
	if err := f.db.RevokeObjectAccessGrants(ctx, f.scopes["partlyRevoked"], f.ownerID, partly); err != nil {
		t.Fatalf("revoke the remaining grant: %v", err)
	}
	if got := visibility("partlyRevoked"); got != "private" {
		t.Fatalf("visibility without a grant = %s, want private", got)
	}
}
