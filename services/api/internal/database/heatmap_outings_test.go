package database

import (
	"context"
	"maps"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (f passageSourceFixture) group(ids ...string) string {
	f.t.Helper()
	group, err := f.db.CreateRecordingGroup(f.t.Context(), f.user, ids, ids[0], "")
	if err != nil {
		f.t.Fatal(err)
	}
	return group.ID
}

func (f passageSourceFixture) tileAt(zoom int, longitude float64, filters map[string]string, want ...string) mvt.Layers {
	f.t.Helper()
	params := map[string]string{"user_id": f.user}
	maps.Copy(params, filters)
	size := math.Exp2(float64(zoom))
	x := int((longitude + 180) / 360 * size)
	y := int((1 - math.Asinh(math.Tan(42*math.Pi/180))/math.Pi) / 2 * size)
	var tile []byte
	if err := f.db.Pool.QueryRow(f.t.Context(), "SELECT heatmap_lines_mvt($1,$2,$3,$4)", zoom, x, y, params).Scan(&tile); err != nil {
		f.t.Fatal(err)
	}
	if len(tile) == 0 && len(want) == 0 {
		return nil
	}
	layers, err := mvt.Unmarshal(tile)
	if err != nil || len(layers) != 1 || len(layers[0].Features) != len(want) {
		f.t.Fatalf("zoom %d filters %v: got %d layers, want %d lines, error %v", zoom, filters, len(layers), len(want), err)
	}
	var got []string
	for _, feature := range layers[0].Features {
		id, _ := feature.Properties["activity_id"].(string)
		got = append(got, id)
	}
	slices.Sort(got)
	if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		f.t.Fatalf("zoom %d filters %v: got recordings %v, want %v", zoom, filters, got, want)
	}
	return layers
}

func (f passageSourceFixture) tile(filters map[string]string, want ...string) mvt.Layers {
	f.t.Helper()
	return f.tileAt(12, 12, filters, want...)
}

func TestHeatmapOutingChanges(t *testing.T) {
	f := newPassageSourceFixture(t)
	ctx := t.Context()
	add := func() string { return f.track("running", passageSourceLine, nil, checkpointSecond(0)) }
	a, b, c, d := add(), add(), add(), add()
	beforeAndAfter := func(ids ...string) {
		t.Helper()
		f.tile(nil, ids...)
		applyCountingChanges(t, f.db, f.user)
		f.tile(nil, ids...)
	}
	beforeAndAfter(a, b, c, d)
	g, h := f.group(a, b), f.group(c, d)
	beforeAndAfter(a, c)
	for _, id := range []string{b, a} {
		if err := f.reader.RebuildActivityHeatmapAtomic(dbaccount.As(ctx, f.user), f.user, id); err != nil {
			t.Fatal(err)
		}
	}
	beforeAndAfter(a, c)
	preview, err := f.reader.GetTrackPreviews(dbaccount.As(ctx, f.user), f.user, model.TrackPreviewsRequest{ActivityIDs: []string{a, b}, Limit: 10})
	if err != nil || preview.Total != 1 || preview.Items[0].ID != a {
		t.Fatal("expected a single grouped preview", err)
	}
	if err := f.db.SetRecordingGroupPrimary(ctx, f.user, g, b); err != nil {
		t.Fatal(err)
	}
	beforeAndAfter(b, c)
	merged, err := f.db.MergeRecordingGroups(ctx, f.user, g, h, []string{a, b, c, d})
	if err != nil {
		t.Fatal(err)
	}
	beforeAndAfter(*merged.PrimaryActivityID)
	if err := f.db.RemoveRecordingGroupMember(ctx, g, d); err != nil {
		t.Fatal(err)
	}
	beforeAndAfter(*merged.PrimaryActivityID, d)
	if err := f.db.DeleteActivity(ctx, f.user, *merged.PrimaryActivityID); err != nil {
		t.Fatal(err)
	}
	remaining, err := f.db.GetRecordingGroup(ctx, g)
	if err != nil || remaining == nil || remaining.PrimaryActivityID == nil {
		t.Fatal("expected two remaining devices", err)
	}
	beforeAndAfter(*remaining.PrimaryActivityID, d)
	if err := f.db.DissolveRecordingGroup(ctx, f.user, g); err != nil {
		t.Fatal(err)
	}
	beforeAndAfter(slices.DeleteFunc([]string{a, b, c, d}, func(id string) bool { return id == *merged.PrimaryActivityID })...)
}

