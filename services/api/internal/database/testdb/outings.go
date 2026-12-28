package testdb

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Outings names the rows SeedOutings inserts.
type Outings struct {
	UserID, OtherID string
	// Activities maps "triathlon", "triathlon bike" and so on to activity ids.
	Activities map[string]string
	// Bike is the gear of the ride and of the bike leg of the triathlon.
	Bike string
	// Shoes is the gear of the whole triathlon and of the whole duathlon.
	Shoes string
	// Brick is the tag of the run leg of the triathlon.
	Brick string
}

type outingRow struct {
	name, parent, sport string
	start               time.Time
	zone                any
	distance            any // m; ascent and descent as well
	ascent, descent     any
	elapsed, timer      any
	moving              any
	calories, tss       any
	heartRate           any
	countries           []string
}

// seedAccount creates an account that is removed after the test. Its activities
// must not get stream rows.
func seedAccount(t testing.TB, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, id, "outings-"+id, id+"@example.com"); err != nil {
		t.Fatal(err)
	}
	CleanupAccountsWithoutStreams(t, pool, id)
	return id
}

// CleanupAccountsWithoutStreams releases synthetic accounts without time
// series, including tags created during account initialization.
func CleanupAccountsWithoutStreams(t testing.TB, pool *pgxpool.Pool, ids ...string) {
	t.Helper()
	for _, id := range ids {
		t.Cleanup(func() {
			for _, query := range []string{
				`DELETE FROM activities WHERE user_id = $1`,
				`UPDATE tags SET is_system = false, system_code = NULL WHERE user_id = $1`,
				`DELETE FROM users WHERE id = $1`,
			} {
				if _, err := pool.Exec(context.Background(), query, id); err != nil {
					t.Error(err)
				}
			}
		})
	}
}

