package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const (
	peakOne   = int64(9000000001) // S1, S2 and S3 of testdb.SeedRecordingGroups
	peakTwo   = int64(9000000002)
	peakThree = int64(9000000003)
)

// summitVisits returns the entries of the collection and checks for each that its
// list has as many activities as the entry has visits.
func summitVisits(t *testing.T, db *DB, userID string, f SummitCollectionFilter) []SummitVisit {
	t.Helper()
	ctx := dbaccount.As(t.Context(), userID)
	summits, err := db.GetSummitCollection(ctx, userID, f)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range summits {
		osmType := SummitOSMTypeUnknown
		if s.OsmType != nil {
			osmType = *s.OsmType
		}
		list, err := db.GetSummitActivities(ctx, userID, SummitActivitiesFilter{OSMType: osmType, OSMID: s.OsmID, Category: s.Category, Year: f.Year})
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != s.VisitCount {
			t.Errorf("%s (%s): %d activities in the list, %d visits", s.Name, s.Category, len(list), s.VisitCount)
		}
		if len(list) > 0 && (!list[0].StartedAt.Equal(s.LastVisit) || !list[len(list)-1].StartedAt.Equal(s.FirstVisit)) {
			t.Errorf("%s: list from %v to %v, collection %v to %v", s.Name, list[len(list)-1].StartedAt, list[0].StartedAt, s.FirstVisit, s.LastVisit)
		}
	}
	return summits
}

func visitsOf(summits []SummitVisit, osmID int64) []int {
	var visits []int
	for _, s := range summits {
		if *s.OsmID == osmID {
			visits = append(visits, s.VisitCount)
		}
	}
	return visits
}