func TestHeatmapOutingDevice(t *testing.T) {
	f := newPassageSourceFixture(t)
	a := f.track("cycling", "LINESTRING(13 42,13.003 42)", nil, checkpointSecond(30))
	b := f.track("cycling", passageSourceLine, nil, checkpointSecond(10))
	c := f.track("cycling", passageSourceLine, nil, checkpointSecond(20))
	g := f.group(a, b, c)
	for _, zoom := range []int{10, 12, 14} {
		f.tileAt(zoom, 13, nil, a)
		f.tileAt(zoom, 12, nil)
	}
	f.sources(nil, 3)
	f.exec("UPDATE activities SET has_gps=false WHERE id=$1", a)
	f.tile(nil, b)
	f.sources(nil, 2)
	f.exec("UPDATE activities SET has_gps=true WHERE id=$1", a)
	f.exec("DELETE FROM heatmap_lines WHERE activity_id=$1", a)
	f.tile(nil, b)
	f.exec("DELETE FROM activity_tracks WHERE activity_id=$1", a)
	f.exec("UPDATE activities SET started_at=$1 WHERE id=$2", checkpointSecond(10), c)
	f.tile(nil, min(b, c))
	f.exec("UPDATE activities SET is_virtual=true WHERE id=$1", a)
	f.tile(nil)
	f.sources(nil, 0)
	f.exec("UPDATE activities SET is_virtual=false,exclude_from_heatmap=false WHERE id=$1", a)
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", b)
	f.tile(nil, c)
	if err := f.db.SetRecordingGroupPrimary(t.Context(), f.user, g, b); err != nil {
		t.Fatal(err)
	}
	f.tile(nil)
	f.exec("UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", b)
	f.tile(nil, b)
}

func TestHeatmapOutingFilters(t *testing.T) {
	f := newPassageSourceFixture(t)
	a := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	b := f.track("cycling", passageSourceLine, nil, checkpointSecond(86400))
	f.group(a, b)
	f.exec("UPDATE activities SET visited_country_codes='{DE}',is_commute=true WHERE id=$1", a)
	f.exec("UPDATE activities SET visited_country_codes='{FR}',is_electric=true,sub_type='road' WHERE id=$1", b)
	add := func(id string) (string, string) {
		tag, gear := uuid.NewString(), uuid.NewString()
		f.exec("INSERT INTO tags(id,user_id,name) VALUES($1,$2,$3)", tag, f.user, "tag-"+tag[:6])
		f.exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", id, tag)
		f.exec("INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,$3,'bike','bike')", gear, f.user, "gear-"+gear[:6])
		f.exec("INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key) VALUES($1,$2,$3,'primary')", f.user, id, gear)
		return tag, gear
	}
	tagA, gearA := add(a)
	tagB, gearB := add(b)
	for key, value := range map[string]string{"sport_type": "cycling", "sub_type": "road", "is_electric": "true", "is_commute": "false", "country_codes": "FR", "date_from": "2025-01-02", "include_gear": gearB, "exclude_gear": gearA, "exclude_tags": tagB} {
		filter := map[string]string{key: value}
		f.tile(filter)
		f.sources(filter, 0)
	}
	f.tile(map[string]string{"sport_type": ""})
	f.tile(map[string]string{"exclude_tags": tagA})
	f.tile(map[string]string{"include_tags": tagB, "exclude_tags": tagA})
	f.tile(map[string]string{"user_id": uuid.NewString()})
	f.tile(map[string]string{"include_tags": uuid.NewString()})
	filter := map[string]string{"include_tags": uuid.NewString() + "," + tagB, "include_gear": gearA, "is_commute": "true", "date_to": "2025-01-01", "date_from": "2025-01-01", "country_codes": "DE"}
	f.tile(filter, a)
	f.sources(filter, 2)
	// The stored day can differ from a fresh timestamp cast.
	f.exec("UPDATE heatmap_lines SET activity_date='2025-01-03' WHERE activity_id=$1", a)
	f.tile(filter)
	f.sources(filter, 0)
	filter["date_from"], filter["date_to"] = "2025-01-03", "2025-01-03"
	filter["sport_type"] = "running"
	f.tile(filter, a)
	if _, ok := f.sources(filter, 1)[a]; !ok {
		t.Fatal("wrong sport admitted")
	}
}

