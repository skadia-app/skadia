package tools

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestActivityStatisticsFilters(t *testing.T) {
	f := newActivityFixture(t)
	const title = `Quarry 100%_\ Loop`
	const tag = "Trail Crew"
	otherBike := f.insertGear(t, "Other Bike", "bike", "bike", false)
	tagID := insertActivityToolTag(t, f.pool, f.userID, tag)

	activity := func(user string, year, hour int, sport, name string, parent any, distance float64) string {
		t.Helper()
		id := uuid.NewString()
		start := time.Date(year, time.June, 15, hour, 0, 0, 0, time.UTC)
		f.exec(t, `INSERT INTO activities
 (id,user_id,parent_id,started_at,sport_type,title,distance_m,elapsed_time_s,elevation_gain_m,avg_heart_rate,is_indoor)
 VALUES ($1,$2,$3,$4,$5,$6,$7,1800,50,130,false)`, id, user, parent, start, sport, name, distance)
		return id
	}
	linkTag := func(tagID string, ids ...string) {
		t.Helper()
		f.exec(t, `INSERT INTO activity_tags (activity_id,tag_id,assigned_by)
 SELECT unnest($1::uuid[]),$2,'manual'`, ids, tagID)
	}
	assign := func(user, gear, role string, ids ...string) {
		t.Helper()
		f.exec(t, `INSERT INTO activity_gear_assignments (activity_id,gear_id,role_key,user_id,source)
 SELECT unnest($1::uuid[]),$2,$3,$4,'manual'`, ids, gear, role, user)
	}

	// Only the secondary has the matching title. The two bike legs inherit
	// the parent's bike and carry the same tag. The running leg uses another bike.
	whole := activity(f.userID, 2024, 12, "multisport", "Mixed outing", nil, 25000)
	bike1 := activity(f.userID, 2024, 12, "cycling", "Approach", whole, 8000)
	bike2 := activity(f.userID, 2024, 13, "cycling", "Return", whole, 12000)
	run := activity(f.userID, 2024, 14, "running", "Run leg", whole, 5000)
	secondary := activity(f.userID, 2024, 12, "multisport", "Second recording", nil, 27000)
	f.exec(t, `UPDATE activities SET title_auto=$2,is_group_secondary=true WHERE id=$1`, secondary, title)
	f.exec(t, `INSERT INTO user_enrichment_settings (user_id,enable_auto_naming,auto_title_display_policy)
 VALUES ($1,false,'source_first') ON CONFLICT (user_id) DO UPDATE SET enable_auto_naming=false`, f.userID)
	f.exec(t, `WITH grp AS (
 INSERT INTO recording_groups (user_id,primary_activity_id,primary_choice) VALUES ($1,$2,'user') RETURNING id
 ) INSERT INTO recording_group_members (group_id,activity_id)
 SELECT grp.id,m.id FROM grp,unnest(ARRAY[$2,$3]::uuid[]) m(id)`, f.userID, whole, secondary)
	f.exec(t, `UPDATE activities SET lift_distance_m=4000,lift_ascent_m=50 WHERE id=$1`, bike1)
	linkTag(tagID, bike1, bike2)
	assign(f.userID, f.gearID, "primary", whole)
	assign(f.userID, otherBike, "primary", run)
	assign(f.userID, otherBike, "secondary", bike1)

	// Each row misses exactly one criterion.
	wrongTitle := activity(f.userID, 2025, 12, "cycling", "Quarry 100AB Loop", nil, 20000)
	wrongTag := activity(f.userID, 2025, 13, "cycling", title, nil, 20000)
	wrongGear := activity(f.userID, 2025, 14, "cycling", title, nil, 20000)
	shortRide := activity(f.userID, 2025, 15, "cycling", title, nil, 19000)
	linkTag(tagID, wrongTitle, wrongGear, shortRide)
	assign(f.userID, f.gearID, "primary", wrongTitle, wrongTag, shortRide)
	assign(f.userID, otherBike, "primary", wrongGear)

	other := f
	other.userID = f.insertUser(t)
	other.gearID = f.insertGearForUser(t, other.userID, "Fixture Bike", "bike", "bike", false)
	foreignRide := activity(other.userID, 2025, 12, "cycling", title, nil, 20000)
	linkTag(insertActivityToolTag(t, f.pool, other.userID, tag), foreignRide)
	assign(other.userID, other.gearID, "primary", foreignRide)

	criteria := map[string]any{
		"sport_type": "cycling", "is_indoor": false,
		"title_search": strings.ToLower(title), "tag_name": strings.ToLower(tag), "gear_id": f.gearID,
		"min_distance_km": 20.0, "max_distance_km": 20.0,
	}
	args := maps.Clone(criteria)
	for _, field := range []string{"title_search", "tag_name", "gear_id"} {
		args[field] = " " + args[field].(string) + " "
	}

	t.Run("combined with an empty year", func(t *testing.T) {
		result := checkActivityStatisticsFilterMetrics(t, f, args, criteria, [2]int64{1, 0}, true)
		first := result["period1"].(map[string]any)
		checkLiftPair(t, first, "total_distance_km", 16, 20)
		checkLiftPair(t, first, "total_elevation_m", 50, 100)
		checkMetricNumber(t, first["total_duration_s"], 3600)
		checkMetricNumber(t, first["avg_heart_rate"], 130)

		reversed := readActivityStatisticsFilter(t, f, "compare_periods", args,
			activityStatisticsComparisonDates(2025, 2024))
		checkCriteria(t, reversed, criteria)
		if !reflect.DeepEqual(reversed["period1"], result["period2"]) || !reflect.DeepEqual(reversed["period2"], first) {
			t.Errorf("reversed comparison = %v, want the same sides swapped from %v", reversed, result)
		}
		for _, bucket := range []string{"week", "month"} {
			dates := map[string]any{"date_from": "2024-01-01", "date_to": "2025-12-31", "metric": "total_distance"}
			series := readActivityStatisticsFilter(t, f, "aggregate_time_series", args, dates, map[string]any{"bucket": bucket})
			stats := readActivityStatisticsFilter(t, f, "aggregate_stats", args, dates, map[string]any{"group_by": bucket})
			if !reflect.DeepEqual(series["data"], stats["data"]) || len(series["data"].([]map[string]any)) != 1 {
				t.Errorf("%s series = %v, want grouped statistics %v", bucket, series["data"], stats["data"])
			}
		}
	})

	for _, field := range []string{"title_search", "tag_name", "gear_id", "min_distance_km"} {
		t.Run("without "+field, func(t *testing.T) {
			filters := maps.Clone(criteria)
			delete(filters, field)
			checkActivityStatisticsFilterCounts(t, f, filters, [2]int64{1, 1})
		})
	}
	for _, tc := range []struct {
		field string
		value any
		count [2]int64
	}{
		{"title_search", criteria["title_search"], [2]int64{1, 3}},
		{"tag_name", criteria["tag_name"], [2]int64{1, 3}},
		{"gear_id", f.gearID, [2]int64{1, 3}},
		{"min_distance_km", 20.01, [2]int64{0, 0}},
		{"max_distance_km", 19.99, [2]int64{0, 1}},
	} {
		t.Run("only "+tc.field, func(t *testing.T) {
			checkActivityStatisticsFilterCounts(t, f, map[string]any{"sport_type": "cycling", tc.field: tc.value}, tc.count)
		})
	}

	t.Run("blank filters", func(t *testing.T) {
		filters := map[string]any{"sport_type": "cycling"}
		checkActivityStatisticsFilterCounts(t, f, filters, [2]int64{1, 4})
		blank := maps.Clone(filters)
		blank["title_search"], blank["tag_name"], blank["gear_id"] = " ", " ", " "
		checkActivityStatisticsFilterMetrics(t, f, blank, filters, [2]int64{1, 4}, false)
	})

	t.Run("account and exact tag", func(t *testing.T) {
		foreign := maps.Clone(criteria)
		foreign["gear_id"] = other.gearID
		checkActivityStatisticsFilterCounts(t, f, foreign, [2]int64{0, 0})
		checkActivityStatisticsFilterCounts(t, other, criteria, [2]int64{0, 0})
		checkActivityStatisticsFilterCounts(t, other, foreign, [2]int64{0, 1})

		partialTag := maps.Clone(criteria)
		partialTag["tag_name"] = "trail"
		checkActivityStatisticsFilterCounts(t, f, partialTag, [2]int64{0, 0})
	})

	t.Run("commute on another recording", func(t *testing.T) {
		f.exec(t, `UPDATE activities SET visited_country_codes='{DE}',is_commute=true WHERE id=$1`, secondary)
		for _, source := range []string{"flag", "system tag", "neither"} {
			if source == "system tag" {
				f.exec(t, `UPDATE activities SET is_commute=false WHERE id=$1`, secondary)
				f.exec(t, `WITH tag AS (INSERT INTO tags(user_id,name,color,is_system,system_code)
                    VALUES ($1,'Commute','#112233',true,'is_commute') RETURNING id)
                    INSERT INTO activity_tags(activity_id,tag_id,assigned_by) SELECT $2,id,'manual' FROM tag`, f.userID, secondary)
			}
			if source == "neither" {
				f.exec(t, `DELETE FROM activity_tags WHERE activity_id=$1`, secondary)
			}
			for _, want := range []bool{true, false} {
				filters := maps.Clone(criteria)
				filters["is_commute"], filters["country_codes"] = want, []string{"DE"}
				input := maps.Clone(filters)
				input["country_codes"] = []string{"de", "DE"}
				var counts [2]int64
				if want == (source != "neither") {
					counts[0] = 1
				}
				checkActivityStatisticsFilterMetrics(t, f, input, filters, counts, false)
			}
		}
	})

	t.Run("both years and primary gear override", func(t *testing.T) {
		f.exec(t, `UPDATE activities SET distance_m=20000 WHERE id=$1`, shortRide)
		result := checkActivityStatisticsFilterMetrics(t, f, args, criteria, [2]int64{1, 1}, true)
		second := result["period2"].(map[string]any)
		checkLiftPair(t, second, "total_distance_km", 20, 20)
		checkLiftPair(t, second, "total_elevation_m", 50, 50)
		checkMetricNumber(t, second["total_duration_s"], 1800)
		checkMetricNumber(t, second["avg_heart_rate"], 130)

		f.exec(t, `UPDATE activity_gear_assignments SET role_key='primary' WHERE activity_id=$1 AND gear_id=$2`, bike1, otherBike)
		for _, tc := range []struct {
			gear          string
			net, recorded float64
		}{
			{f.gearID, 12, 12},
			{otherBike, 4, 8},
		} {
			filters := map[string]any{"sport_type": "cycling", "gear_id": tc.gear}
			series := readActivityStatisticsFilter(t, f, "aggregate_time_series", filters,
				map[string]any{"date_from": "2024-01-01", "date_to": "2024-12-31", "bucket": "year", "metric": "total_distance"})
			rows := series["data"].([]map[string]any)
			if len(rows) != 1 {
				t.Fatalf("gear %s: %v", tc.gear, rows)
			}
			checkLiftPair(t, rows[0], "value", tc.net, tc.recorded)
			comparison := readActivityStatisticsFilter(t, f, "compare_periods", filters, activityStatisticsComparisonDates(2024, 2025))
			checkLiftPair(t, comparison["period1"].(map[string]any), "total_distance_km", tc.net, tc.recorded)
		}
	})

	t.Run("literal title characters", func(t *testing.T) {
		// A single broken escape must be enough for a false match.
		for _, decoy := range []string{`Quarry 100X_\ Loop`, `Quarry 100%X\ Loop`, `Quarry 100%_ Loop`} {
			activity(f.userID, 2025, 16, "cycling", decoy, nil, 20000)
		}
		checkActivityStatisticsFilterCounts(t, f, map[string]any{"title_search": strings.ToLower(title)}, [2]int64{1, 3})
	})

	t.Run("fractional distance boundary", func(t *testing.T) {
		f.exec(t, `UPDATE activities SET distance_m=2010 WHERE id=$1`, wrongTitle)
		filters := map[string]any{"title_search": "100AB", "max_distance_km": 2.01}
		stats := readActivityStatisticsFilter(t, f, "aggregate_stats", filters,
			map[string]any{"date_from": "2025-01-01", "date_to": "2025-12-31", "metric": "count"})
		// Follow aggregate_stats even if the km-to-m conversion rounds below 2010.
		count := stats["data"].([]map[string]any)[0]["activity_count"].(int64)
		checkActivityStatisticsFilterCounts(t, f, filters, [2]int64{0, count})
	})
}

