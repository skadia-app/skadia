package database

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// checkListed compares the activities of the list with the names in want, in one
// page and in pages of two for every order. The total must be the same everywhere.
func checkListed(t *testing.T, db *DB, userID string, activities map[string]string, filters model.ActivityFilters, want ...string) {
	t.Helper()
	slices.Sort(want)
	for _, limit := range []int{100, 2} {
		for _, sortBy := range []string{"started_at", "distance_m", "elevation_gain_m", "elapsed_time_s"} {
			for _, direction := range []string{"asc", "desc"} {
				var ids []string
				for cursor := ""; ; {
					page, err := db.ListActivities(t.Context(), userID, cursor, limit, sortBy, direction, filters)
					if err != nil {
						t.Fatal(err)
					}
					if page.Total != len(want) {
						t.Errorf("total = %d, want %d", page.Total, len(want))
					}
					for _, a := range page.Activities {
						ids = append(ids, a.ID)
					}
					if cursor = page.NextCursor; cursor == "" || len(ids) > len(want) {
						break
					}
				}
				if got := namesOf(activities, ids); !slices.Equal(got, want) || len(ids) != len(want) {
					t.Fatalf("pages of %d by %s %s: %d rows %v, want %v", limit, sortBy, direction, len(ids), got, want)
				}
			}
		}
	}
}

// The list has one row per outing. A tag at any recording finds it, while a
// second device does not add its sport. The recordings are those of
// testdb.SeedRecordingGroups.
func TestActivityListOfRecordingGroups(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedRecordingGroups(t, db.Pool)
	tags := func(names ...string) []uuid.UUID {
		var ids []uuid.UUID
		for _, name := range names {
			ids = append(ids, uuid.MustParse(seed.Tags[name]))
		}
		return ids
	}
	cycling := []sport.Predicate{{Sport: "cycling"}}
	for _, tt := range []struct {
		name    string
		filters model.ActivityFilters
		want    []string
	}{
		{"everything", model.ActivityFilters{}, []string{"pair", "repeat", "fused", "excluded", "triathlon", "lone", "source"}},
		{"tag at a second device", model.ActivityFilters{IncludeTags: tags("second")}, []string{"pair", "excluded", "triathlon"}},
		{"tag at a leg", model.ActivityFilters{IncludeTags: tags("brick")}, []string{"triathlon"}},
		{"tag at an excluded device", model.ActivityFilters{IncludeTags: tags("lone")}, []string{"lone"}},
		{"tag only at a source", model.ActivityFilters{IncludeTags: tags("dropped")}, nil},
		{"one of two tags", model.ActivityFilters{IncludeTags: tags("both", "brick")}, []string{"pair", "repeat", "triathlon"}},
		{"without the tag of a second device", model.ActivityFilters{ExcludeTags: tags("second")}, []string{"repeat", "fused", "lone", "source"}},
		{"without two tags", model.ActivityFilters{ExcludeTags: tags("both", "brick")}, []string{"fused", "excluded", "lone", "source"}},
		{"with one tag and without another", model.ActivityFilters{IncludeTags: tags("both"), ExcludeTags: tags("second")}, []string{"repeat"}},
		{"tag of another account", model.ActivityFilters{IncludeTags: tags("other both")}, nil},
		{"sport of a leg", model.ActivityFilters{SportPredicates: []sport.Predicate{{Sport: "running"}}}, []string{"triathlon"}},
		{"sport and tag", model.ActivityFilters{SportPredicates: cycling, IncludeTags: tags("second")}, []string{"pair", "triathlon"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkListed(t, db, seed.UserID, seed.Activities, tt.filters, tt.want...)
		})
	}
	checkListed(t, db, seed.OtherID, seed.Activities, model.ActivityFilters{}, "other ride")

	// The cycle computer of the triathlon is no ride, but the whole of the group is.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE activities SET sport_type = 'hiking' WHERE id = $1`, seed.Activities["triathlon bike"]); err != nil {
		t.Fatal(err)
	}
	checkListed(t, db, seed.UserID, seed.Activities, model.ActivityFilters{SportPredicates: cycling}, "pair", "repeat", "fused", "source")
}