// A summit is visited once per outing, by whichever device or leg recorded it, and
// has one entry even if the recordings name it differently.
func TestSummitsOfRecordingGroups(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	check := func(step string, one, two, three []int) {
		t.Helper()
		summits := summitVisits(t, db, seed.UserID, SummitCollectionFilter{})
		for osmID, want := range map[int64][]int{peakOne: one, peakTwo: two, peakThree: three} {
			if got := visitsOf(summits, osmID); !slices.Equal(got, want) {
				t.Errorf("%s: visits of %d = %v, want %v", step, osmID, got, want)
			}
		}
	}
	check("seed", []int{2}, []int{2}, nil)

	list, err := db.GetSummitActivities(t.Context(), seed.UserID, SummitActivitiesFilter{OSMType: "N", OSMID: new(peakOne)})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ActivityID != id["triathlon"] || *list[0].DistanceM != 51500 || list[1].ActivityID != id["pair"] || *list[1].DistanceM != 30000 {
		t.Errorf("activities of the summit = %+v, want the triathlon and the primary of the pair with their own values", list)
	}
	if other := summitVisits(t, db, seed.OtherID, SummitCollectionFilter{}); len(other) != 0 {
		t.Errorf("summits of the other account = %+v", other)
	}

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activities SET exclude_from_stats = NOT exclude_from_stats WHERE id IN ($1, $2)`, id["excluded"], id["lone second"])
	check("exclusions swapped", []int{3}, []int{2}, []int{1})
	if err := db.SetRecordingGroupPrimary(t.Context(), seed.UserID, seed.Groups["pair"], id["pair second"]); err != nil {
		t.Fatal(err)
	}
	check("other primary", []int{3}, []int{2}, []int{1})
	if err := db.DissolveRecordingGroup(t.Context(), seed.UserID, seed.Groups["pair"]); err != nil {
		t.Fatal(err)
	}
	check("group dissolved", []int{3}, []int{3}, []int{1})
}

func TestSummitCollectionEntries(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	tag := func(activity, category, name string, osmType any, osmID int64, ele float64) {
		t.Helper()
		exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES ($1, $2, $3, $4, $5, $6)`,
			id[activity], category, name, osmType, osmID, ele)
	}
	exec(`DELETE FROM activity_geo_tags WHERE activity_id = ANY($1::uuid[])`, []string{id["pair"], id["pair second"], id["repeat"], id["triathlon bike"], id["triathlon second"]})

	const both, typed, ambiguous = int64(9000000011), int64(9000000012), int64(9000000013)
	tag("pair", "summit", "Two Kinds", "N", both, 2000)
	tag("repeat", "pass", "Two Kinds", "N", both, 2000)
	// A tag without a type belongs to the only entry with its id.
	tag("pair", "summit", "Old Name", nil, typed, 1990)
	tag("repeat", "summit", "New Name", "W", typed, 2010)
	// With two entries it cannot be told apart, but both devices saw the same.
	tag("pair", "summit", "Unknown", nil, ambiguous, 1500)
	tag("pair second", "summit", "Unknown", nil, ambiguous, 1500)
	tag("repeat", "summit", "Node", "N", ambiguous, 1500)
	tag("triathlon run", "summit", "Way", "W", ambiguous, 1500)

	summits := summitVisits(t, db, seed.UserID, SummitCollectionFilter{})
	for osmID, want := range map[int64][]int{both: {1, 1}, typed: {2}, ambiguous: {1, 1, 1}} {
		if got := visitsOf(summits, osmID); !slices.Equal(got, want) {
			t.Errorf("visits of %d = %v, want %v", osmID, got, want)
		}
	}
	for _, s := range summits {
		if *s.OsmID == typed && (s.OsmType == nil || *s.OsmType != "W" || s.Name != "New Name" || *s.ElevationM != 2010) {
			t.Errorf("entry of two recordings = %+v, want type W, the last name and the highest elevation", s)
		}
	}
	// The filter tests the elevation the entry shows, and keeps all of its visits.
	for _, tt := range []struct {
		filter SummitCollectionFilter
		want   []int
	}{
		{SummitCollectionFilter{MinElevM: new(2005.0)}, []int{2}},
		{SummitCollectionFilter{MaxElevM: new(2005.0)}, nil},
	} {
		if got := visitsOf(summitVisits(t, db, seed.UserID, tt.filter), typed); !slices.Equal(got, tt.want) {
			t.Errorf("filter %+v: visits %v, want %v", tt.filter, got, tt.want)
		}
	}

	// The name of the map data wins, that of the same category.
	exec(`INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, geom) VALUES
		($1, 'W', 'A Pass', 'pass', 'natural', 'saddle', 2010, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326)),
		($1, 'W', 'Map Name', 'summit', 'natural', 'peak', 2010, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326))`, typed)
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.Background(), `DELETE FROM osm_pois WHERE osm_id = $1`, typed); err != nil {
			t.Error(err)
		}
	})
	// A country without map data is that where the recording with the summit began.
	exec(`UPDATE activities SET start_country_code = 'QQ' WHERE id = $1`, id["pair second"])
	if got := visitsOf(summitVisits(t, db, seed.UserID, SummitCollectionFilter{Countries: []string{"QQ"}}), ambiguous); !slices.Equal(got, []int{1}) {
		t.Errorf("visits with the country of the second device = %v, want [1]", got)
	}
	for _, s := range summitVisits(t, db, seed.UserID, SummitCollectionFilter{}) {
		if *s.OsmID == typed && s.Name != "Map Name" {
			t.Errorf("name = %q, want that of the map data", s.Name)
		}
	}
}

// The day of the first visit is the local one of its outing, and an entry without
// any name is marked.
func TestSummitFirstVisitDayAndName(t *testing.T) {
	pool := testdb.Open(t)
	db := strictDB(t)
	seed := testdb.SeedRecordingGroups(t, pool)
	first, later := seed.Activities["pair"], seed.Activities["repeat"]
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const named, unnamed = int64(9000000021), int64(9000000022)
	for _, activity := range []string{first, later} {
		exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m)
			VALUES ($1, 'summit', 'Named', 'N', $2, 2000), ($1, 'summit', '', 'N', $3, 1900)`, activity, named, unnamed)
	}
	exec(`UPDATE activities SET started_at = '2025-06-01 08:00Z', timezone = 'Europe/Berlin' WHERE id = $1`, later)
	for _, tt := range []struct{ zone, want string }{
		{"Pacific/Kiritimati", "2025-01-01"},
		{"UTC+05:30", "2025-01-01"},
		{"America/New_York", "2024-12-31"},
		{"Not/AZone", "2024-12-31"},
	} {
		exec(`UPDATE activities SET started_at = '2024-12-31 20:00Z', timezone = $2 WHERE id = $1`, first, tt.zone)
		found := 0
		for _, s := range summitVisits(t, db, seed.UserID, SummitCollectionFilter{}) {
			if *s.OsmID != named && *s.OsmID != unnamed {
				continue
			}
			found++
			if s.FirstVisitDay != tt.want || s.Unnamed != (*s.OsmID == unnamed) || s.Name == "" {
				t.Errorf("%s: entry %+v, want the first visit on %s", tt.zone, s, tt.want)
			}
		}
		if found != 2 {
			t.Errorf("%s: %d entries, want 2", tt.zone, found)
		}
	}
}

// A visit belongs to the year in which the outing began, also if a leg reached the
// summit after midnight.
func TestSummitYearIsThatOfTheOuting(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	evening := time.Date(2025, 12, 31, 22, 0, 0, 0, time.UTC)
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET started_at = CASE WHEN id = $1 THEN $3::timestamptz ELSE $3::timestamptz + interval '3 hours' END
		WHERE id IN ($1, $2)`, seed.Activities["triathlon"], seed.Activities["triathlon bike"], evening); err != nil {
		t.Fatal(err)
	}
	for year, want := range map[int][]int{2025: {1}, 2026: {1}, 2027: nil} {
		if got := visitsOf(summitVisits(t, db, seed.UserID, SummitCollectionFilter{Year: &year}), peakOne); !slices.Equal(got, want) {
			t.Errorf("%d: visits %v, want %v", year, got, want)
		}
	}
}