func readActivityStatisticsFilter(t *testing.T, f activityFixture, tool string, parts ...map[string]any) map[string]any {
	t.Helper()
	args := map[string]any{}
	for _, part := range parts {
		maps.Copy(args, part)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return f.read(t, tool, string(raw))
}

func activityStatisticsComparisonDates(first, second int) map[string]any {
	return map[string]any{
		"period1_start": fmt.Sprintf("%d-01-01", first), "period1_end": fmt.Sprintf("%d-12-31", first),
		"period2_start": fmt.Sprintf("%d-01-01", second), "period2_end": fmt.Sprintf("%d-12-31", second),
	}
}

func checkActivityStatisticsFilterCounts(t *testing.T, f activityFixture, criteria map[string]any, counts [2]int64) {
	t.Helper()
	checkActivityStatisticsFilterMetrics(t, f, criteria, criteria, counts, false)
}

func checkActivityStatisticsFilterMetrics(t *testing.T, f activityFixture, args, criteria map[string]any, counts [2]int64, allMetrics bool) map[string]any {
	t.Helper()
	compared := readActivityStatisticsFilter(t, f, "compare_periods", args, activityStatisticsComparisonDates(2024, 2025))
	checkCriteria(t, compared, criteria)
	for _, metric := range []struct {
		name, field string
		scale       float64
	}{
		{"count", "count", 1},
		{"total_distance", "total_distance_km", 1},
		{"total_elevation", "total_elevation_m", 1},
		{"total_duration", "total_duration_s", 3600},
		{"avg_heart_rate", "avg_heart_rate", 1},
	} {
		if !allMetrics && metric.name != "count" {
			break
		}
		result := readActivityStatisticsFilter(t, f, "aggregate_time_series", args,
			map[string]any{"date_from": "2024-01-01", "date_to": "2025-12-31", "metric": metric.name, "bucket": "year"})
		wantCriteria := maps.Clone(criteria)
		wantCriteria["date_from"], wantCriteria["date_to"] = "2024-01-01", "2025-12-31"
		checkCriteria(t, result, wantCriteria)
		series := result["data"].([]map[string]any)
		for i, count := range counts {
			year := 2024 + i
			from, to := fmt.Sprintf("%d-01-01", year), fmt.Sprintf("%d-12-31", year)
			side := compared[fmt.Sprintf("period%d", i+1)].(map[string]any)
			if side["range"] != from+" - "+to || side["count"] != count {
				t.Errorf("comparison %d = %v, want count %d for the year", year, side, count)
			}
			if count == 0 && !maps.Equal(side, map[string]any{
				"range": from + " - " + to, "count": int64(0), "total_duration_s": int64(0),
				"total_distance_km": 0.0, "total_elevation_m": 0.0, "avg_heart_rate": nil,
			}) {
				t.Errorf("empty comparison %d has unexpected fields: %v", year, side)
			}
			stats := readActivityStatisticsFilter(t, f, "aggregate_stats", args,
				map[string]any{"date_from": from, "date_to": to, "metric": metric.name})["data"].([]map[string]any)
			if len(stats) != 1 || stats[0]["activity_count"] != count {
				t.Fatalf("%s statistics %d = %v, want count %d", metric.name, year, stats, count)
			}
			row := stats[0]
			for _, suffix := range []string{"", "_with_lifts"} {
				got, gotKey := side[metric.field+suffix]
				want, wantKey := row["value"+suffix]
				switch {
				case gotKey != wantKey || (got == nil) != (want == nil):
					t.Errorf("%s%s comparison %d = %v, statistics = %v", metric.field, suffix, year, side, row)
				case got != nil:
					// These fixtures use integer kilometres and metres, so the
					// coarser comparison rounding does not change the result.
					checkMetricNumber(t, want, numberValue(got)/metric.scale)
				}
			}
			if count == 0 {
				continue
			}
			wantRow := maps.Clone(row)
			wantRow["period"] = from
			if len(series) == 0 || !reflect.DeepEqual(series[0], wantRow) {
				t.Fatalf("%s year %d series = %v, want next row %v", metric.name, year, series, wantRow)
			}
			series = series[1:]
		}
		if len(series) != 0 {
			t.Errorf("%s unexpected year rows: %v", metric.name, series)
		}
	}
	return compared
}

func TestActivityDistanceBoundsWithMissingValues(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `WITH parent AS (
        INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,'2024-06-15 12:00Z','multisport') RETURNING id
    )
    INSERT INTO activities(user_id,started_at,sport_type,distance_m,parent_id)
    SELECT $1,'2024-06-15 12:00Z','cycling',d,CASE WHEN leg THEN parent.id END FROM parent
    CROSS JOIN (VALUES (0,false),(NULL,false),(3000,true),(NULL,true)) rides(d,leg)`, f.userID)
	checkActivityStatisticsFilterCounts(t, f, map[string]any{}, [2]int64{3, 0})
	checkActivityStatisticsFilterCounts(t, f, map[string]any{"min_distance_km": 0.0}, [2]int64{2, 0})
	checkActivityStatisticsFilterCounts(t, f, map[string]any{"max_distance_km": 0.0}, [2]int64{1, 0})
	rows := f.read(t, "aggregate_time_series", `{"date_from":"2024-01-01","date_to":"2024-12-31","metric":"avg_distance","bucket":"year"}`)["data"].([]map[string]any)
	if len(rows) != 1 || rows[0]["value"] != 1.5 {
		t.Fatal(rows)
	}
}

