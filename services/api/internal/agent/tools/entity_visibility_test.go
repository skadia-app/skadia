package tools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestResolveSegmentEntityPrivateSelections checks ordinary account isolation.
// Public and explicitly shared selections are covered separately by
// TestResolveSegmentEntityPermittedSelections.
func TestResolveSegmentEntityPrivateSelections(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	prefix := "Private selection " + uuid.NewString()
	var userIDs, segmentIDs []string
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanupCtx, "DELETE FROM segments WHERE id = ANY($1::uuid[])", segmentIDs); err != nil {
			t.Errorf("delete fixture segments: %v", err)
		}
		if _, err := pool.Exec(cleanupCtx, "DELETE FROM users WHERE id = ANY($1::uuid[])", userIDs); err != nil {
			t.Errorf("delete fixture users: %v", err)
		}
	})
	for _, suffix := range []string{" A", " B"} {
		userID := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email)
			VALUES ($1, $2, $3)`, userID, "selection-"+userID, "selection-"+userID+"@example.invalid"); err != nil {
			t.Fatal(err)
		}
		userIDs = append(userIDs, userID)
		segmentID := uuid.NewString()
		// These private segments have no access scopes, grants or associations.
		if _, err := pool.Exec(ctx, `INSERT INTO segments
			(id, created_by, name, sport_group, segment_type, visibility, access_scope_id)
			VALUES ($1, $2, $3, 'bike', 'standard', 'private', NULL)`,
			segmentID, userID, prefix+suffix); err != nil {
			t.Fatal(err)
		}
		segmentIDs = append(segmentIDs, segmentID)
	}
	args, err := json.Marshal(resolveEntityArgs{EntityType: "segment", Query: prefix})
	if err != nil {
		t.Fatal(err)
	}
	assertSelections := func(t *testing.T, deps *Deps) {
		t.Helper()
		for i, userID := range userIDs {
			got, err := executeResolveEntity(ctx, deps, userID, args)
			if err != nil {
				t.Fatal(err)
			}
			result := got.(map[string]any)
			matches := result["matches"].([]map[string]any)
			// Both names match the query. Only this account's private segment
			// belongs in the result, regardless of which pool provides it.
			if len(matches) != 1 || result["count"] != 1 || matches[0]["id"] != segmentIDs[i] {
				t.Fatalf("account %d: result = %#v, want only own segment %s", i, result, segmentIDs[i])
			}
		}
	}
	// The owner pool stands in for the reader: the rule holds without
	// row-level security too.
	t.Run("without row-level security", func(t *testing.T) {
		assertSelections(t, &Deps{DB: &database.DB{Pool: pool}, Readonly: pool})
	})
	t.Run("reader pools", func(t *testing.T) {
		readerDB := &database.DB{Pool: pool}
		if err := readerDB.OpenReadonly(ctx, testdb.ReadonlyDSN(t)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(readerDB.ReadonlyPool.Close)
		var scopesReadable, grantsReadable bool
		if err := readerDB.ReadonlyPool.QueryRow(ctx, `SELECT
			has_table_privilege(current_user, 'public.object_access_scopes', 'SELECT'),
			has_table_privilege(current_user, 'public.object_access_grants', 'SELECT')`).Scan(&scopesReadable, &grantsReadable); err != nil {
			t.Fatal(err)
		}
		if scopesReadable || grantsReadable {
			t.Fatal("reader fixture must not have direct access-control table privileges")
		}
		for _, source := range []struct {
			name string
			deps *Deps
		}{
			{"database reader", &Deps{DB: readerDB}},
			{"explicit reader", &Deps{Readonly: readerDB.ReadonlyPool}},
		} {
			t.Run(source.name, func(t *testing.T) {
				assertSelections(t, source.deps)
			})
		}
	})
}
