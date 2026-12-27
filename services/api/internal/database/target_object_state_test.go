package database

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// targetObjectWriters are the functions that may insert or update places and
// regions, and those that write to a table given by name in the packages that
// know these two. Only those marked true write who sees an object or its shape:
// they have to respect the privacy zones of its owner.
var targetObjectWriters = map[string]bool{
	"internal/database/target_places_regions.go:createTargetObject":    true,
	"internal/database/target_places_regions.go:updateTargetObject":    true,
	"internal/database/target_object_state.go:makeTargetKindPrivateTx": true,
	"internal/dataimport/inserter.go:doInsert":                         true, // private, see prepareTargetImportRow

	"internal/database/target_places_regions.go:archiveTargetObject": false, // archived_at
	"internal/database/gdpr_targets.go:deleteUserTargetObjectsTx":    false, // created_by
	"internal/dataimport/engine_tables.go:resolveDeferredFKsTx":      false, // references between rows
	"internal/database/dbaccount/copy.go:CopyFrom":                   false, // no caller copies places or regions
	"internal/database/activity_details.go:UpdateLapPower":           false, // other tables
	"internal/database/gear_components.go:ApplyGearComponents":       false, // other tables
	"internal/database/health_merge.go:reconcileMeasurement":         false, // other tables
	"internal/database/health_merge.go:newHealthStatement":           false, // other tables
	"internal/database/import_jobs.go:completeImportJob":             false, // other tables
}

// The second pattern matches SQL that ends where the code adds the table name.
// The group in front tells a write from a lock, FOR UPDATE.
var (
	targetObjectWriteRe      = regexp.MustCompile(`(?i)(\bfor\s+|\bkey\s+)?\b(?:insert\s+into|update)\s+(?:only\s+)?(?:public\.)?"?target_(?:places|regions)\b`)
	targetObjectNamedWriteRe = regexp.MustCompile(`(?i)(\bfor\s+|\bkey\s+)?\b(?:insert\s+into|update)\s+(?:only\s+)?(?:%s|$)`)
)

func TestEveryWriterOfPlacesAndRegionsIsKnown(t *testing.T) {
	found := map[string]bool{}
	check := func(key string) {
		found[key] = true
		if _, ok := targetObjectWriters[key]; !ok {
			t.Errorf("%s may write places and regions; add it to targetObjectWriters, and make sure it respects privacy zones if it writes visibility, access_scope_id or geom", key)
		}
	}
	forEachTableReader(t, targetObjectWriteRe, nil, func(key string, _ bool) { check(key) })
	forEachTableReader(t, targetObjectNamedWriteRe, nil, func(key string, _ bool) {
		if strings.HasPrefix(key, "internal/database/") || strings.HasPrefix(key, "internal/dataimport/") {
			check(key)
		}
	})
	for key := range targetObjectWriters {
		if !found[key] {
			t.Errorf("%s no longer writes places or regions; remove it from targetObjectWriters", key)
		}
	}
}

// targetObjectState reads visibility and update time of an object and compares
// them with its search row.
func targetObjectState(t *testing.T, db *DB, k targetObjectKind, id string) (visibility string, updatedAt time.Time) {
	t.Helper()
	var same bool
	if err := db.Pool.QueryRow(t.Context(), `
		SELECT o.visibility, o.updated_at,
		       (p.visibility, p.updated_at) = (o.visibility, o.updated_at) AND p.access_scope_id IS NOT DISTINCT FROM o.access_scope_id
		FROM `+k.table+` o JOIN target_object_search_projection p ON p.object_kind = $1 AND p.object_id = o.id
		WHERE o.id = $2`, k.kind, id).Scan(&visibility, &updatedAt, &same); err != nil {
		t.Fatal(err)
	}
	if !same {
		t.Errorf("the search row of %s %s differs from the object", k.kind, id)
	}
	return visibility, updatedAt
}

// Both ways to take back a share reach the objects and their search rows, and
// leave objects of other shares alone.
func TestSharedObjectsTurnPrivateWithTheirScope(t *testing.T) {
	for name, takeBack := range map[string]func(context.Context, *DB, pgx.Tx, string, string) error{
		"scope revoked": func(ctx context.Context, db *DB, tx pgx.Tx, _, scopeID string) error {
			return db.demoteSharedObjectsForScopeTx(ctx, tx, scopeID)
		},
		"account deleted": func(ctx context.Context, _ *DB, tx pgx.Tx, goneID, _ string) error {
			_, err := deleteUserTargetAccessTx(ctx, tx, goneID, `false`, func(phase, msg string) { t.Errorf("%s: %s", phase, msg) })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, ownerID := segmentPRTestDB(t)
			ctx := t.Context()
			goneID, viewerID := insertObjectAccessTestUser(t, db), insertObjectAccessTestUser(t, db)
			scope := createTargetObjectAccessScope(t, db, ownerID, viewerID).ID
			other := createTargetObjectAccessScope(t, db, ownerID, viewerID).ID
			if _, err := db.Pool.Exec(ctx, `UPDATE object_access_scopes SET created_by = $2 WHERE id = $1`, scope, goneID); err != nil {
				t.Fatal(err)
			}
			ring := `[[[8,49],[8.01,49],[8.01,49.01],[8,49]]]`
			place := createTargetPlaceFixture(t, db, ownerID, "Test place", "shared", &scope, `[8,49]`)
			region := createTargetRegionFixture(t, db, ownerID, "Test region", "shared", &scope, ring)
			published := createTargetPlaceFixture(t, db, ownerID, "Published meanwhile", "shared", &scope, `[8,49]`)
			otherPlace := createTargetPlaceFixture(t, db, ownerID, "Other place", "shared", &other, `[8,49]`)
			publicRegion := createTargetRegionFixture(t, db, ownerID, "Public region", "public", nil, ring)

			// The owner publishes one of the places while the share is taken back.
			owner, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(context.Background()) //nolint:errcheck
			if _, err := owner.Exec(ctx, `UPDATE target_places SET visibility = 'public', access_scope_id = NULL WHERE id = $1`, published.ID); err != nil {
				t.Fatal(err)
			}
			if err := rebuildTargetObjectProjectionTx(ctx, owner, targetPlaces, published.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return takeBack(ctx, db, tx, goneID, scope) })
			}()
			select {
			case err := <-done:
				t.Fatalf("did not wait for the owner, error %v", err)
			case <-time.After(300 * time.Millisecond):
			}
			if err := owner.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}

			for _, c := range []struct {
				k       targetObjectKind
				id      string
				before  time.Time
				want    string
				touched bool
			}{
				{targetPlaces, place.ID, place.UpdatedAt, "private", true},
				{targetRegions, region.ID, region.UpdatedAt, "private", true},
				{targetPlaces, published.ID, published.UpdatedAt, "public", false},
				{targetPlaces, otherPlace.ID, otherPlace.UpdatedAt, "shared", false},
				{targetRegions, publicRegion.ID, publicRegion.UpdatedAt, "public", false},
			} {
				got, updatedAt := targetObjectState(t, db, c.k, c.id)
				if got != c.want || updatedAt.After(c.before) != c.touched {
					t.Errorf("%s %s: %s, updated %v; want %s, updated %v", c.k.kind, c.id, got, updatedAt.After(c.before), c.want, c.touched)
				}
			}
		})
	}
}