func TestHeatmapOutingLegs(t *testing.T) {
	f := newPassageSourceFixture(t)
	whole := f.track("multisport", passageSourceLine, nil, checkpointSecond(0))
	first := f.track("running", "LINESTRING(12 42,12.001 42)", whole, checkpointSecond(0))
	second := f.track("cycling", "LINESTRING(12.001 42,12.002 42,12.003 42)", whole, checkpointSecond(20))
	transition := f.track("transition", "LINESTRING(12.001 42,12.0011 42)", whole, checkpointSecond(10))
	f.exec("UPDATE activities SET has_gps=false WHERE id=$1", transition)
	f.tile(nil, whole)
	f.tile(map[string]string{"sport_type": "running,cycling"}, whole)
	f.tile(map[string]string{"sport_type": "running"}, first)
	f.tile(map[string]string{"sport_type": "cycling"}, second)
	gear := uuid.NewString()
	f.exec("INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Road bike','bike','bike')", gear, f.user)
	f.exec("INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key) VALUES($1,$2,$3,'primary')", f.user, second, gear)
	f.exec("UPDATE activities SET is_electric=true,sub_type='road' WHERE id=$1", second)
	f.tile(map[string]string{"sport_type": "running", "include_gear": gear})
	f.tile(map[string]string{"sport_type": "running", "is_electric": "true"})
	f.tile(map[string]string{"sport_type": "cycling:road", "include_gear": gear, "is_electric": "true"}, second)
	other := f.track("cycling", passageSourceLine, nil, checkpointSecond(0))
	f.group(whole, other)
	f.tile(nil, whole)
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", second)
	f.tile(nil, first)
	f.tile(map[string]string{"sport_type": "cycling"})
	if _, ok := f.sources(nil, 1)[first]; !ok {
		t.Fatal("a whole track exposed an excluded leg")
	}
	f.exec("UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", second)
	f.exec("DELETE FROM heatmap_lines WHERE activity_id=$1", whole)
	f.tile(nil, first, second)
}

func TestHeatmapOutingFusion(t *testing.T) {
	f := newPassageSourceFixture(t)
	a := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	b := f.track("running", passageSourceLine, nil, checkpointSecond(1))
	g := f.group(a, b)
	group := recordingFixture{t: t, db: f.db, user: f.user}
	group.fuseKeepingMembers(FusionMembership{MergedID: a, SourceID: b, FieldKey: "gps"})
	f.tile(nil, a)
	f.sources(nil, 1)
	if err := f.db.SetRecordingGroupPrimary(t.Context(), f.user, g, b); err != nil {
		t.Fatal(err)
	}
	f.tile(nil, b)
	outside := f.track("running", passageSourceLine, nil, checkpointSecond(2))
	f.exec("DELETE FROM activity_fusion_memberships WHERE merged_id=$1", a)
	group.fuseKeepingMembers(FusionMembership{MergedID: outside, SourceID: b, FieldKey: "gps"})
	f.tile(nil, outside)
	f.sources(nil, 1)
}