// Sports, gear and the properties of a unit have to fit the same leg. The
// activities are those of testdb.SeedOutings.
func TestActivityListOfMultisport(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The transitions of the triathlon are not marked as indoor.
	exec(`UPDATE activities SET is_indoor = true WHERE (parent_id = $1 OR id = $1) AND sport_type <> 'transition'`, id["triathlon"])
	// What only the whole says about itself does not count beside its legs.
	exec(`UPDATE activities SET is_virtual = true WHERE id = $1`, id["partial"])
	exec(`UPDATE activities SET sub_type = 'road' WHERE id = ANY($1::uuid[])`, []string{id["ride"], id["partial bike"]})
	exec(`UPDATE activities SET sub_type = 'trail' WHERE id = $1`, id["partial run"])

	yes, no := new(true), new(false)
	bike, shoes := uuid.MustParse(seed.Bike), uuid.MustParse(seed.Shoes)
	predicates := func(list ...sport.Predicate) []sport.Predicate { return list }
	running, cycling := sport.Predicate{Sport: "running"}, sport.Predicate{Sport: "cycling"}
	for _, tt := range []struct {
		name    string
		filters model.ActivityFilters
		want    []string
	}{
		{"everything", model.ActivityFilters{}, []string{"ride", "skiing", "triathlon", "duathlon", "partial", "multisport", "merged"}},
		{"running", model.ActivityFilters{SportPredicates: predicates(running)}, []string{"triathlon", "duathlon", "partial"}},
		{"cycling", model.ActivityFilters{SportTypes: []string{"cycling"}}, []string{"ride", "triathlon", "duathlon", "partial", "merged"}},
		{"running or skiing", model.ActivityFilters{SportTypes: []string{"running", "alpine_skiing"}}, []string{"triathlon", "duathlon", "partial", "skiing"}},
		{"multisport", model.ActivityFilters{SportTypes: []string{"multisport"}}, []string{"triathlon", "duathlon", "partial", "multisport"}},
		{"multisport without a sub type", model.ActivityFilters{SportPredicates: predicates(sport.Predicate{Sport: "multisport", SubType: new("")})}, []string{"triathlon", "duathlon", "partial", "multisport"}},
		{"transition", model.ActivityFilters{SportTypes: []string{"transition"}}, []string{"triathlon", "duathlon", "partial"}},
		{"sub types with their sports", model.ActivityFilters{SportPredicates: predicates(
			sport.Predicate{Sport: "cycling", SubType: new("road")}, sport.Predicate{Sport: "running", SubType: new("road")})}, []string{"ride", "partial"}},
		{"without a sub type", model.ActivityFilters{SportPredicates: predicates(sport.Predicate{Sport: "cycling", SubType: new("")})}, []string{"triathlon", "duathlon", "merged"}},
		{"sub type", model.ActivityFilters{SubTypes: []string{"trail", "road"}}, []string{"ride", "partial"}},
		{"sport and sub type of another leg", model.ActivityFilters{SportTypes: []string{"cycling"}, SubTypes: []string{"trail"}}, nil},
		{"electric cycling", model.ActivityFilters{SportPredicates: predicates(cycling), IsElectric: yes}, []string{"duathlon"}},
		{"electric running", model.ActivityFilters{SportPredicates: predicates(running), IsElectric: yes}, nil},
		{"not electric", model.ActivityFilters{IsElectric: no}, []string{"ride", "skiing", "triathlon", "duathlon", "partial", "multisport", "merged"}},
		{"not electric cycling", model.ActivityFilters{SportPredicates: predicates(cycling), IsElectric: no}, []string{"ride", "triathlon", "partial", "merged"}},
		{"indoor", model.ActivityFilters{IsIndoor: yes}, []string{"triathlon"}},
		{"not indoor", model.ActivityFilters{IsIndoor: no}, []string{"ride", "skiing", "duathlon", "partial", "multisport", "merged"}},
		{"virtual", model.ActivityFilters{IsVirtual: yes}, nil},
		{"gear of a leg", model.ActivityFilters{GearID: &bike}, []string{"ride", "triathlon"}},
		// The swim and the run have no gear of their own.
		{"gear of the whole", model.ActivityFilters{IncludeGear: []uuid.UUID{shoes}}, []string{"triathlon", "duathlon"}},
		{"cycling with the gear of the whole", model.ActivityFilters{SportPredicates: predicates(cycling), IncludeGear: []uuid.UUID{shoes}}, []string{"duathlon"}},
		{"without the gear of the whole", model.ActivityFilters{ExcludeGear: []uuid.UUID{shoes}}, []string{"ride", "skiing", "triathlon", "partial", "multisport", "merged"}},
		{"without any of the gear", model.ActivityFilters{ExcludeGear: []uuid.UUID{shoes, bike}}, []string{"skiing", "partial", "multisport", "merged"}},
		{"one gear but not the other", model.ActivityFilters{GearID: &bike, ExcludeGear: []uuid.UUID{shoes}}, []string{"ride", "triathlon"}},
		{"sport and the start of the whole", model.ActivityFilters{SportPredicates: predicates(running), DateFrom: "2026-01-31", DateTo: "2026-01-31"}, []string{"triathlon"}},
		{"after the start of the whole", model.ActivityFilters{SportPredicates: predicates(running), DateFrom: "2026-02-01", DateTo: "2026-02-28"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkListed(t, db, seed.UserID, id, tt.filters, tt.want...)
		})
	}
}

