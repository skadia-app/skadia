package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func targetObjectsInZonesMigration(t *testing.T, direction string) string {
	t.Helper()
	files, err := filepath.Glob("../migrate/migrations/*_target_objects_in_privacy_zones." + direction + ".sql")
	if err != nil || len(files) != 1 {
		t.Fatalf("migration files: %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The migration treats existing places and regions as a zone change does.
func TestMigration_TargetObjectsInPrivacyZones_HidesExisting(t *testing.T) {
	ctx := t.Context()
	f, untouched, inactive := newSegmentZoneFixture(t), newSegmentZoneFixture(t), newSegmentZoneFixture(t)
	const cannotBeChecked = `{"type":"Point","coordinates":[8,48]}`
	places, regions := targetZoneKinds[0], targetZoneKinds[1]
	type object struct {
		kind targetZoneKind
		id   string
		want string
	}
	objects := []object{
		{places, f.mustCreateTarget(t, places, "public", placeInZone), "private"},
		{regions, f.mustCreateTarget(t, regions, "shared", regionInZone), "private"},
		{places, f.mustCreateTarget(t, places, "public", cannotBeChecked), "private"},
		{places, f.mustCreateTarget(t, places, "public", placeOffZone), "public"},
		{regions, f.mustCreateTarget(t, regions, "shared", regionOffZone), "shared"},
		{places, untouched.mustCreateTarget(t, places, "public", placeOffZone), "public"},
		{places, inactive.mustCreateTarget(t, places, "public", placeInZone), "public"},
	}
	archived := f.mustCreateTarget(t, places, "public", placeInZone)
	if err := f.db.archiveTargetObject(ctx, places.targetObjectKind, f.ownerID, archived); err != nil {
		t.Fatal(err)
	}
	f.setZone(t, true)
	untouched.setZone(t, true)
	inactive.setZone(t, false)

	tx, err := f.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	exec := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
	}
	text := func(sql string, args ...any) string {
		t.Helper()
		var got string
		if err := tx.QueryRow(ctx, sql, args...).Scan(&got); err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
		return got
	}
	// A shape that cannot be checked, as after a topology error.
	schema := "zone_targets_" + uuid.NewString()[:8]
	exec(`CREATE SCHEMA ` + schema)
	exec(`SET LOCAL search_path = ` + schema + `, public`)
	exec(`CREATE FUNCTION skadia_shape_touches(p_geom geometry, p_radius_m double precision, p_area geometry) RETURNS boolean LANGUAGE plpgsql AS $f$
		BEGIN
			IF ST_Equals(p_geom, ST_SetSRID(ST_MakePoint(8, 48), 4326)) THEN
				RAISE EXCEPTION 'forced' USING ERRCODE = 'internal_error';
			END IF;
			RETURN public.skadia_shape_touches(p_geom, p_radius_m, p_area);
		END $f$`)
	organizationPlace := text(`
		INSERT INTO target_places (lifecycle_owner_kind, lifecycle_owner_ref, name, place_kind, geom, visibility, origin_key)
		VALUES ('organization', $1, 'of an organization', 'custom', ST_SetSRID(ST_MakePoint(7, 47), 4326), 'public', 'manual')
		RETURNING id::text`, uuid.NewString())
	objects = append(objects, object{places, organizationPlace, "public"})

	const notifications = `
		SELECT COALESCE(string_agg((to_jsonb(n) - 'id' - 'user_id' - 'created_at')::text, E'\n'), '') FROM notifications n WHERE user_id = $1`
	check := func(step string) {
		t.Helper()
		for i, o := range objects {
			if got := text(`SELECT visibility || CASE WHEN visibility <> 'shared' AND access_scope_id IS NOT NULL THEN ' with scope' ELSE '' END
				FROM `+o.kind.table+` WHERE id = $1`, o.id); got != o.want {
				t.Errorf("%s: object %d is %s, want %s", step, i, got, o.want)
			}
			if o.id == organizationPlace {
				continue
			}
			if got := text(`SELECT visibility || CASE WHEN visibility <> 'shared' AND access_scope_id IS NOT NULL THEN ' with scope' ELSE '' END
				FROM target_object_search_projection WHERE object_kind = $1 AND object_id = $2`, o.kind.kind, o.id); got != o.want {
				t.Errorf("%s: search row %d is %s, want %s", step, i, got, o.want)
			}
		}
		if got := text(`SELECT visibility FROM target_places WHERE id = $1`, archived); got != "public" {
			t.Errorf("%s: archived place is %s", step, got)
		}
		for _, other := range []string{untouched.ownerID, inactive.ownerID} {
			if got := text(notifications, other); got != "" {
				t.Errorf("%s: unexpected notification %s", step, got)
			}
		}
	}

	exec(targetObjectsInZonesMigration(t, "up"))
	check("up")
	first := text(notifications, f.ownerID)

	// The same notification as from the code.
	if err := pgx.BeginFunc(ctx, tx, func(nested pgx.Tx) error {
		return notifyHiddenByZoneTx(ctx, nested, untouched.ownerID, targetObjectsHiddenNotice, 3)
	}); err != nil {
		t.Fatal(err)
	}
	if want := text(notifications, untouched.ownerID); first != want {
		t.Errorf("notification = %s\nwant %s", first, want)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM notifications WHERE user_id = $1`, untouched.ownerID); err != nil {
		t.Fatal(err)
	}

	// The area of the zones cannot be computed: all of them count as inside.
	exec(`SAVEPOINT without_area`)
	exec(`CREATE FUNCTION skadia_privacy_zones_geom(uuid) RETURNS geometry LANGUAGE plpgsql AS $f$
		BEGIN
			RAISE EXCEPTION 'forced' USING ERRCODE = 'internal_error';
		END $f$`)
	exec(targetObjectsInZonesMigration(t, "up"))
	if got := text(`SELECT string_agg(DISTINCT visibility, ',') FROM target_object_search_projection WHERE owner_user_id = ANY($1::uuid[])`,
		[]string{f.ownerID, untouched.ownerID}); got != "private" {
		t.Errorf("without the area of the zones: %s", got)
	}
	exec(`ROLLBACK TO SAVEPOINT without_area`)

	exec(targetObjectsInZonesMigration(t, "down"))
	check("down")
	exec(targetObjectsInZonesMigration(t, "up"))
	check("up again")
	if got := text(notifications, f.ownerID); got != first {
		t.Errorf("notifications after the second run = %s\nwant %s", got, first)
	}
}