func TestHeatmapOutingCoverage(t *testing.T) {
	f := newPassageSourceFixture(t)
	a := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	b := f.track("running", "LINESTRING(13 42,13.003 42)", nil, checkpointSecond(1))
	coverage := func() []string {
		t.Helper()
		ctx := dbaccount.As(t.Context(), f.user)
		got, area, err := f.reader.GetTerraIncognitaCoverageCached(ctx, f.user, 100)
		if err != nil || len(got) != 5 {
			t.Fatal("cached coverage", err)
		}
		want, size, err := f.db.GetTerraIncognitaCoverage(t.Context(), f.user, 100)
		if err != nil || !slices.Equal(got, want) || area != size {
			t.Fatal("stale coverage", err)
		}
		return got
	}
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", a)
	previous := coverage()
	// An older instance has replaced the key and written its own rings.
	f.exec("UPDATE terra_incognita_cache SET heatmap_count=1,rings=array_fill('old'::text,ARRAY[5]) WHERE user_id=$1", f.user)
	coverage()
	f.exec("UPDATE activities SET exclude_from_heatmap=id=$1 WHERE user_id=$2", b, f.user)
	if slices.Equal(previous, coverage()) {
		t.Fatal("same line count hid a change of outing")
	}
	f.exec("UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", b)
	f.group(a, b)
	both := coverage()
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", a)
	f.tile(nil)
	f.sources(nil, 0)
	if slices.Equal(both, coverage()) {
		t.Fatal("excluded group still explored")
	}
	f.exec("UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", a)
	f.tile(nil, a)
	f.sources(nil, 2)
	if !slices.Equal(both, coverage()) {
		t.Fatal("group not immediately restored")
	}
}

// An automation that excludes a recording hides it at once and leaves the
// lines alone.
func TestHeatmapOutingExcludedByRule(t *testing.T) {
	f := newPassageSourceFixture(t)
	id := f.track("running", passageSourceLine, nil, checkpointSecond(0))
	for _, excluded := range []bool{true, false} {
		var changes RuleChanges
		_, changed, err := f.db.ApplyRuleChangeWithOptions(t.Context(), f.user, id, "exclude_from_heatmap", excluded, RuleChangeOptions{Changes: &changes})
		if err != nil || !changed || changes != (RuleChanges{Sidecar: true}) {
			t.Fatalf("excluded=%t: changed=%t, %+v, %v", excluded, changed, changes, err)
		}
		if excluded {
			f.tile(nil)
			f.sources(nil, 0)
		} else {
			f.tile(nil, id)
			f.sources(nil, 1)
		}
	}
}