// An activity none of whose legs can meet a filter is found by its own values:
// all legs are transitions or hidden, or it is itself a transition that no longer
// belongs to a multisport activity.
func TestActivityListWithoutLegsToFilter(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE activities SET sport_type = 'transition' WHERE parent_id = $1 AND user_id = $2 OR id = $3`, id["triathlon"], seed.UserID, id["ride"])
	exec(`UPDATE activities SET is_group_secondary = true WHERE parent_id = $1`, id["partial"])
	exec(`UPDATE activities SET is_virtual = true WHERE id = ANY($1::uuid[])`, []string{id["triathlon"], id["duathlon"], id["partial"], id["ride"]})
	shoes := uuid.MustParse(seed.Shoes)
	for _, tt := range []struct {
		name    string
		filters model.ActivityFilters
		want    []string
	}{
		{"everything", model.ActivityFilters{}, []string{"ride", "skiing", "triathlon", "duathlon", "partial", "multisport", "merged"}},
		{"multisport", model.ActivityFilters{SportTypes: []string{"multisport"}}, []string{"triathlon", "duathlon", "partial", "multisport"}},
		{"not electric", model.ActivityFilters{IsElectric: new(false)}, []string{"ride", "skiing", "triathlon", "duathlon", "partial", "multisport", "merged"}},
		// The duathlon has legs to ask, and they are not virtual.
		{"virtual", model.ActivityFilters{IsVirtual: new(true)}, []string{"ride", "triathlon", "partial"}},
		{"gear of the whole", model.ActivityFilters{GearID: &shoes}, []string{"triathlon", "duathlon"}},
		{"transition", model.ActivityFilters{SportTypes: []string{"transition"}}, []string{"ride", "triathlon", "duathlon"}},
		{"transition or cycling", model.ActivityFilters{SportTypes: []string{"transition", "cycling"}}, []string{"ride", "duathlon", "merged"}},
		{"sport of a hidden leg", model.ActivityFilters{SportTypes: []string{"swimming"}}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkListed(t, db, seed.UserID, id, tt.filters, tt.want...)
		})
	}
}

// These filters look at the listed activity itself, not at its legs or at another
// device. Only the search and the commute filter also read the other recordings.
func TestActivityListOwnConditions(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	seed := testdb.SeedOutings(t, db.Pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	devices := map[string]uuid.UUID{"recorder": uuid.New(), "sensor": uuid.New(), "app": uuid.New(), "other": uuid.New()}
	for _, device := range devices {
		exec(`INSERT INTO devices (id, user_id, type) VALUES ($1, $2, 'recorder')`, device, seed.UserID)
	}
	exec(`UPDATE activities SET recording_device_id = $1 WHERE id = ANY($2::uuid[])`, devices["recorder"], []string{id["ride"], id["skiing"], id["triathlon bike"]})
	exec(`INSERT INTO activity_sensors (activity_id, device_index, source_type, device_id) VALUES ($1, 1, 'antplus', $2)`, id["ride"], devices["sensor"])
	exec(`INSERT INTO activity_developer_apps (activity_id, application_id, device_id) VALUES ($1, '\x01', $2)`, id["merged"], devices["app"])
	// A second device of the skiing and a leg say something else than the listed activity.
	id["skiing second"] = uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, sport_type, started_at, title) SELECT $1, user_id, sport_type, started_at, 'Glacier' FROM activities WHERE id = $2`,
		id["skiing second"], id["skiing"])
	exec(`WITH grp AS (
			INSERT INTO recording_groups (user_id, primary_activity_id, primary_choice) VALUES ($1, $2, 'user') RETURNING id
		) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$2, $3]::uuid[]) m(id)`,
		seed.UserID, id["skiing"], id["skiing second"])
	exec(`UPDATE activities SET is_commute = true, has_gps = true, visited_country_codes = '{FR}', recording_device_id = $1 WHERE id = ANY($2::uuid[])`,
		devices["other"], []string{id["skiing second"], id["duathlon bike"]})
	for activity, state := range map[string]string{
		"skiing": "'osm', false, false", "multisport": "'heuristic', false, false", "ride": "'osm', true, false", "merged": "'osm', false, true",
		"skiing second": "'osm', false, false", "duathlon bike": "'osm', false, false",
	} {
		exec(`INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s, distance_m, ascent_m, descent_m, confidence, source, confirmed, rejected_by_user)
			SELECT id, started_at, started_at + interval '5 minutes', 300, 1000, 200, 0, 'high', `+state+` FROM activities WHERE id = $1`, id[activity])
	}
	exec(`UPDATE activities SET is_commute = true, has_gps = true WHERE id = $1`, id["ride"])
	exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) SELECT $1, id, 'manual' FROM tags WHERE user_id = $2 AND system_code = 'is_commute'`, id["merged"], seed.UserID)
	exec(`UPDATE activities SET title = 'Evening round' WHERE id = $1`, id["ride"])
	exec(`UPDATE activities SET title_auto = 'Round trip' WHERE id = $1`, id["merged"])

	exec(`UPDATE activities SET title = 'Lake loop', location_lat = 0.1, location_lng = 0.1 WHERE id = $1`, id["duathlon bike"])
	exec(`UPDATE activities SET location_lat = 0.1, location_lng = 0.1 WHERE id = ANY($1::uuid[])`, []string{id["ride"], id["skiing second"]})

	others := []string{"skiing", "triathlon", "duathlon", "partial", "multisport", "merged"}
	for _, tt := range []struct {
		name    string
		filters model.ActivityFilters
		want    []string
	}{
		// By the flag of a second device and of a leg, and by the tag alone.
		{"commute", model.ActivityFilters{IsCommute: new(true)}, []string{"ride", "skiing", "duathlon", "merged"}},
		{"no commute", model.ActivityFilters{IsCommute: new(false)}, []string{"triathlon", "partial", "multisport"}},
		{"GPS", model.ActivityFilters{HasGPS: new(true)}, []string{"ride"}},
		{"no GPS", model.ActivityFilters{HasGPS: new(false)}, others},
		{"position", model.ActivityFilters{HasLocation: new(true)}, []string{"ride"}},
		{"no position", model.ActivityFilters{HasLocation: new(false)}, others},
		{"country of a leg and a second device", model.ActivityFilters{CountryCodes: []string{"FR"}}, nil},
		{"countries", model.ActivityFilters{CountryCodes: []string{"at", "CH"}}, []string{"ride", "skiing", "triathlon"}},
		{"no valid country", model.ActivityFilters{CountryCodes: []string{"none"}}, append([]string{"ride"}, others...)},
		{"title", model.ActivityFilters{Search: "round"}, []string{"ride", "merged"}},
		{"title of a second device", model.ActivityFilters{Search: "glacier"}, []string{"skiing"}},
		{"title of a leg", model.ActivityFilters{Search: "lake"}, nil},
		{"open lifts", model.ActivityFilters{LiftReview: "pending"}, []string{"skiing", "multisport"}},
		{"device of a leg and a second device", model.ActivityFilters{IncludeDevices: []uuid.UUID{devices["other"]}}, nil},
		{"recording device", model.ActivityFilters{IncludeDevices: []uuid.UUID{devices["recorder"]}}, []string{"ride", "skiing"}},
		{"sensor or app", model.ActivityFilters{IncludeDevices: []uuid.UUID{devices["sensor"], devices["app"]}}, []string{"ride", "merged"}},
		{"without the recording device", model.ActivityFilters{ExcludeDevices: []uuid.UUID{devices["recorder"]}}, []string{"triathlon", "duathlon", "partial", "multisport", "merged"}},
		{"without the sensor and the app", model.ActivityFilters{ExcludeDevices: []uuid.UUID{devices["sensor"], devices["app"]}}, []string{"skiing", "triathlon", "duathlon", "partial", "multisport"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkListed(t, db, seed.UserID, id, tt.filters, tt.want...)
		})
	}

	// The list names the flag of each row itself, like the detail.
	page, err := db.ListActivities(t.Context(), seed.UserID, "", 100, "started_at", "desc", model.ActivityFilters{IsCommute: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range page.Activities {
		if a.IsCommute != (a.ID == id["ride"]) {
			t.Errorf("commute flag of %v: %v", namesOf(id, []string{a.ID}), a.IsCommute)
		}
	}
}
