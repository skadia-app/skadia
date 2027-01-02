package migrate

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// ownMapFixture is a database before the migration, with activities whose map
// lines an earlier version stored.
type ownMapFixture struct {
	*testing.T
	pool      *pgxpool.Pool
	db        *database.DB
	migration embeddedMigration
	before    int64
	owner     string
	ids       map[string]string
}

func newOwnMapFixture(t *testing.T) *ownMapFixture {
	t.Helper()
	return mapFixtureBefore(t, "own_map_full_tracks")
}

func mapFixtureBefore(t *testing.T, topic string) *ownMapFixture {
	t.Helper()
	pool, m := databaseBefore(t, topic)
	before, err := ReadSchemaVersion(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	f := &ownMapFixture{T: t, pool: pool, db: &database.DB{Pool: pool}, migration: m, before: before, ids: map[string]string{}}
	f.owner = f.account()
	return f
}

func (f *ownMapFixture) account() string {
	f.Helper()
	id := uuid.NewString()
	execRuleSQL(f.T, f.pool, `INSERT INTO users (id, username, registration_source) VALUES ($1, $2, 'test')`, id, "rider-"+id[:8])
	return id
}

// The tracks of the activities. Every one starts at longitude 1 and goes east
// in steps of about 1.1 km, on a latitude of its own. The zone lies around
// longitude 1.02.
const (
	ownMapPlain = "1 %[1]d, 1.01 %[1]d, 1.02 %[1]d, 1.03 %[1]d, 1.04 %[1]d"
	ownMapJump  = "1 %[1]d, 1.01 %[1]d, 1.018 %[1]d, 1.2 %[1]d, 1.21 %[1]d"
	ownMapZone  = "ST_MakeEnvelope(1.015, -80, 1.025, 80, 4326)"
	ownMapAll   = "ST_MakeEnvelope(0, -80, 2, 80, 4326)"
)

// add stores an activity with the track points and with the lines that an
// earlier version drew for the zone. Without a zone nothing is masked.
func (f *ownMapFixture) add(name, owner, points, zone string) string {
	f.Helper()
	id := uuid.NewString()
	f.ids[name] = id
	track := fmt.Sprintf("LINESTRING("+points+")", len(f.ids))
	execRuleSQL(f.T, f.pool, `INSERT INTO activities (id, user_id, sport_type, sub_type, started_at, has_gps)
		VALUES ($1, $2, 'cycling', 'road', '2026-05-04 10:00+00', true)`, id, owner)
	mask := "NULL"
	if zone != "" {
		mask = "skadia_privacy_mask_track(g, " + zone + ")"
	}
	execRuleSQL(f.T, f.pool, `INSERT INTO activity_tracks (activity_id, track_full, track_simplified, track_public, bbox, point_count)
		SELECT $1, g, g, `+mask+`, ST_Envelope(ST_Expand(g, 0.0001)), ST_NPoints(g) FROM ST_GeomFromText($2, 4326) g`, id, track)
	f.storeOldLines(id)
	return id
}

func (f *ownMapFixture) storeOldLines(id string) {
	f.Helper()
	execRuleSQL(f.T, f.pool, `INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
		SELECT a.user_id, a.id, a.sport_type, a.sub_type, l, ST_Transform(l, 3857), a.started_at::date
		FROM activities a JOIN activity_tracks t ON t.activity_id = a.id
		CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) l
		WHERE a.id = $1`, id)
}

func (f *ownMapFixture) group(primary, second string) {
	f.Helper()
	execRuleSQL(f.T, f.pool, `WITH g AS (INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice)
			VALUES ($1, $2, 'user') RETURNING id)
		INSERT INTO recording_group_members (group_id, activity_id) SELECT g.id, m FROM g, unnest(ARRAY[$2, $3]::uuid[]) m`,
		f.owner, f.ids[primary], f.ids[second])
}

// rows returns the stored rows of the activities by name, without their ids.
func (f *ownMapFixture) rows() map[string][]string {
	f.Helper()
	return f.collect(`SELECT activity_id::text, concat_ws(' ', user_id, sport_type, sub_type, activity_date, ST_AsEWKT(geom),
		ST_Equals(geom_3857, ST_Transform(geom, 3857))) FROM heatmap_lines ORDER BY activity_id, id`)
}

func (f *ownMapFixture) rowIDs() map[string][]string {
	f.Helper()
	return f.collect(`SELECT activity_id::text, id::text FROM heatmap_lines ORDER BY activity_id, id`)
}

func (f *ownMapFixture) collect(query string) map[string][]string {
	f.Helper()
	rows, err := f.pool.Query(f.Context(), query)
	if err != nil {
		f.Fatal(err)
	}
	names := map[string]string{}
	for name, id := range f.ids {
		names[id] = name
	}
	all := map[string][]string{}
	var id, row string
	if _, err := pgx.ForEachRow(rows, []any{&id, &row}, func() error {
		all[names[id]] = append(all[names[id]], row)
		return nil
	}); err != nil {
		f.Fatal(err)
	}
	return all
}

// lines returns the lines of an activity as text.
func (f *ownMapFixture) lines(name string) string {
	f.Helper()
	var lines string
	if err := f.pool.QueryRow(f.Context(), `SELECT COALESCE(string_agg(ST_AsText(geom), ' ' ORDER BY id), '')
		FROM heatmap_lines WHERE activity_id = $1`, f.ids[name]).Scan(&lines); err != nil {
		f.Fatal(err)
	}
	return lines
}

func (f *ownMapFixture) checkVersion(step string, want int64) {
	f.Helper()
	var version int64
	var clean bool
	if err := f.pool.QueryRow(f.Context(), `SELECT max(version), count(*) = 1 AND NOT bool_or(dirty) FROM schema_migrations`).Scan(&version, &clean); err != nil {
		f.Fatal(err)
	}
	if version != want || !clean {
		f.Fatalf("%s: version %d, clean %t; want %d, true", step, version, clean, want)
	}
}

func (f *ownMapFixture) up() {
	f.Helper()
	if err := applyPendingMigration(f.Context(), f.pool, f.migration); err != nil {
		f.Fatal(err)
	}
	f.checkVersion("up", f.migration.version)
}

// down runs the way back in one transaction, as the version is stored.
func (f *ownMapFixture) down() {
	f.Helper()
	sql, err := os.ReadFile(filepath.Join("migrations", strings.TrimSuffix(f.migration.name, ".up.sql")+".down.sql"))
	if err != nil {
		f.Fatal(err)
	}
	if err := pgx.BeginFunc(f.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.Context(), string(sql)); err != nil {
			return err
		}
		_, err := tx.Exec(f.Context(), `UPDATE schema_migrations SET version = $1`, f.before)
		return err
	}); err != nil {
		f.Fatal(err)
	}
}

