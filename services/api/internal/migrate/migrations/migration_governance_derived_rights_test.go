package migrations_test

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Up stores the rights by the rules for the authors of roles and bindings and
// for scope periods. Down leaves the stored rights, and neither changes roles,
// bindings or scopes.
func TestMigration_GovernanceDerivedRights_UpDownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	user := func(name string) (id string) {
		t.Helper()
		suffix := uuid.NewString()[:8]
		if err := tx.QueryRow(ctx, `INSERT INTO users (username, email, registration_source) VALUES ($1, $2, 'test') RETURNING id`,
			name+"-"+suffix, name+"-"+suffix+"@test.localhost").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	scope := func(owner, window string) (id string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			INSERT INTO governance_scopes (kind, owner_scope, owner_user_id, origin_key, created_by, valid_until)
			VALUES ('user_space', 'user', $1, 'manual', $1, now() + $2::interval) RETURNING id`, owner, window).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	owner, manager, member := user("owner"), user("manager"), user("member")
	var place string
	if err := tx.QueryRow(ctx, `
		INSERT INTO target_places (owner_user_id, name, place_kind, geom, visibility, origin_key, created_by)
		VALUES ($1, 'Hut on the ridge', 'custom', ST_SetSRID(ST_MakePoint(8, 49), 4326), 'public', 'manual', $1)
		RETURNING id`, owner).Scan(&place); err != nil {
		t.Fatal(err)
	}
	role := func(scopeID, actor, grantedBy, age string, permissions ...string) {
		t.Helper()
		exec(`INSERT INTO governance_actor_roles (scope_id, actor_type, actor_user_id, role, permissions, created_by, created_at)
			VALUES ($1, 'user', $2, 'maintainer', $3, $4, now() + $5::interval)`, scopeID, actor, permissions, grantedBy, age)
	}
	bind := func(scopeID, author string) {
		t.Helper()
		exec(`INSERT INTO governance_scope_target_bindings (scope_id, target_kind, target_id, binding_reason, permissions_scope, source, created_by)
			VALUES ($1, 'place', $2, 'manual_delegation', 'full', 'owner_assignment', $3)`, scopeID, place, author)
	}
	const open, ended = "100 years", "-1 hour"
	ownerScope, laterScope, endedScope, managerScope := scope(owner, open), scope(owner, open), scope(owner, ended), scope(manager, open)
	bind(ownerScope, owner)
	role(ownerScope, manager, owner, "0", "manage_roles", "edit_metadata")
	role(ownerScope, member, manager, "0", "edit_metadata", "edit_geometry", "manage_roles")
	bind(laterScope, owner)
	role(laterScope, manager, owner, "1 minute", "publish")
	bind(endedScope, owner)
	role(endedScope, member, owner, "0", "hide_or_archive")
	bind(managerScope, manager)
	role(managerScope, member, manager, "0", "edit_metadata", "edit_geometry", "manage_roles", "publish")

	stored := func() map[string]string {
		t.Helper()
		rows, err := tx.Query(ctx, `
			SELECT actor_user_id::text || ' in ' || scope_id::text, array_to_string(permissions, ',')
			FROM governance_actor_target_projection WHERE target_id = $1`, place)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var key, permissions string
			if err := rows.Scan(&key, &permissions); err != nil {
				t.Fatal(err)
			}
			got[key] = permissions
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	source := func() (state string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			SELECT md5(
				(SELECT string_agg(s::text, ';' ORDER BY s.id) FROM governance_scopes s WHERE s.owner_user_id IN ($1, $2)) ||
				(SELECT string_agg(r::text, ';' ORDER BY r.id) FROM governance_actor_roles r WHERE r.created_by IN ($1, $2)) ||
				(SELECT string_agg(b::text, ';' ORDER BY b.id) FROM governance_scope_target_bindings b WHERE b.target_id = $3))`,
			owner, manager, place).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	up, down := readMigrationSQL(t, "*_governance_derived_rights.up.sql"), readMigrationSQL(t, "*_governance_derived_rights.down.sql")
	before := source()

	exec(up)
	wantUp := map[string]string{
		manager + " in " + ownerScope:  "edit_metadata,manage_roles",
		member + " in " + ownerScope:   "edit_metadata",
		manager + " in " + laterScope:  "publish",
		member + " in " + managerScope: "edit_metadata",
	}
	firstUp := stored()
	if !maps.Equal(firstUp, wantUp) {
		t.Errorf("up stores %v, want %v", firstUp, wantUp)
	}

	exec(down)
	if got := stored(); !maps.Equal(got, firstUp) {
		t.Errorf("down leaves %v stored, up stored %v", got, firstUp)
	}

	exec(up)
	if got := stored(); !maps.Equal(got, firstUp) {
		t.Errorf("the second up stores %v, the first stored %v", got, firstUp)
	}
	if source() != before {
		t.Error("the migration changed scopes, roles or bindings")
	}
}

// A change that is under way holds one of the tables. The migration waits for
// it, without giving up, and derives the rights once the change is done.
func TestMigration_GovernanceDerivedRights_WaitsForAChangeUnderWay(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	change, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Rollback(ctx) //nolint:errcheck
	if _, err := change.Exec(ctx, `LOCK TABLE governance_actor_roles IN ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	up := readMigrationSQL(t, "*_governance_derived_rights.up.sql")
	done := make(chan error, 1)
	go func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		_, err = tx.Exec(ctx, up)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the migration did not wait for the change (%v)", err)
	case <-time.After(1500 * time.Millisecond):
	}
	if err := change.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the migration failed after the change was done: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the migration still waits although the change is done")
	}
}