// A small tile looks up the recordings it shows by key and does not read the
// whole account. A new account need not have statistics yet.
func TestHeatmapLinesReadersSmallTile(t *testing.T) {
	f := newPassageSourceFixture(t)
	inside := f.track("cycling", passageSourceLine, nil, checkpointSecond(0))
	f.exec(`WITH a AS (
	    INSERT INTO activities(user_id,started_at,sport_type,has_gps)
	    SELECT $1,'2025-01-02'::date+i,'cycling',true FROM generate_series(1,512) i RETURNING id
	)
	INSERT INTO heatmap_lines(user_id,activity_id,sport_type,geom,geom_3857,activity_date)
	SELECT $1,id,'cycling',g,ST_Transform(g,3857),'2025-01-02' FROM a,
	    ST_GeomFromText('LINESTRING(20 41,20.003 41)',4326) g`, f.user)
	var outside string
	if err := f.db.Pool.QueryRow(t.Context(), "SELECT id::text FROM activities WHERE user_id=$1 AND id<>$2 LIMIT 1", f.user, inside).Scan(&outside); err != nil {
		t.Fatal(err)
	}
	f.group(inside, outside)
	size := math.Exp2(12)
	x, y := int((12.0+180)/360*size), int((1-math.Asinh(math.Tan(42*math.Pi/180))/math.Pi)/2*size)
	check := func(step string, prepare func(tx pgx.Tx) error) {
		t.Helper()
		const counter = `SELECT sum(seq_tup_read+COALESCE(idx_tup_fetch,0))::int FROM pg_stat_xact_user_tables
			WHERE relname IN ('activities','heatmap_lines')`
		err := pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error {
			if err := prepare(tx); err != nil {
				return err
			}
			// The counters can still hold reads of earlier transactions.
			var bytes, before, visited int
			if err := tx.QueryRow(t.Context(), counter).Scan(&before); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), `SELECT length(heatmap_lines_mvt(12,$1,$2,json_build_object('user_id',$3::text,'sport_type','cycling')))`, x, y, f.user).Scan(&bytes); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), counter).Scan(&visited); err != nil {
				return err
			}
			visited -= before
			t.Logf("%s: %d rows read", step, visited)
			if bytes == 0 || visited == 0 || visited >= 512 {
				t.Errorf("%s: a tile of %d bytes read %d activity and line rows", step, bytes, visited)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Set what the planner knows in the transaction that reads. Statistics of
	// other tests, or collected while the rows above were added, would decide
	// otherwise: after the first line alone, every line seems to be in this tile.
	// One row in a table of many pages stays out. Then no setting of the
	// function keeps the shared views from reading the whole table.
	const tables = "'{activities,heatmap_lines,recording_groups,recording_group_members}'::regclass[]"
	for _, known := range []struct {
		step        string
		rows, pages int
	}{{"without statistics", -1, 0}, {"statistics of an empty table", 0, 1}, {"statistics of a small table", 20, 1}} {
		check(known.step, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "DELETE FROM pg_statistic WHERE starelid = ANY("+tables+")"); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `UPDATE pg_class SET reltuples=$1,relpages=$2 WHERE oid IN (
				SELECT unnest(ARRAY[indrelid,indexrelid]) FROM pg_index WHERE indrelid = ANY(`+tables+`))`, known.rows, known.pages)
			return err
		})
	}
	check("with statistics", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), "ANALYZE activities, heatmap_lines, recording_groups, recording_group_members")
		return err
	})

	// A tile that shows everything chooses the same device.
	f.tile(nil, inside)
	var drawn int
	var winner bool
	err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*), bool_or(activity_id=$2) AND NOT bool_or(activity_id=$3)
		FROM skadia_map_matches($1, ARRAY(SELECT activity_id FROM heatmap_lines WHERE user_id=$1), '{}', true)`,
		f.user, inside, outside).Scan(&drawn, &winner)
	if err != nil || drawn != 512 || !winner {
		t.Fatalf("dense tile: %d recordings, correct winner %v, %v", drawn, winner, err)
	}
}

// The whole track stands for its legs if all of them match, or if it matches
// itself and none of them has a matching track. Only an excluded leg takes it
// away: one without GPS or a virtual one has nothing to hide.
func TestHeatmapOutingWholeTrack(t *testing.T) {
	const first, second = "LINESTRING(12 42,12.001 42)", "LINESTRING(12.001 42,12.002 42,12.003 42)"
	for _, tc := range []struct {
		name, change string // the second leg is $1, the whole activity $2
		// Recordings drawn without a filter, for the whole activity's own sport,
		// for that and the first leg, for the first leg and for the second.
		none, own, mixed, first, second string
		// The search needs the legs to prove the whole track.
		search, searchOwn string
	}{
		{"all visible", "", "whole", "whole", "first", "first", "second", "whole", "whole"},
		{"no GPS", "UPDATE activities SET has_gps=false WHERE id=$1", "whole", "whole", "first", "first", "", "first", ""},
		{"virtual", "UPDATE activities SET is_virtual=true WHERE id=$1", "whole", "whole", "first", "first", "", "first", ""},
		{"no line", "DELETE FROM heatmap_lines WHERE activity_id=$1", "whole", "whole", "first", "first", "", "first", ""},
		{"excluded", "UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", "first", "", "first", "first", "", "first", ""},
		{"no leg with GPS", "UPDATE activities SET has_gps=false WHERE $1<>$2::uuid AND parent_id=$2", "whole", "whole", "whole", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPassageSourceFixture(t)
			whole := f.track("multisport", passageSourceLine, nil, checkpointSecond(0))
			ids := map[string]string{
				"whole": whole, "first": f.track("running", first, whole, checkpointSecond(0)), "second": f.track("cycling", second, whole, checkpointSecond(20)),
			}
			transition := f.track("transition", "LINESTRING(12.001 42,12.0011 42)", whole, checkpointSecond(10))
			f.exec("UPDATE activities SET has_gps=false WHERE id=$1", transition)
			if tc.change != "" {
				args := []any{ids["second"], whole}
				if !strings.Contains(tc.change, "$2") {
					args = args[:1]
				}
				f.exec(tc.change, args...)
			}
			want := func(name string) []string {
				if name == "" {
					return nil
				}
				return []string{ids[name]}
			}
			f.tile(nil, want(tc.none)...)
			for sports, drawn := range map[string]string{"multisport": tc.own, "multisport,running": tc.mixed, "running": tc.first, "cycling": tc.second} {
				f.tile(map[string]string{"sport_type": sports}, want(drawn)...)
			}
			searched := func(filters map[string]string, name string) {
				t.Helper()
				got := f.sources(filters, len(want(name)))
				for _, id := range want(name) {
					if _, ok := got[id]; !ok {
						t.Errorf("search %v misses the %s recording", filters, name)
					}
				}
			}
			searched(map[string]string{"sport_type": "multisport"}, tc.searchOwn)
			searched(map[string]string{"sport_type": "running"}, tc.first)
			searched(map[string]string{"sport_type": "cycling"}, tc.second)
			if tc.search == "first" {
				searched(nil, tc.search)
			}
		})
	}
}

// What is drawn does not depend on which other recordings a tile shows, also
// for groups of an earlier version.
func TestHeatmapOutingCandidates(t *testing.T) {
	f := newPassageSourceFixture(t)
	r := rand.New(rand.NewSource(7)) //nolint:gosec // repeatable sample
	sports := []string{"running", "cycling", "hiking"}
	tag, gear := uuid.NewString(), uuid.NewString()
	f.exec("INSERT INTO tags(id,user_id,name) VALUES($1,$2,'Day trip')", tag, f.user)
	f.exec("INSERT INTO gear(id,user_id,name,type,scope) VALUES($1,$2,'Road bike','bike','bike')", gear, f.user)
	var all []string
	decorate := func(id string) {
		all = append(all, id)
		for _, change := range []struct {
			share float64
			sql   string
		}{
			{.15, "UPDATE activities SET exclude_from_heatmap=true WHERE id=$1"},
			{.08, "UPDATE activities SET is_virtual=true WHERE id=$1"},
			{.12, "UPDATE activities SET has_gps=false WHERE id=$1"},
			{.12, "DELETE FROM heatmap_lines WHERE activity_id=$1"},
			{.3, "UPDATE activities SET is_commute=true,visited_country_codes='{DE}' WHERE id=$1"},
			{.3, "INSERT INTO activity_tags(activity_id,tag_id) SELECT $1,id FROM tags WHERE id='" + tag + "'"},
			{.4, "INSERT INTO activity_gear_assignments(user_id,activity_id,gear_id,role_key) SELECT user_id,$1,id,'primary' FROM gear WHERE id='" + gear + "'"},
		} {
			if r.Float64() < change.share {
				f.exec(change.sql, id)
			}
		}
	}
	for n := range 20 {
		var tops []string
		for range 1 + r.Intn(3) {
			at := checkpointSecond(n*86400 + r.Intn(3)*40000)
			if r.Float64() >= .35 {
				tops = append(tops, f.track(sports[r.Intn(3)], passageSourceLine, nil, at))
				continue
			}
			whole := f.track("multisport", passageSourceLine, nil, at)
			for _, line := range []string{"LINESTRING(12 42,12.001 42)", "LINESTRING(12.001 42,12.003 42)"} {
				decorate(f.track(sports[r.Intn(3)], line, whole, at))
			}
			tops = append(tops, whole)
		}
		if len(tops) > 1 {
			f.group(tops...)
		}
		for _, id := range tops {
			decorate(id)
		}
	}
	// An earlier version could store a leg as the primary of a group.
	parent := f.track("multisport", passageSourceLine, nil, checkpointSecond(0))
	leg, second := f.track("running", passageSourceLine, parent, checkpointSecond(0)), f.track("running", passageSourceLine, nil, checkpointSecond(0))
	if err := pgx.BeginFunc(t.Context(), f.db.Pool, func(tx pgx.Tx) error {
		// Skip the check that now refuses such a group.
		if _, err := tx.Exec(t.Context(), "SET LOCAL session_replication_role=replica"); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `WITH g AS (INSERT INTO recording_groups(user_id,primary_activity_id,primary_choice) VALUES($1,$2,'user') RETURNING id)
			INSERT INTO recording_group_members(group_id,activity_id) SELECT id,member FROM g,unnest(ARRAY[$2,$3]::uuid[]) member`, f.user, leg, second)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	all = append(all, parent, leg, second)

	for _, filter := range []string{
		`{}`, `{"sport_type":"running"}`, `{"sport_type":"multisport"}`, `{"is_commute":"true"}`,
		`{"exclude_tags":"` + tag + `"}`, `{"include_gear":"` + gear + `","sport_type":"running,hiking"}`,
	} {
		for _, draw := range []bool{true, false} {
			var together, alone []string
			var several int
			if err := f.db.Pool.QueryRow(t.Context(), `SELECT
				ARRAY(SELECT m::text FROM skadia_map_matches($1,$2,$3,$4) m ORDER BY 1),
				ARRAY(SELECT m::text FROM unnest($2::uuid[]) x CROSS JOIN LATERAL skadia_map_matches($1,ARRAY[x],$3,$4) m WHERE m.activity_id=x ORDER BY 1),
				(SELECT count(*) FROM (SELECT FROM skadia_map_matches($1,$2,$3,true) GROUP BY outing_id
					HAVING count(DISTINCT top_id)>1 OR (bool_or(activity_id=top_id) AND count(*)>1)) x)`,
				f.user, all, filter, draw).Scan(&together, &alone, &several); err != nil {
				t.Fatal(err)
			}
			if len(together) == 0 || several != 0 || !slices.Equal(together, alone) {
				t.Errorf("%s, draw %t: %d recordings together, %d alone, %d outings drawn more than once", filter, draw, len(together), len(alone), several)
			}
		}
	}
}

// One calculation per account runs at a time while the recordings keep
// changing, and nobody gets an area from before the own request.
func TestHeatmapOutingCoverageOnce(t *testing.T) {
	f := newPassageSourceFixture(t)
	ids := []string{
		f.track("running", passageSourceLine, nil, checkpointSecond(0)),
		f.track("running", "LINESTRING(13 42,13.003 42)", nil, checkpointSecond(1)),
		f.track("running", "LINESTRING(14 42,14.003 42)", nil, checkpointSecond(2)),
	}
	name := "terra_writes_" + strings.ReplaceAll(f.user, "-", "")
	f.exec(`CREATE TABLE ` + name + `(alone boolean)`)
	t.Cleanup(func() {
		if _, err := f.db.Pool.Exec(context.WithoutCancel(t.Context()), `DROP FUNCTION `+name+`() CASCADE; DROP TABLE `+name); err != nil {
			t.Error(err)
		}
	})
	// Each calculation ends with a slow write. Two at once meet in the lock.
	f.exec(`CREATE FUNCTION ` + name + `() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN
		IF NEW.user_id = '` + f.user + `' THEN
			INSERT INTO public.` + name + ` VALUES (pg_try_advisory_xact_lock(hashtextextended(NEW.user_id, 0)));
			PERFORM pg_sleep(0.5);
		END IF;
		RETURN NEW;
	END $$`)
	f.exec(`CREATE TRIGGER ` + name + ` BEFORE INSERT ON terra_incognita_cache FOR EACH ROW EXECUTE FUNCTION ` + name + `()`)

	type answer struct {
		rings []string
		err   error
	}
	var answers []chan answer
	for n := range 6 {
		f.exec("UPDATE activities SET exclude_from_heatmap=(id=$1) WHERE user_id=$2", ids[n%3], f.user)
		done := make(chan answer, 1)
		answers = append(answers, done)
		go func() {
			rings, _, err := f.reader.GetTerraIncognitaCoverageCached(dbaccount.As(t.Context(), f.user), f.user, 100)
			done <- answer{rings, err}
		}()
		time.Sleep(60 * time.Millisecond)
	}
	want, _, err := f.db.GetTerraIncognitaCoverage(t.Context(), f.user, 100)
	if err != nil {
		t.Fatal(err)
	}
	for n, done := range answers {
		got := <-done
		if got.err != nil || n == len(answers)-1 && !slices.Equal(got.rings, want) {
			t.Errorf("request %d got an old area or failed: %v", n, got.err)
		}
	}
	var writes int
	var alone bool
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*), bool_and(alone) FROM `+name).Scan(&writes, &alone); err != nil {
		t.Fatal(err)
	}
	if !alone || writes == 0 || writes >= len(answers) {
		t.Errorf("%d calculations for %d requests, one at a time: %t", writes, len(answers), alone)
	}
}