// SeedOutings records what an account can have done, with values that are
// different for each way of counting:
//
//   - a ride of 30 km and skiing over 20 km, 8 of them in lifts,
//   - a triathlon of 52 km that begins on January 31 and ends on February 1,
//     with times of its own that include the gaps between its legs,
//   - a duathlon with two runs of 5 km whose own row has no values and no zone
//     and that begins at half past midnight on March 20 in the zone of its legs,
//   - a triathlon whose bike leg is left out of the statistics,
//   - a multisport activity of 15 km without legs,
//   - a ride of 25 km merged from a recording of 26 km.
//
// The own rows of the triathlons have a load and heart rate zones that differ
// from their legs. The other account has a triathlon too, and a ride that names
// the first account's triathlon as its parent.
func SeedOutings(t testing.TB, pool *pgxpool.Pool) Outings {
	t.Helper()
	seed := Outings{Activities: map[string]string{}}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("seed outings: %v\n%s", err, query)
		}
	}
	insert := func(userID, prefix string, rows []outingRow) {
		t.Helper()
		for _, row := range rows {
			id := uuid.NewString()
			seed.Activities[prefix+row.name] = id
			var parent any
			if row.parent != "" {
				parent = seed.Activities[prefix+row.parent]
			}
			if row.countries == nil {
				row.countries = []string{}
			}
			exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, timezone,
					distance_m, elevation_gain_m, elevation_loss_m, elapsed_time_s, timer_time_s, moving_time_s,
					total_calories, tss, avg_heart_rate, visited_country_codes)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
				id, userID, parent, row.sport, row.start, row.zone,
				row.distance, row.ascent, row.descent, row.elapsed, row.timer, row.moving,
				row.calories, row.tss, row.heartRate, row.countries)
		}
	}
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
	}
	const zone = "Europe/Berlin"
	triathlon := func(name string, start time.Time, elapsed, timer, moving int, first, last string) []outingRow {
		both := []string{first, last}
		if first == last {
			both = both[:1]
		}
		return []outingRow{
			{name, "", "multisport", start, zone, 52000, 450, 450, elapsed, timer, moving, 1820, 150, 143, both},
			{name + " swim", name, "swimming", start, zone, 2000, 0, 0, 1800, 1700, 1600, 300, 30, 135, []string{first}},
			{name + " change 1", name, "transition", start.Add(32 * time.Minute), zone, 0, 0, 0, 120, 110, 50, 10, 0, 120, []string{first}},
			{name + " bike", name, "cycling", start.Add(35 * time.Minute), zone, 40000, 400, 400, 5400, 5200, 5000, 900, 80, 145, both},
			{name + " change 2", name, "transition", start.Add(126 * time.Minute), zone, 0, 0, 0, 120, 110, 50, 10, 0, 125, []string{last}},
			{name + " run", name, "running", start.Add(129 * time.Minute), zone, 10000, 50, 50, 2400, 2300, 2200, 600, 45, 155, []string{last}},
		}
	}

	seed.UserID, seed.OtherID = seedAccount(t, pool), seedAccount(t, pool)
	insert(seed.UserID, "", []outingRow{
		{"ride", "", "cycling", at(3, 10, 8, 0), zone, 30000, 300, 300, 4000, 3800, 3600, 600, 60, 130, []string{"CH"}},
		{"skiing", "", "alpine_skiing", at(2, 14, 9, 0), zone, 20000, 1000, 1000, 7200, 7000, 5000, 500, 40, nil, []string{"AT"}},
	})
	insert(seed.UserID, "", triathlon("triathlon", at(1, 31, 22, 30), 10000, 9600, 9000, "DE", "CH"))
	insert(seed.UserID, "", []outingRow{
		{"duathlon", "", "multisport", at(3, 19, 23, 30), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil},
		{"duathlon run 1", "duathlon", "running", at(3, 19, 23, 30), zone, 5000, 20, 20, 1500, 1500, 1500, 300, 20, nil, []string{"DE"}},
		{"duathlon change 1", "duathlon", "transition", at(3, 19, 23, 55), zone, 0, 0, 0, 60, 60, 30, 5, 0, nil, []string{"DE"}},
		{"duathlon bike", "duathlon", "cycling", at(3, 19, 23, 56), zone, 20000, 100, 100, 2400, 2400, 2400, 400, 30, nil, []string{"DE"}},
		{"duathlon change 2", "duathlon", "transition", at(3, 20, 0, 36), zone, 0, 0, 0, 60, 60, 30, 5, 0, nil, []string{"DE"}},
		{"duathlon run 2", "duathlon", "running", at(3, 20, 0, 37), zone, 5000, 20, 20, 1600, 1600, 1600, 300, 25, nil, []string{"DE"}},
	})
	insert(seed.UserID, "", triathlon("partial", at(4, 12, 8, 0), 9900, 9500, 8950, "DE", "DE"))
	insert(seed.UserID, "", []outingRow{
		{"multisport", "", "multisport", at(4, 20, 8, 0), zone, 15000, 100, 100, 3000, 2900, 2800, 500, 35, nil, nil},
		{"merged", "", "cycling", at(5, 2, 8, 0), zone, 25000, 200, 200, 3600, 3500, 3400, 500, 50, nil, nil},
		{"source", "merged", "cycling", at(5, 2, 8, 0), zone, 26000, 210, 210, 3700, 3600, 3500, 510, 51, nil, nil},
	})
	insert(seed.OtherID, "other ", triathlon("triathlon", at(3, 10, 8, 0), 10000, 9600, 9000, "FR", "FR"))
	insert(seed.OtherID, "other ", []outingRow{
		{"ride", "", "cycling", at(3, 11, 8, 0), zone, 7000, 70, 70, 1000, 1000, 1000, 100, 10, 141, []string{"IT"}},
	})

	exec(`UPDATE activities SET parent_id = $1 WHERE id = $2`, seed.Activities["triathlon"], seed.Activities["other ride"])
	exec(`UPDATE activities SET exclude_from_stats = true WHERE id = $1`, seed.Activities["partial bike"])
	exec(`UPDATE activities SET is_electric = true WHERE id = $1`, seed.Activities["duathlon bike"])
	exec(`UPDATE activities SET time_of_day = '{nacht}' WHERE id = $1`, seed.Activities["triathlon run"])
	exec(`UPDATE activities SET lift_count = 3, lift_distance_m = 8000, lift_ascent_m = 900 WHERE id = $1`, seed.Activities["skiing"])
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`,
		seed.Activities["merged"], seed.Activities["source"], seed.UserID)
	exec(`INSERT INTO activity_time_in_zone (activity_id, zone_type, zone_index, seconds)
		VALUES ($1, 'hr', 2, 600), ($2, 'hr', 3, 9999), ($3, 'hr', 3, 1000), ($4, 'hr', 4, 500), ($5, 'hr', 3, 700)`,
		seed.Activities["ride"], seed.Activities["triathlon"], seed.Activities["triathlon bike"], seed.Activities["triathlon run"],
		seed.Activities["partial bike"])

	seed.Bike, seed.Shoes, seed.Brick = uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Bike', 'bike', 'bike')`, seed.Bike, seed.UserID)
	exec(`INSERT INTO gear (id, user_id, name, type, scope) VALUES ($1, $2, 'Shoes', 'shoes', 'shoes')`, seed.Shoes, seed.UserID)
	for item, activities := range map[string][]string{
		seed.Bike:  {seed.Activities["ride"], seed.Activities["triathlon bike"]},
		seed.Shoes: {seed.Activities["triathlon"], seed.Activities["duathlon"]},
	} {
		exec(`INSERT INTO activity_gear_assignments (activity_id, gear_id, role_key, user_id, source)
			SELECT unnest($1::uuid[]), $2, 'primary', $3, 'manual'`, activities, item, seed.UserID)
	}
	exec(`INSERT INTO tags (id, user_id, name, color) VALUES ($1, $2, 'brick', '#111111')`, seed.Brick, seed.UserID)
	for name, code := range map[string]string{"ride": "is_commute", "triathlon": "race"} {
		id := uuid.NewString()
		exec(`INSERT INTO tags (id, user_id, name, color, is_system, system_code) VALUES ($1, $2, $3, '#222222', true, $3)`, id, seed.UserID, code)
		exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, seed.Activities[name], id)
	}
	exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, seed.Activities["triathlon run"], seed.Brick)
	return seed
}

// WaitForResult polls a boolean query until asynchronous work is visible.
func WaitForResult(t testing.TB, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var ready bool
		if err := pool.QueryRow(ctx, query, args...).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("missing result", query)
		}
	}
}
