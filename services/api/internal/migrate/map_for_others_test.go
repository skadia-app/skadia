package migrate

import (
	"bytes"
	"testing"
)

// The owner's tiles stay the same through the upgrade, the way back and the
// next upgrade, and so do the owner and the grants of their function.
func TestMigration_MapForOthers_RoundTrip(t *testing.T) {
	f := mapFixtureBefore(t, "map_for_others")
	f.add("plain", f.owner, ownMapPlain, "")
	f.add("jump", f.owner, ownMapJump, "")
	type state struct {
		rights, body string
		tiles        []byte
	}
	read := func() (s state) {
		t.Helper()
		err := f.pool.QueryRow(t.Context(), `
SELECT (SELECT proowner::text || COALESCE(proacl::text, '') FROM pg_proc WHERE oid = fn),
       pg_get_functiondef(fn),
       (SELECT string_agg(heatmap_lines_mvt(z, x, y, p), '' ORDER BY p::text, z, x, y)
        FROM unnest(ARRAY[json_build_object('user_id', $1::text), json_build_object('user_id', $1::text, 'teleport_threshold_m', '1000'), '{}']) p,
             generate_series(0, 12, 4) z, LATERAL (SELECT (2 ^ z)::int n) s,
             LATERAL generate_series(floor((1.0 + 180) / 360 * n)::int, floor((1.3 + 180) / 360 * n)::int) x,
             LATERAL generate_series(floor(n * 0.494)::int, n / 2) y
        WHERE y < n)
FROM (SELECT 'public.heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure::oid fn) f`, f.owner).
			Scan(&s.rights, &s.body, &s.tiles)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	old := read()
	if len(old.tiles) == 0 {
		t.Fatal("no tile with a line")
	}
	check := func(step string, sameBody bool) {
		t.Helper()
		if now := read(); now.rights != old.rights || (now.body == old.body) != sameBody || !bytes.Equal(now.tiles, old.tiles) {
			t.Fatalf("%s: rights %v, body %v, tiles %v are as before", step, now.rights == old.rights, now.body == old.body, bytes.Equal(now.tiles, old.tiles))
		}
	}
	f.up()
	check("up", false)
	f.down()
	f.checkVersion("down", f.before)
	check("down", true)
	f.up()
	check("up again", false)
}