func TestHeatmapOutingAccount(t *testing.T) {
	f, other := newPassageSourceFixture(t), newPassageSourceFixture(t)
	second := f.track("cycling", passageSourceLine, nil, checkpointSecond(0))
	foreign := other.track("cycling", passageSourceLine, nil, checkpointSecond(0))
	tag := uuid.NewString()
	other.exec("INSERT INTO tags(id,user_id,name) VALUES($1,$2,'Day trip')", tag, other.user)
	other.exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", foreign, tag)
	f.tile(map[string]string{"include_tags": tag})
	f.tile(nil, second)
	// A legacy reference to another account cannot authorize the secondary.
	f.exec(`WITH g AS (
		INSERT INTO recording_groups(user_id,primary_activity_id,primary_choice)
		VALUES($1,$2,'user') RETURNING id)
		INSERT INTO recording_group_members(group_id,activity_id)
		SELECT id,member FROM g,unnest(ARRAY[$2,$3]::uuid[]) member`, other.user, foreign, second)
	f.tile(nil)
	f.sources(nil, 0)
	var roles []string
	if err := f.db.Pool.QueryRow(t.Context(), `SELECT ARRAY(SELECT id FROM skadia_rules.identities
		WHERE id IN ('account','tool_ro','tool_rw') AND (has_function_privilege(dbrole,'public.skadia_map_recordings(uuid,uuid[])','EXECUTE')
			OR has_function_privilege(dbrole,'public.skadia_map_matches(uuid,uuid[],json,boolean)','EXECUTE')))`).Scan(&roles); err != nil || !slices.Equal(roles, []string{"account"}) {
		t.Fatalf("map readers %v, %v", roles, err)
	}
}

func TestHeatmapOutingReturnJourney(t *testing.T) {
	f := newPassageSourceFixture(t)
	const loop = "LINESTRING(12 42,12.003 42,12 42)"
	a := f.track("running", loop, nil, checkpointSecond(0))
	b := f.track("running", loop, nil, checkpointSecond(600))
	f.tile(nil, a, b)
	for _, id := range []string{a, b} {
		if err := f.reader.RebuildActivityHeatmapAtomic(dbaccount.As(t.Context(), f.user), f.user, id); err != nil {
			t.Fatal(err)
		}
		var intact bool
		if err := f.db.Pool.QueryRow(t.Context(), `SELECT count(*)=1 AND bool_and(ST_OrderingEquals(geom,ST_GeomFromText($2,4326)))
		FROM heatmap_lines WHERE activity_id=$1`, id, loop).Scan(&intact); err != nil || !intact {
			t.Fatal("return path lost", err)
		}
	}
	for _, feature := range f.tile(nil, a, b)[0].Features {
		path, ok := feature.Geometry.(orb.LineString)
		if !ok || len(path) != 3 || path[0] != path[2] || path[0] == path[1] {
			t.Fatalf("out-and-back geometry changed in tile: %v", feature.Geometry)
		}
	}
}