func TestActivityGearOnlyOnTransition(t *testing.T) {
	f := newActivityFixture(t)
	f.exec(t, `WITH parent AS (
        INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,'2024-06-15 12:00Z','multisport') RETURNING id
    ), legs AS (
        INSERT INTO activities(user_id,parent_id,started_at,sport_type,avg_heart_rate)
        SELECT $1,parent.id,'2024-06-15 12:00Z',sport,140 FROM parent CROSS JOIN (VALUES ('transition'),('running')) parts(sport)
        RETURNING id,sport_type
    )
    INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key,source)
    SELECT $1,id,$2,'primary','manual' FROM legs WHERE sport_type='transition'`, f.userID, f.gearID)
	filters := map[string]any{"gear_id": f.gearID}
	for _, explicit := range []bool{false, true} {
		if explicit {
			filters["sport_type"] = "transition"
		}
		checkActivityStatisticsFilterCounts(t, f, filters, [2]int64{1, 0})
		side := readActivityStatisticsFilter(t, f, "compare_periods", filters, activityStatisticsComparisonDates(2024, 2025))["period1"].(map[string]any)
		if (!explicit && side["avg_heart_rate"] != nil) || (explicit && side["avg_heart_rate"] != 140.0) {
			t.Fatal(side)
		}
		for _, metric := range []string{"avg_heart_rate", "avg_speed", "avg_power"} {
			rows := readActivityStatisticsFilter(t, f, "aggregate_time_series", filters, map[string]any{
				"metric": metric, "bucket": "year", "date_from": "2024-01-01", "date_to": "2024-12-31",
			})["data"].([]map[string]any)
			if (!explicit && len(rows) != 0) || (explicit && (len(rows) != 1 || rows[0]["activity_count"] != int64(1))) {
				t.Fatalf("%s: %v", metric, rows)
			}
		}
	}
}
