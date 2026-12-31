package automation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// The preview and the comparison of rules read with the restricted database
// role, which may not read the accounts and grants that decide who sees a
// segment. A rule that names a segment gives the same result there as when it
// runs.
func TestPreviewRuleOnSegment(t *testing.T) {
	f := newSegmentRuleTest(t)
	db, ctx := f.db, f.ctx
	if err := db.OpenReadonly(ctx, testdb.ReadonlyDSN(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.ReadonlyPool.Close)
	segment, scope := f.segment(), uuid.NewString()
	activity := f.ride(segment)
	rule, err := f.create(segment)
	if err != nil {
		t.Fatal(err)
	}

	check := func(when string, matched bool) {
		t.Helper()
		matches, err := PreviewRuleMatches(ctx, &database.DB{Pool: db.ReadonlyPool}, db.PreviewSegments(nil, false), f.rider, *rule, []string{activity})
		if matched && (err != nil || len(matches) != 1) {
			t.Errorf("%s: preview %+v, error %v; want one match", when, matches, err)
		}
		if !matched && !errors.Is(err, database.ErrRuleReference) {
			t.Errorf("%s: preview %+v, error %v; want an invalid reference", when, matches, err)
		}
		result, err := SimulateSavedRules(ctx, db, f.rider, rule.ID, false, 0, 10)
		if err != nil {
			t.Errorf("%s: simulation: %v", when, err)
			return
		}
		if got, _ := json.Marshal(result["matches"]); matched != strings.Contains(string(got), activity) {
			t.Errorf("%s: simulation %s, want a match: %t", when, got, matched)
		}
		compared, err := SimulateSavedRules(ctx, db, f.rider, rule.ID, true, 0, 10)
		if err != nil {
			t.Errorf("%s: comparison: %v", when, err)
			return
		}
		if got, _ := json.Marshal(compared); matched == strings.Contains(string(got), "invalid_reference") {
			t.Errorf("%s: comparison %s, want an invalid reference: %t", when, got, !matched)
		}
	}
	check("public", true)
	f.exec(`INSERT INTO object_access_scopes (id, owner_kind, owner_user_id, scope_kind, created_by) VALUES ($1, 'user', $2, 'manual', $2)`, scope, f.owner)
	f.exec(`UPDATE segments SET visibility = 'shared', access_scope_id = $2 WHERE id = $1`, segment, scope)
	grant := func(user string) {
		f.exec(`INSERT INTO object_access_grants (id, access_scope_id, principal_kind, principal_user_id, permission) VALUES ($1, $2, 'user', $3, 'view')`, uuid.NewString(), scope, user)
	}
	other := insertAutomationTestUser(t, db, ctx)
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, other); err != nil {
			t.Error(err)
		}
	})
	grant(other)
	check("shared with others", false)
	grant(f.rider)
	check("shared with the rider", true)
	f.exec(`UPDATE users SET deleted_at = now() WHERE id = $1`, f.owner)
	check("account of the segment deleted", true)
	f.exec(`UPDATE segments SET visibility = 'private', access_scope_id = NULL WHERE id = $1`, segment)
	check("private", false)
}