func (f *ownMapFixture) cached() (n int) {
	f.Helper()
	if err := f.pool.QueryRow(f.Context(), `SELECT count(*) FROM terra_incognita_cache`).Scan(&n); err != nil {
		f.Fatal(err)
	}
	return n
}

func (f *ownMapFixture) seedCache(owners ...string) {
	f.Helper()
	for _, owner := range owners {
		execRuleSQL(f.T, f.pool, `INSERT INTO terra_incognita_cache (user_id, radius_m, rings)
			VALUES ($1, 100, '{}')`, owner)
	}
}

func TestMigration_OwnMapFullTracks_RoundTrip(t *testing.T) {
	f := newOwnMapFixture(t)
	exec := func(sql string, args ...any) { t.Helper(); execRuleSQL(t, f.pool, sql, args...) }
	other := f.account()

	f.add("plain", f.owner, ownMapPlain, "")
	f.add("clipped", f.owner, ownMapPlain, ownMapZone)
	f.add("hidden", other, ownMapPlain, ownMapAll)
	// The job of a deleted zone stopped after the mask and before the lines.
	f.add("stale", f.owner, ownMapPlain, ownMapZone)
	exec(`UPDATE activity_tracks SET track_public = NULL WHERE activity_id = $1`, f.ids["stale"])
	f.add("jump in the zone", f.owner, ownMapJump, ownMapZone)
	f.add("primary", f.owner, ownMapPlain, ownMapZone)
	f.add("secondary with lines", f.owner, ownMapPlain, ownMapZone)
	f.group("primary", "secondary with lines")
	f.add("primary 2", f.owner, ownMapPlain, "")
	f.add("secondary without lines", f.owner, ownMapPlain, ownMapAll)
	f.group("primary 2", "secondary without lines")
	f.add("multisport", f.owner, ownMapPlain, ownMapZone)
	f.add("leg", f.owner, ownMapPlain, ownMapAll)
	exec(`UPDATE activities SET parent_id = $1, sport_type = 'running', sub_type = NULL WHERE id = $2`, f.ids["multisport"], f.ids["leg"])
	f.add("excluded", f.owner, ownMapPlain, ownMapAll)
	exec(`UPDATE activities SET exclude_from_heatmap = true WHERE id = $1`, f.ids["excluded"])
	f.add("virtual", f.owner, ownMapPlain, ownMapAll)
	exec(`UPDATE activities SET is_virtual = true WHERE id = $1`, f.ids["virtual"])
	f.add("map hidden from others", f.owner, ownMapPlain, ownMapAll)
	exec(`UPDATE activities SET hide_map = true WHERE id = $1`, f.ids["map hidden from others"])
	f.add("no stored track", f.owner, ownMapPlain, ownMapZone)
	exec(`DELETE FROM activity_tracks WHERE activity_id = $1`, f.ids["no stored track"])
	f.add("empty stored track", f.owner, ownMapPlain, ownMapZone)
	exec(`UPDATE activity_tracks SET track_full = NULL, track_public = NULL WHERE activity_id = $1`, f.ids["empty stored track"])

	lat := map[string]int{}
	for name, id := range f.ids {
		var n int
		if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE((SELECT ST_Y(ST_StartPoint(track_full))::int FROM activity_tracks WHERE activity_id = $1), 0)`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		lat[name] = n
	}
	full := func(name string) string {
		return strings.ReplaceAll(fmt.Sprintf("LINESTRING("+ownMapPlain+")", lat[name]), ", ", ",")
	}
	untouched := []string{"plain", "primary 2", "no stored track", "empty stored track"}
	empty := []string{"secondary without lines", "excluded", "virtual"}
	drawn := []string{"plain", "clipped", "hidden", "stale", "primary", "secondary with lines", "primary 2", "multisport", "leg", "map hidden from others"}
	old, oldIDs := f.rows(), f.rowIDs()
	if f.lines("clipped") == full("clipped") || f.lines("stale") == full("stale") || f.lines("hidden") != "" {
		t.Fatalf("the earlier version did not clip the lines: %v", old)
	}
	f.seedCache(f.owner, other)

	f.up()
	check := func(step string) {
		t.Helper()
		for _, name := range drawn {
			if got := f.lines(name); got != full(name) {
				t.Errorf("%s: %s has lines %q, want %q", step, name, got, full(name))
			}
		}
		n := lat["jump in the zone"]
		if got, want := f.lines("jump in the zone"), fmt.Sprintf("LINESTRING(1 %[1]d,1.01 %[1]d,1.018 %[1]d) LINESTRING(1.2 %[1]d,1.21 %[1]d)", n); got != want {
			t.Errorf("%s: the jump has lines %q, want %q", step, got, want)
		}
		for _, name := range empty {
			if got := f.lines(name); got != "" {
				t.Errorf("%s: %s has lines %q", step, name, got)
			}
		}
		if n := f.cached(); n != 0 {
			t.Errorf("%s: %d explored areas are still stored", step, n)
		}
	}
	check("up")
	upRows, upIDs := f.rows(), f.rowIDs()
	for _, name := range untouched {
		if !slices.Equal(upRows[name], old[name]) || !slices.Equal(upIDs[name], oldIDs[name]) || len(old[name]) == 0 {
			t.Errorf("%s was written again: %v, before %v", name, upRows[name], old[name])
		}
	}

	// The application stores the same rows. By its later rule it also keeps
	// those of an excluded recording. Secondary ones stay out of this check.
	for name, id := range f.ids {
		if strings.HasPrefix(name, "secondary") || strings.HasSuffix(name, "stored track") {
			continue
		}
		owner := f.owner
		if name == "hidden" {
			owner = other
		}
		if err := f.db.RebuildActivityHeatmapAtomic(t.Context(), owner, id); err != nil {
			t.Fatal(err)
		}
	}
	if f.lines("excluded") != full("excluded") {
		t.Errorf("the application stores %q for the excluded recording", f.lines("excluded"))
	}
	upRows["excluded"] = f.rows()["excluded"]
	if got := f.rows(); !maps.EqualFunc(got, upRows, slices.Equal) {
		t.Errorf("the application stores other rows:\n%v\nmigration:\n%v", got, upRows)
	}

	// An earlier version draws the masked track, also of an activity stored
	// after the upgrade. The secondary recording keeps the lines it had.
	f.add("later", f.owner, ownMapPlain, ownMapZone)
	lat["later"] = len(f.ids)
	exec(`DELETE FROM heatmap_lines WHERE activity_id = $1`, f.ids["later"])
	if err := f.db.RebuildActivityHeatmapAtomic(t.Context(), f.owner, f.ids["later"]); err != nil {
		t.Fatal(err)
	}
	if f.lines("later") != full("later") {
		t.Fatalf("later: %q", f.lines("later"))
	}
	f.seedCache(f.owner)
	f.down()
	if n := f.cached(); n != 0 {
		t.Errorf("down: %d explored areas are still stored", n)
	}
	downRows := f.rows()
	for name := range f.ids {
		want := old[name]
		switch name {
		case "stale": // no mask is stored any more
			want = upRows[name]
		case "later":
			want = f.maskedRows(name)
		}
		if !slices.Equal(downRows[name], want) {
			t.Errorf("down: %s has %v, want %v", name, downRows[name], want)
		}
	}

	drawn = append(drawn, "later")
	f.up()
	check("up again")
}

// maskedRows are the rows an earlier version stores for the activity.
func (f *ownMapFixture) maskedRows(name string) []string {
	f.Helper()
	execRuleSQL(f.T, f.pool, `DELETE FROM heatmap_lines WHERE activity_id = $1`, f.ids[name])
	f.storeOldLines(f.ids[name])
	return f.rows()[name]
}

// Another session holds the lines, the activity or the account for longer than
// the migration waits. It then leaves the lines, the explored area and a clean
// version behind, and the next start needs no repair.
func TestMigration_OwnMapFullTracks_Held(t *testing.T) {
	ctx := t.Context()
	f := newOwnMapFixture(t)
	id := f.add("clipped", f.owner, ownMapPlain, ownMapZone)
	f.add("hidden", f.owner, ownMapPlain, ownMapAll)
	f.seedCache(f.owner)
	old, oldIDs := f.rows(), f.rowIDs()

	up, err := migrationFS.ReadFile("migrations/" + f.migration.name)
	if err != nil {
		t.Fatal(err)
	}
	const wait = "SET LOCAL lock_timeout = '3s';"
	if strings.Count(string(up), wait) != 1 {
		t.Fatalf("the migration must limit its lock wait with %q", wait)
	}
	// All attempts fail here, so a shorter wait only saves time.
	short := strings.Replace(string(up), wait, "SET LOCAL lock_timeout = '100ms';", 1)
	for _, held := range []struct{ name, sql string }{
		{"lines", `LOCK TABLE heatmap_lines IN ROW EXCLUSIVE MODE`},
		{"activity", `SELECT FROM activities WHERE id = '` + id + `' FOR UPDATE`},
		{"account", `SELECT FROM users WHERE id = '` + f.owner + `' FOR UPDATE`},
		{"explored area", `SELECT FROM terra_incognita_cache FOR UPDATE`},
	} {
		holder, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, holder, held.sql)
		err = applyMigration(ctx, f.pool, f.migration, short)
		if rollback := holder.Rollback(context.WithoutCancel(ctx)); rollback != nil {
			t.Fatal(rollback)
		}
		if err == nil || !strings.Contains(err.Error(), "start again when that session has finished") {
			t.Fatalf("%s held: %v, want the advice to start again", held.name, err)
		}
		f.checkVersion(held.name+" held", f.before)
		if !maps.EqualFunc(f.rows(), old, slices.Equal) || !maps.EqualFunc(f.rowIDs(), oldIDs, slices.Equal) || f.cached() != 1 {
			t.Fatalf("%s held: the failed attempt changed the lines or the explored area", held.name)
		}
	}
	// A session that only reads, such as a backup, does not hold it up.
	reader, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	execRuleSQL(t, reader, `LOCK TABLE heatmap_lines, activity_tracks, activities, users, terra_incognita_cache IN ACCESS SHARE MODE`)
	f.up()
	if !strings.Contains(f.lines("clipped"), "1.02 ") || f.lines("hidden") == "" || f.cached() != 0 {
		t.Errorf("next attempt: %v, %d explored areas", f.rows(), f.cached())
	}
}

// waitBlocked waits until a session waits for the one of tx.
func (f *ownMapFixture) waitBlocked(tx pgx.Tx) {
	f.Helper()
	pid := tx.Conn().PgConn().PID()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var blocked bool
		if err := f.pool.QueryRow(f.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, int32(pid)).Scan(&blocked); err != nil { //nolint:gosec // process ids fit
			f.Fatal(err)
		}
		if blocked {
			return
		}
		if time.Now().After(deadline) {
			f.Fatal("nothing waits for the session")
		}
	}
}

// Another process writes or deletes the same activity, or deletes the account,
// while the migration runs. Whoever comes first, both succeed, and a remaining
// activity has one set of lines.
func TestMigration_OwnMapFullTracks_Concurrent(t *testing.T) {
	ctx := t.Context()
	f := newOwnMapFixture(t)
	up, err := migrationFS.ReadFile("migrations/" + f.migration.name)
	if err != nil {
		t.Fatal(err)
	}
	// The current code deletes, which also uses tables of later migrations.
	for _, topic := range []string{"deleted_recordings", "garmin_connections", "garmin_fetch", "garmin_health", "garmin_day_requests"} {
		later, err := fs.Glob(migrationFS, "migrations/*_"+topic+".up.sql")
		if err != nil || len(later) != 1 {
			t.Fatalf("migration %s: %v, %v", topic, later, err)
		}
		raw, err := migrationFS.ReadFile(later[0])
		if err != nil {
			t.Fatal(err)
		}
		execRuleSQL(t, f.pool, string(raw))
	}
	actions := map[string]struct {
		remains bool
		run     func(owner, id string) error
	}{
		"writer":   {true, func(owner, id string) error { return f.db.RebuildActivityHeatmapAtomic(ctx, owner, id) }},
		"deletion": {false, func(owner, id string) error { return f.db.DeleteActivity(ctx, owner, id) }},
		"account": {false, func(owner, _ string) error {
			return f.db.DeleteUserData(ctx, owner, nil)
		}},
	}
	for name, action := range actions {
		for _, first := range []string{"migration", "other"} {
			t.Run(name+", "+first+" first", func(t *testing.T) {
				f := *f
				f.T = t
				execRuleSQL(t, f.pool, `UPDATE schema_migrations SET version = $1`, f.before)
				owner := f.account()
				key := name + first
				id := f.add(key, owner, ownMapPlain, ownMapZone)
				f.add(key+" second", owner, ownMapPlain, ownMapAll)
				if name == "account" {
					execRuleSQL(t, f.pool, `UPDATE users SET deleted_at = now() - interval '31 days' WHERE id = $1`, owner)
				}
				done := make(chan error, 2)
				run := map[string]func(){
					"migration": func() { done <- applyPendingMigration(ctx, f.pool, f.migration) },
					"other":     func() { done <- action.run(owner, id) },
				}
				if first == "migration" {
					// It has converted everything and is about to commit.
					tx, err := f.pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
					execRuleSQL(t, tx, string(up))
					go run["other"]()
					f.waitBlocked(tx)
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					done <- nil
				} else {
					// A session holds the activity: the other process waits for
					// it first, then the migration.
					gate, err := f.pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer gate.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
					execRuleSQL(t, gate, `SELECT FROM activities WHERE id = $1 FOR UPDATE`, id)
					go run["other"]()
					f.waitBlocked(gate)
					go run["migration"]()
					time.Sleep(100 * time.Millisecond)
					if err := gate.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					if err := <-done; err != nil {
						t.Error(err)
					}
				}
				got := f.lines(key)
				if action.remains && (strings.Count(got, "LINESTRING") != 1 || !strings.Contains(got, ",1.02 ")) {
					t.Errorf("lines %q, want the full track once", got)
				}
				if !action.remains && got != "" {
					t.Errorf("a deleted activity still has lines %q", got)
				}
			})
		}
	}
}
