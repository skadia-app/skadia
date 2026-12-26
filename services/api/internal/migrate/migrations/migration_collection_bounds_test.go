package migrations_test

import (
	"testing"

	"github.com/google/uuid"
)

// Down builds the outlines and the index of members again, up removes both.
func TestMigration_CollectionBounds_RoundTrip(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	id := func(n int) string { return uuid.NewSHA1(uuid.NameSpaceOID, []byte{byte(n)}).String() }
	const (
		owner = iota + 1
		gone
		plain
		empty
		ofGone
		place
		privatePlace
		archivedPlace
		hiddenPlace
		removedPlace
		goneRegion
	)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	schema := "collection_bounds_" + uuid.NewString()[:8]
	exec(`CREATE SCHEMA ` + schema)
	exec(`SET LOCAL search_path = ` + schema + `, public`)
	exec(`CREATE TABLE users (id uuid PRIMARY KEY, deleted_at timestamptz)`)
	for _, table := range []string{"target_places", "target_regions"} {
		exec(`CREATE TABLE ` + table + ` (id uuid, visibility text, archived_at timestamptz, owner_user_id uuid, geom geometry)`)
	}
	exec(`CREATE TABLE target_collections (id uuid PRIMARY KEY, owner_user_id uuid)`)
	exec(`CREATE TABLE target_collection_members (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), collection_id uuid, member_kind text, member_id uuid, membership_visibility text, removed_at timestamptz)`)
	exec(`CREATE TABLE target_collection_summary_projection (collection_id uuid PRIMARY KEY, archived_at timestamptz)`)

	exec(`INSERT INTO users VALUES ($1, NULL), ($2, now())`, id(owner), id(gone))
	for _, p := range []struct {
		id              int
		visibility, lng string
		archived        bool
	}{{place, "public", "1", false}, {privatePlace, "private", "50", false}, {archivedPlace, "public", "51", true}, {hiddenPlace, "public", "52", false}, {removedPlace, "public", "53", false}} {
		exec(`INSERT INTO target_places VALUES ($1, $2, CASE WHEN $3 THEN now() END, $4, ST_SetSRID(ST_MakePoint(`+p.lng+`, 1), 4326))`, id(p.id), p.visibility, p.archived, id(owner))
	}
	exec(`INSERT INTO target_regions VALUES ($1, 'public', NULL, $2, ST_Multi(ST_MakeEnvelope(2, 2, 3, 3, 4326)))`, id(goneRegion), id(gone))
	for collection, by := range map[int]int{plain: owner, empty: owner, ofGone: gone} {
		exec(`INSERT INTO target_collections VALUES ($1, $2)`, id(collection), id(by))
		exec(`INSERT INTO target_collection_summary_projection VALUES ($1)`, id(collection))
	}
	for _, m := range []struct {
		collection int
		kind       string
		member     int
		visibility string
		removed    bool
	}{
		{plain, "place", place, "inherit_collection", false},
		{plain, "place", hiddenPlace, "owner_only", false},
		{plain, "place", removedPlace, "inherit_collection", true},
		{plain, "region", goneRegion, "inherit_collection", false},
		{empty, "place", privatePlace, "inherit_collection", false},
		{empty, "place", archivedPlace, "inherit_collection", false},
		{ofGone, "place", place, "inherit_collection", false},
		{ofGone, "region", goneRegion, "inherit_collection", false},
	} {
		exec(`INSERT INTO target_collection_members (collection_id, member_kind, member_id, membership_visibility, removed_at)
			VALUES ($1, $2, $3, $4, CASE WHEN $5 THEN now() END)`, id(m.collection), m.kind, id(m.member), m.visibility, m.removed)
	}
	exec(`INSERT INTO target_collection_members (collection_id, member_kind, membership_visibility) VALUES ($1, 'external_ref', 'public_safe')`, id(plain))

	exec(zoneMigrationSQL(t, "collection_bounds.down"))
	for collection, want := range map[int]string{plain: "POINT(1 1)", empty: "", ofGone: "POLYGON((1 1,1 3,3 3,3 1,1 1))"} {
		var got string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(ST_AsText(bounds), '') FROM target_collection_summary_projection WHERE collection_id = $1`, id(collection)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("collection %d: outline %q, want %q", collection, got, want)
		}
	}
	var entries int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM target_collection_member_reverse_index WHERE contributes_bounds`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if entries != 7 {
		t.Errorf("%d members in the index, want the 7 that are still in a collection", entries)
	}

	exec(zoneMigrationSQL(t, "collection_bounds.up"))
	var left int
	if err := tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM information_schema.columns WHERE table_schema = $1 AND column_name = 'bounds')
		     + (SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = 'target_collection_member_reverse_index')`, schema).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("up left %d of the outline column and the index behind", left)
	}
}