// A workout is done once per outing, by whichever device or leg it was recorded.
func TestWorkoutsOfRecordingGroups(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	id := seed.Activities
	check := func(step string, want map[string][]string) {
		t.Helper()
		workouts, err := db.ListWorkouts(t.Context(), seed.UserID, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(workouts) != len(want) {
			t.Fatalf("%s: %d workouts, want %d", step, len(workouts), len(want))
		}
		for _, w := range workouts {
			_, _, activities, err := db.GetWorkout(t.Context(), w.ID, seed.UserID)
			if err != nil {
				t.Fatal(err)
			}
			var found []string
			for _, a := range activities {
				found = append(found, a.ID)
			}
			if got := namesOf(id, found); !slices.Equal(got, want[*w.Name]) || *w.ActivityCount != len(want[*w.Name]) {
				t.Errorf("%s: %s has %d activities: %v, want %v", step, *w.Name, *w.ActivityCount, got, want[*w.Name])
			}
		}
	}
	check("seed", map[string][]string{"W1": {"pair", "repeat", "triathlon"}, "W2": {"pair"}})
	exclude := func(excluded bool) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET exclude_from_stats = $2 WHERE id = $1`, id["pair second"], excluded); err != nil {
			t.Fatal(err)
		}
	}
	exclude(true)
	check("second device left out", map[string][]string{"W1": {"pair", "repeat", "triathlon"}, "W2": nil})
	exclude(false)
	if err := db.DissolveRecordingGroup(t.Context(), seed.UserID, seed.Groups["pair"]); err != nil {
		t.Fatal(err)
	}
	check("group dissolved", map[string][]string{"W1": {"pair", "repeat", "triathlon"}, "W2": {"pair second"}})
}

// The day outside the database is the one that statistics count an outing on.
func TestOutingDayMatchesDatabase(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx := dbaccount.As(e.ctx, e.user)
	at := []time.Time{time.Date(2025, 12, 31, 23, 30, 0, 0, time.UTC), time.Date(2026, 7, 1, 4, 30, 0, 0, time.UTC)}
	for _, zone := range []string{"", "Europe/Vienna", "America/New_York", "CET", "EST", "HST", "+05:30", "UTC-08:00", "+15:00", "Not/AZone"} {
		for _, startedAt := range at {
			var id string
			if err := e.pool.QueryRow(e.ctx, `INSERT INTO activities (user_id, sport_type, timezone, started_at, ended_at, file_hash)
				VALUES ($1, 'hiking', $2, $3, $3, gen_random_uuid()::text) RETURNING id`, e.user, zone, startedAt).Scan(&id); err != nil {
				t.Fatal(err)
			}
			var want string
			if err := db.withOutingSnapshot(ctx, e.user, func(tx pgx.Tx, accountID string, cal OutingCalendar) error {
				filter := cal.Apply(OutingFilter{})
				return tx.QueryRow(ctx, `WITH `+CountedOutingsSQL(CountingTotals, filter)+`
					SELECT to_char(outing_day, 'YYYY-MM-DD') FROM outings WHERE id = '`+id+`'`, filter.QueryArgs(accountID)...).Scan(&want)
			}); err != nil {
				t.Fatal(err)
			}
			if got := outingDay(startedAt, &zone); got != want {
				t.Errorf("%q at %s: %s, want %s", zone, startedAt, got, want)
			}
		}
	}
}
