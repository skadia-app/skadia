package tools

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Read actual rows (including titles), so the planner cannot discard the display expression.
func TestActivityTitlesAtScale(t *testing.T) {
	ctx := t.Context()
	pool := testdb.Open(t)
	user := insertActivityToolUser(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO segments (created_by, name, sport_group, allowed_predicates, distance_m)
 VALUES ($1,'Title hill','cycling','[{"sport":"cycling"}]',1234)`, user)
	exec(`INSERT INTO segment_versions (segment_id, version_number, track, start_point, end_point, valid_from, created_by)
 SELECT id, 1, ST_GeomFromText('LINESTRING(1 1,2 2)',4326), ST_SetSRID(ST_Point(1,1),4326), ST_SetSRID(ST_Point(2,2),4326),CURRENT_DATE,$1 FROM segments WHERE created_by=$1`, user)
	exec(`SET LOCAL session_replication_role = replica`)
	exec(`INSERT INTO activities(user_id, sport_type, title, title_auto, timezone, started_at)
 SELECT $1,'cycling','Test ride', 'Summit', 'Europe/Berlin', '2020-01-01Z'::timestamptz + n * interval '4 hours' FROM generate_series(1,2500) n`, user)
	exec(`INSERT INTO activity_geo_tags(activity_id, category, name, osm_type, osm_id, ele_m)
 SELECT id,'summit','Peak','N',9000000009,2100 FROM activities WHERE user_id=$1`, user)
	exec(`SET LOCAL session_replication_role = origin`)
	exec(`INSERT INTO segment_efforts(segment_id, segment_version_id,activity_id,user_id,started_at,elapsed_time_s,sport_type,in_leaderboard)
 SELECT v.segment_id,v.id,a.id,$1,a.started_at,300,'cycling',true FROM activities a CROSS JOIN segment_versions v WHERE a.user_id=$1 AND v.created_by=$1`, user)
	// Only the secondary device or the last leg carries the search term.
	exec(`SET LOCAL session_replication_role = replica`)
	exec(`WITH pairs AS MATERIALIZED (
 SELECT gen_random_uuid() AS main, gen_random_uuid() AS other, gen_random_uuid() AS grp,
        '2023-01-01Z'::timestamptz + n * interval '1 day' AS started FROM generate_series(1,50) n
 ), devices AS (
 INSERT INTO activities(id,user_id,sport_type,title,started_at,distance_m,is_group_secondary)
 SELECT main,$1::uuid,'cycling','Group ride',started,7000,false FROM pairs
 UNION ALL SELECT other,$1,'cycling','Relay watch',started,7000,true FROM pairs
 ), groups AS (
 INSERT INTO recording_groups(id,user_id,primary_activity_id,primary_choice)
 SELECT grp,$1,main,'user' FROM pairs
 )
 INSERT INTO recording_group_members(group_id,activity_id) SELECT grp,unnest(ARRAY[main,other]) FROM pairs`, user)
	exec(`WITH parents AS (
 INSERT INTO activities(user_id,sport_type,title,started_at)
 SELECT $1,'multisport','Race','2024-01-01Z'::timestamptz + n * interval '1 day' FROM generate_series(1,50) n
 RETURNING id,started_at
 )
 INSERT INTO activities(user_id,sport_type,title,title_auto,parent_id,started_at,distance_m)
 SELECT $1,leg.sport,leg.title,leg.generated,id,started_at+leg.delay,leg.distance
 FROM parents CROSS JOIN (VALUES ('cycling','Race ride',NULL,interval '0',9000),
 ('running','Race run','Relay finish',interval '1 hour',3000)) leg(sport,title,generated,delay,distance)`, user)
	exec(`SET LOCAL session_replication_role = origin`)
	exec(`SET LOCAL statement_timeout = '5s'`)
	exec(`SELECT set_config('app.current_user_id',$1,true)`, user)
	reader := "SET LOCAL ROLE " + pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize()
	exec(reader)
	measure := func(name, sql string, args []any) []map[string]any {
		t.Helper()
		start := time.Now()
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer rows.Close()
		result, err := collectToolRows(rows)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Log(name, len(result), time.Since(start))
		return result
	}
	list := func(term string) []map[string]any {
		t.Helper()
		sql, args, _, err := buildQueryActivitiesSQL(user, queryActivitiesArgs{DateFrom: "2019-01-01", TitleSearch: term}, fixedAgentToolNow())
		if err != nil {
			t.Fatal(err)
		}
		return measure(term, sql, args)
	}
	// A fresh import has no current planner statistics yet.
	if rows := list("Missing title"); len(rows) != 0 {
		t.Errorf("unexpected matches: %v", rows)
	}
	exec("RESET ROLE")
	for _, table := range []string{"activities", "segment_efforts", "activity_geo_tags", "recording_groups", "recording_group_members"} {
		exec("ANALYZE " + table)
	}
	exec(reader)
	geo := queryGeoFeaturesArgs{DateFrom: "2019-01-01", GroupBy: "feature"}
	q, err := buildGeoVisitsSQL(user, geo, fixedAgentToolNow())
	if err != nil {
		t.Fatal(err)
	}
	if rows := measure("places", q.listSQL(geo), q.params); len(rows) == 0 || rows[0]["activity_title"] != "Test ride" {
		t.Errorf("unexpected visit: %v", rows)
	}
	if rows := measure("groups", q.groupsSQL(geo), q.params); len(rows) == 0 {
		t.Error("missing groups")
	}
	seg := querySegmentsArgs{DateFrom: "2019-01-01", IncludeEfforts: true}
	filters, err := seg.effortFilters(selectionToday)
	if err != nil {
		t.Fatal(err)
	}
	sql, args := buildQuerySegmentsSQL(user, seg, filters, database.OutingCalendar{})
	if rows := measure("segments", sql, args); len(rows) != 1 || rows[0]["pr_activity_title"] != "Test ride" || rows[0]["effort_count"] != int64(2500) {
		t.Errorf("unexpected segment: %v", rows)
	}
	if rows := list("Relay watch"); len(rows) == 0 || rows[0]["title"] != "Group ride" || rows[0]["matched_title"] != "Relay watch" {
		t.Errorf("unexpected group: %v", rows)
	}
	if rows := list("Relay finish"); !slices.ContainsFunc(rows, func(row map[string]any) bool { return row["title"] == "Race" && row["matched_title"] == "Relay finish" }) {
		t.Errorf("missing multisport parent: %v", rows)
	}
	search := activitySearchArgs{TitleSearch: "Relay"}
	for _, tc := range []struct {
		day   string
		count int64
	}{{"", 100}, {"2024-01-02", 1}} {
		start := time.Now()
		filter := search
		filter.DateFrom, filter.DateTo = tc.day, tc.day
		a := (aggregateStatsArgs{activitySearchArgs: filter, AllHistory: tc.day == ""}).aggregate()
		selection, err := a.prepare(nil)
		if err != nil {
			t.Fatal(err)
		}
		cal, err := database.ReadOutingCalendar(ctx, tx, user)
		if err != nil {
			t.Fatal(err)
		}
		query, params := a.query("count", user, selection, cal)
		rows, err := statisticsRows(ctx, tx, query, params)
		if err != nil || len(rows) != 1 || rows[0]["activity_count"] != tc.count {
			t.Fatalf("statistics %q: %v, %v", tc.day, rows, err)
		}
		t.Log("statistics including zone checks", tc.day, time.Since(start))
	}
	sql, args, _, err = buildQueryRecordsSQL(user, queryRecordsArgs{activitySearchArgs: search, AllHistory: true}, fixedAgentToolNow())
	if err != nil {
		t.Fatal(err)
	}
	if rows := measure("records", sql, args); len(rows) == 0 || rows[0]["title"] != "Race ride" || rows[0]["matched_title"] != "Relay finish" {
		t.Errorf("unexpected record: %v", rows)
	}
}
