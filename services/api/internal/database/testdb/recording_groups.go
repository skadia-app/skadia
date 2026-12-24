package testdb

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RecordingGroups names the rows SeedRecordingGroups inserts.
type RecordingGroups struct {
	UserID, OtherID string
	// Activities maps "pair", "pair second", "triathlon run" and so on to
	// activity ids.
	Activities map[string]string
	// Groups maps "pair" and the other activities with a second device to the
	// ids of their recording groups.
	Groups map[string]string
	// Tags maps names to tag ids. "other both" is the tag "both" of the other
	// account.
	Tags map[string]string
	// Workouts maps "W1" and "W2" to workout ids.
	Workouts map[string]string
}

// SeedRecordingGroups records seven outings of which most have several
// recordings that do not carry the same tags, summits and workouts:
//
//   - pair: the primary has the tag both, the summit S2 and the workout W1; the
//     second device both and second, the summits S1 and S2 and the workout W2,
//   - repeat: the same ride a week later with one device: both, S2 and W1,
//   - fused: the primary is merged from two sources, one of which has the tag
//     dropped, which the result lacks,
//   - excluded: left out of the statistics; the second device has second, S1, W1,
//   - triathlon: the bike leg has S1 and W1, the run leg brick and W1, and a
//     second device second and S1,
//   - lone: counts, while its second device is left out and has lone and S3,
//   - source: the primary is a source of a merge whose result is in the group.
//
// S2 has another name in the second recording of pair. The other account has a
// ride with a tag that is called both as well.
func SeedRecordingGroups(t testing.TB, pool *pgxpool.Pool) RecordingGroups {
	t.Helper()
	seed := RecordingGroups{Activities: map[string]string{}, Groups: map[string]string{}, Tags: map[string]string{}, Workouts: map[string]string{}}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, args...); err != nil {
			t.Fatalf("seed recording groups: %v\n%s", err, query)
		}
	}
	seed.UserID, seed.OtherID = seedAccount(t, pool), seedAccount(t, pool)
	start := func(day int) time.Time { return time.Date(2026, 6, day, 8, 0, 0, 0, time.UTC) }
	for _, row := range []struct {
		name, parent, sport string
		day                 int
		distance            float64
	}{
		{"pair", "", "cycling", 1, 30000},
		{"pair second", "", "cycling", 1, 30200},
		{"repeat", "", "cycling", 8, 30000},
		{"fused", "", "cycling", 9, 20000},
		{"fused source 1", "", "cycling", 9, 20000},
		{"fused source 2", "", "cycling", 9, 20100},
		{"fused second", "", "cycling", 9, 20200},
		{"excluded", "", "hiking", 10, 10000},
		{"excluded second", "", "hiking", 10, 10100},
		{"triathlon", "", "multisport", 11, 51500},
		{"triathlon swim", "triathlon", "swimming", 11, 1500},
		{"triathlon bike", "triathlon", "cycling", 11, 40000},
		{"triathlon run", "triathlon", "running", 11, 10000},
		{"triathlon second", "", "cycling", 11, 40100},
		{"lone", "", "hiking", 12, 12000},
		{"lone second", "", "hiking", 12, 12100},
		{"source", "", "cycling", 13, 25000},
		{"source result", "", "cycling", 13, 25000},
	} {
		id := uuid.NewString()
		seed.Activities[row.name] = id
		var parent any
		if row.parent != "" {
			parent = seed.Activities[row.parent]
		}
		exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, started_at, ended_at, distance_m)
			VALUES ($1, $2, $3, $4, $5, $5::timestamptz + interval '2 hours', $6)`,
			id, seed.UserID, parent, row.sport, start(row.day), row.distance)
	}
	seed.Activities["other ride"] = uuid.NewString()
	exec(`INSERT INTO activities (id, user_id, sport_type, started_at) VALUES ($1, $2, 'cycling', $3)`,
		seed.Activities["other ride"], seed.OtherID, start(1))
	exec(`UPDATE activities SET exclude_from_stats = true WHERE id IN ($1, $2)`, seed.Activities["excluded"], seed.Activities["lone second"])

	// The merges come first: a source may be in a group only with its result.
	exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
		VALUES ($1, $2, 'gps', $6), ($1, $3, 'hr', $6), ($4, $5, 'gps', $6)`,
		seed.Activities["fused"], seed.Activities["fused source 1"], seed.Activities["fused source 2"],
		seed.Activities["source result"], seed.Activities["source"], seed.UserID)
	for primary, second := range map[string]string{
		"pair": "pair second", "fused": "fused second", "excluded": "excluded second",
		"triathlon": "triathlon second", "lone": "lone second", "source": "source result",
	} {
		seed.Groups[primary] = uuid.NewString()
		exec(`WITH grp AS (
				INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice) VALUES ($1, $2, $3, 'user') RETURNING id
			) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest(ARRAY[$3, $4]::uuid[]) m(id)`,
			seed.Groups[primary], seed.UserID, seed.Activities[primary], seed.Activities[second])
	}

	tag := func(key, name, userID string, activities ...string) {
		t.Helper()
		seed.Tags[key] = uuid.NewString()
		exec(`INSERT INTO tags (id, user_id, name, color) VALUES ($1, $2, $3, '#333333')`, seed.Tags[key], userID, name)
		for _, activity := range activities {
			exec(`INSERT INTO activity_tags (activity_id, tag_id, assigned_by) VALUES ($1, $2, 'manual')`, seed.Activities[activity], seed.Tags[key])
		}
	}
	tag("both", "both", seed.UserID, "pair", "pair second", "repeat")
	tag("second", "second", seed.UserID, "pair second", "excluded second", "triathlon second")
	tag("brick", "brick", seed.UserID, "triathlon run")
	tag("lone", "lone", seed.UserID, "lone second")
	tag("dropped", "dropped", seed.UserID, "fused source 1")
	tag("other both", "both", seed.OtherID, "other ride")

	for _, visit := range []struct {
		activity, name string
		osmID          int
	}{
		{"pair", "Peak Two", 9000000002},
		{"pair second", "Peak One", 9000000001},
		{"pair second", "Peak 2", 9000000002},
		{"repeat", "Peak Two", 9000000002},
		{"excluded second", "Peak One", 9000000001},
		{"triathlon bike", "Peak One", 9000000001},
		{"triathlon second", "Peak One", 9000000001},
		{"lone second", "Peak Three", 9000000003},
	} {
		exec(`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) VALUES ($1, 'summit', $2, 'N', $3, 2100)`,
			seed.Activities[visit.activity], visit.name, visit.osmID)
	}
	for name, activities := range map[string][]string{
		"W1": {"pair", "repeat", "excluded second", "triathlon bike", "triathlon run"},
		"W2": {"pair second"},
	} {
		seed.Workouts[name] = uuid.NewString()
		exec(`INSERT INTO workouts (id, user_id, name, source_hash) VALUES ($1, $2, $3, $4)`,
			seed.Workouts[name], seed.UserID, name, "synthetic-"+seed.Workouts[name])
		for _, activity := range activities {
			exec(`UPDATE activities SET workout_id = $1 WHERE id = $2`, seed.Workouts[name], seed.Activities[activity])
		}
	}
	return seed
}
