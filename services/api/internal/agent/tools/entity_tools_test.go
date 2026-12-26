package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestResolveSegmentEntityQuery(t *testing.T) {
	got := resolveSegmentEntitySQL()
	filter := database.VisibleSegmentAccessForCurrentUserSQL("s")
	prefix, suffix, found := strings.Cut(got, filter)
	if !found {
		t.Fatalf("segment entity query does not use the shared account visibility filter: %s", got)
	}
	const wantPrefix = `
		SELECT s.id::text, s.name, 'segment' AS entity_type, s.sport_group, s.distance_m, s.effort_count
		FROM segments s
		WHERE s.name ILIKE $1
		  AND `
	const wantSuffix = `
		ORDER BY effort_count DESC NULLS LAST, name ASC
		LIMIT $2`
	if prefix != wantPrefix || suffix != wantSuffix {
		t.Fatalf("segment entity query has unexpected projection, filter binding, ordering, or limit: %s", got)
	}
}

func TestResolveSegmentEntityRequiresAccount(t *testing.T) {
	for _, userID := range []string{"", "  "} {
		_, err := executeResolveEntity(t.Context(), nil, userID, json.RawMessage(`{"entity_type":"segment","query":"Fixture"}`))
		if err == nil || !strings.Contains(err.Error(), "userID is required") {
			t.Fatalf("account %q: error = %v, want account requirement before database access", userID, err)
		}
	}
}

// TestResolveSegmentEntityPermittedSelections exercises the query through each
// supported pool source using only permitted, synthetic segment selections.
func TestResolveSegmentEntityPermittedSelections(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	insertUser := func() string {
		t.Helper()
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email)
			VALUES ($1, $2, $3)`, id, "entity-"+id, "entity-"+id+"@example.invalid"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := pool.Exec(context.Background(), "DELETE FROM users WHERE id = $1", id); err != nil {
				t.Errorf("delete fixture user: %v", err)
			}
		})
		return id
	}
	viewerID, ownerID := insertUser(), insertUser()
	scope, err := db.CreateObjectAccessScope(ctx, model.ObjectAccessScopeInput{
		OwnerUserID: ownerID,
		Grants: []model.ObjectAccessGrantInput{
			{PrincipalKind: "user", PrincipalUserID: &viewerID, Permission: "view"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM object_access_scopes WHERE id = $1", scope.ID); err != nil {
			t.Errorf("delete fixture scope: %v", err)
		}
	})
	prefix := "Entity " + uuid.NewString()
	var ids []string
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DELETE FROM segments WHERE id = ANY($1::uuid[])", ids); err != nil {
			t.Errorf("delete fixture segments: %v", err)
		}
	})
	for _, fixture := range []struct {
		name, owner, visibility string
		scope                   *string
		effortCount             int
	}{
		{prefix + " A public", ownerID, "public", nil, 8},
		{prefix + " B own", viewerID, "private", nil, 3},
		{prefix + " C shared", ownerID, "shared", &scope.ID, 8},
	} {
		id := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO segments
			(id, created_by, name, sport_group, segment_type, visibility, access_scope_id, effort_count)
			VALUES ($1, $2, $3, 'bike', 'standard', $4, $5, $6)`,
			id, fixture.owner, fixture.name, fixture.visibility, fixture.scope, fixture.effortCount); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	// Higher effort counts precede lower counts; names break ties.
	orderedIDs := []string{ids[0], ids[2], ids[1]}
	assertSelections := func(t *testing.T, deps *Deps) {
		t.Helper()
		for _, limit := range []int{20, 2} {
			args, err := json.Marshal(resolveEntityArgs{EntityType: "segment", Query: "  " + prefix + "  ", Limit: &limit})
			if err != nil {
				t.Fatal(err)
			}
			got, err := executeResolveEntity(ctx, deps, viewerID, args)
			if err != nil {
				t.Fatal(err)
			}
			result := got.(map[string]any)
			matches := result["matches"].([]map[string]any)
			var gotIDs []string
			for _, match := range matches {
				gotIDs = append(gotIDs, match["id"].(string))
				if match["entity_type"] != "segment" {
					t.Fatalf("unexpected entity type: %v", match["entity_type"])
				}
			}
			wantIDs := orderedIDs[:min(limit, len(orderedIDs))]
			if !slices.Equal(gotIDs, wantIDs) || result["count"] != len(wantIDs) || result["query"] != prefix {
				t.Fatalf("limit %d: result = %#v, want IDs %v and normalized query", limit, result, wantIDs)
			}
		}
	}
	// The owner pool stands in for the reader: the rule holds without
	// row-level security too.
	t.Run("without row-level security", func(t *testing.T) {
		assertSelections(t, &Deps{DB: db, Readonly: db.Pool})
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
