package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

const mapCircle = `{"center":[12,42],"radius_m":30}`
const mapCrossing = "LINESTRING(11.995 42,12.005 42)"

type mapFixture struct {
	t       *testing.T
	h       *Handler
	account string
}

func newMapFixture(t *testing.T) mapFixture {
	h, id, _ := trackPreviewsTestHandler(t)
	return mapFixture{t, h, id}
}

func (f mapFixture) boundReader() mapFixture {
	f.t.Helper()
	pool, accounts := strict.Open(f.t)
	return mapFixture{f.t, &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}, f.account}
}

func (f mapFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.h.DB.Pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f mapFixture) request(body string, status int, result any) int {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/activities/map-search", strings.NewReader(body))
	if f.account != "" {
		r = r.WithContext(context.WithValue(dbaccount.As(r.Context(), f.account), middleware.UserIDKey, f.account))
	}
	rr := httptest.NewRecorder()
	f.h.SearchMap(rr, r)
	if rr.Code != status || rr.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatalf("got %d %q, want %d: %.300s", rr.Code, rr.Header().Get("Cache-Control"), status, rr.Body.String())
	}
	if result != nil {
		if err := json.Unmarshal(rr.Body.Bytes(), result); err != nil {
			f.t.Fatal(err)
		}
	}
	return rr.Body.Len()
}

func mapBody(area, options string) string { return `{"mode":"area","area":` + area + options + `}` }

func (f mapFixture) page(area, options string, want int) model.MapSearchPage {
	f.t.Helper()
	var p model.MapSearchPage
	start := time.Now()
	size := f.request(mapBody(area, options), 200, &p)
	f.t.Logf("area %s: %d outings, %d bytes in %s", area, p.Total, size, time.Since(start))
	if p.Total != want || p.Revision == "" || p.Items == nil {
		f.t.Fatalf("got %d outings, want %d: %v", p.Total, want, p.Totals)
	}
	return p
}

func (f mapFixture) detail(area, id string, status int) model.MapSearchDetail {
	f.t.Helper()
	var d model.MapSearchDetail
	start := time.Now()
	size := f.request(mapBody(area, `,"outing_id":"`+id+`"`), status, &d)
	f.t.Logf("detail %s: %d bytes in %s", area, size, time.Since(start))
	return d
}

func (f mapFixture) track(sport, line string, parent any) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`WITH a AS (
  INSERT INTO activities(id,user_id,started_at,sport_type,parent_id,has_gps)
  VALUES($1,$2,'2026-03-20T08:00:00Z',$3,$4,true) RETURNING *
 ), t AS (
  INSERT INTO activity_tracks(activity_id,track_full) SELECT id,ST_GeomFromText($5,4326) FROM a RETURNING *
 )
 INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT a.user_id,a.id,a.sport_type,'2026-03-20',t.track_full,ST_Transform(t.track_full,3857) FROM a,t`, id, f.account, sport, parent, line)
	return id
}

func TestMapSearchValidation(t *testing.T) {
	f := mapFixture{t, &Handler{}, ""}
	f.request(mapBody(mapCircle, ""), 401, nil)
	f.account = uuid.NewString()
	f.request(strings.Repeat("x", maxTrackPreviewBodyBytes+1), 413, nil)
	for _, area := range []string{`{}`, `{"polygon":[[0,0],[1,1],[1,0],[0,1]]}`, `{"polygon":[[0,0],[1,1],[2,2],[0,0]]}`, `{"polygon":[[0,0],[1,1],[2,1],[1,0],[1,0]]}`, `{"polygon":[[0,0],[1,0],[0,1]],"center":[1,1],"radius_m":1}`, `{"center":[0,91],"radius_m":1}`, `{"center":[0,0,1],"radius_m":2}`, `{"center":[null,0],"radius_m":1}`, `{"center":[0,0],"radius_m":0}`, `{"center":[0,0],"radius_m":1e999}`} {
		f.request(mapBody(area, ""), 400, nil)
	}
	for _, opt := range []string{`"filters":{"user_id":"x"}`, `"filters":{"date_to":"2026-02-29"}`, `"filters":{"country_codes":"xy,"}`, `"filters":{"include_tags":"x"}`, `"filters":{"is_commute":"1"}`, `"mode":"area"`, `"anchor_id":"x"`, `"limit":0`, `"offset":1`, `"offset":-1`, `"limit":101`, `"controls":[]`, `"filters":null`} {
		f.request(mapBody(mapCircle, ","+opt), 400, nil)
	}
}

func TestMapSearchSpatial(t *testing.T) {
	f := newMapFixture(t)
	id := f.track("running", mapCrossing, nil)
	f.page(mapCircle, "", 1)
	f.page(`{"polygon":[[12,42],[12.001,42.001],[11.999,42.001]]}`, "", 1)
	f.page(`{"polygon":[[11.996,42.001],[11.996,42.002],[11.997,42.002]]}`, "", 0)
	f.page(mapCircle, `,"filters":{"teleport_threshold_m":"200"}`, 0)
	f.page(mapCircle, `,"filters":{"sport_type":""}`, 0)
	f.page(mapCircle, `,"filters":{"sport_type":"running:","date_from":"2026-03-20","date_to":"2026-03-20"}`, 1)
	f.page(mapCircle, `,"filters":{"date_from":"2026-03-21"}`, 0)
	d := f.detail(mapCircle, id, 200)
	if d.ID != id || len(d.Lines) != 1 || d.BBox != [4]float64{11.995, 42, 12.005, 42} {
		t.Fatalf("bad detail: %+v", d)
	}
	f.exec(`UPDATE activity_tracks SET track_full=ST_GeomFromText('LINESTRING(12.003 42,12.005 42)',4326) WHERE activity_id=$1`, id)
	f.detail(mapCircle, id, 404)
	f.page(mapCircle, "", 0)
	keep := f.detail(`{"center":[12.004,42],"radius_m":5}`, id, 200)
	if keep.BBox[0] < 12.003 {
		t.Fatalf("before trim: %v", keep.BBox)
	}
}

func (f mapFixture) manyTracks() {
	f.t.Helper()
	f.exec(`WITH a AS (
 INSERT INTO activities(user_id,started_at,sport_type,has_gps,distance_m,moving_time_s,elapsed_time_s,elevation_gain_m,exclude_from_totals)
 SELECT $1,'2026-03-20'::date+i,'running',true,case when i>1 then 100 end,case when i>2 then 0 end,case when i>1 then 10 end,NULL,true
 FROM generate_series(1,525) i RETURNING id,started_at
 ),t AS (
 INSERT INTO activity_tracks(activity_id,track_full)
 SELECT id,ST_Translate(ST_GeomFromText($2,4326),('2026-03-20'::date-started_at::date)*0.01,0) FROM a RETURNING *
 )
 INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT $1,a.id,'running',a.started_at::date,t.track_full,ST_Transform(t.track_full,3857) FROM a JOIN t ON t.activity_id=a.id`, f.account, mapCrossing)
}

func TestMapSearchPages(t *testing.T) {
	f := newMapFixture(t)
	f.manyTracks()
	const all = `{"polygon":[[5,41],[13,41],[13,43],[5,43]]}`
	f.page(`{"center":[11.99,42],"radius_m":10}`, "", 1)
	p := f.page(all, "", 525)
	if len(p.Items) != 50 || p.NextOffset == nil || *p.NextOffset != 50 || p.Totals.Distance.Count != 524 || *p.Totals.Distance.Sum != 52400 || p.Totals.Ascent.Sum != nil || p.Totals.Duration.Count != 524 || *p.Totals.Duration.Sum != 10 || p.Totals.ElapsedCount != 1 {
		t.Fatalf("totals %+v", p.Totals)
	}
	next := fmt.Sprintf(`,"offset":500,"revision":"%s"`, p.Revision)
	last := f.page(all, next, 525)
	if last.NextOffset != nil || len(last.Items) != 25 {
		t.Fatal("missing last page")
	}
	anchor := `,"anchor_id":"` + last.Items[20].ID + `"`
	if got := f.page(all, anchor, 525); got.Offset != 500 || got.Items[20].ID != last.Items[20].ID {
		t.Fatal("anchor")
	}
	f.exec(`UPDATE activities SET title='New title' WHERE id=$1`, p.Items[0].ID)
	f.request(mapBody(all, next), 409, nil)
	f.exec(`DELETE FROM activities WHERE id=$1`, last.Items[20].ID)
	if got := f.page(all, anchor, 524); got.Offset != 0 || got.Items[0].ID != p.Items[0].ID {
		t.Fatal("missing anchor")
	}
}

func TestMapSearchGroup(t *testing.T) {
	f := newMapFixture(t)
	primary := f.track("cycling", "LINESTRING(13 42,13.001 42)", nil)
	secondary := f.track("hiking", mapCrossing, nil)
	if _, err := f.h.DB.CreateRecordingGroup(t.Context(), f.account, []string{primary, secondary}, primary, ""); err != nil {
		t.Fatal(err)
	}
	p := f.page(mapCircle, "", 1)
	if p.Items[0].ID != primary || !slices.Equal(p.Items[0].TrackIDs, []string{secondary}) || p.Items[0].Sports[0].SportType != "hiking" {
		t.Fatalf("wrong group %+v", p.Items)
	}
	if d := f.detail(mapCircle, primary, 200); len(d.Lines) != 1 || d.Lines[0].TrackID != secondary {
		t.Fatal("selected outing lost the matching device")
	}
	f.detail(mapCircle, secondary, 404)
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", primary)
	f.detail(mapCircle, primary, 404)
	f.page(mapCircle, "", 0)
}

func TestMapSearchAccount(t *testing.T) {
	f, other := newMapFixture(t), newMapFixture(t)
	mine := f.track("cycling", mapCrossing, nil)
	theirs := other.track("cycling", mapCrossing, nil)
	f.exec(`WITH tag AS (INSERT INTO tags(user_id,name) VALUES($1,'Local') RETURNING id)
 INSERT INTO activity_tags(activity_id,tag_id) SELECT $2,id FROM tag`, f.account, mine)
	f.exec(`INSERT INTO activity_photos(user_id,activity_id,original_filename,content_type,file_size_bytes,is_video)
 VALUES($1,$2,'test.jpg','image/jpeg',100,false)`, f.account, mine)
	for _, client := range []mapFixture{f, f.boundReader()} {
		p := client.page(mapCircle, "", 1)
		if p.Items[0].ID != mine || len(p.Items[0].Tags) != 1 || p.Items[0].FirstPhoto == nil || p.Items[0].BBox != nil {
			t.Fatalf("bad preview: %+v", p.Items)
		}
		client.detail(mapCircle, theirs, 404)
		client.detail(mapCircle, mine, 200)
	}
	f.exec(`UPDATE activities SET is_virtual=true WHERE id=$1`, mine)
	f.page(mapCircle, "", 0)
}

// The owner finds all activities where they went, also inside privacy zones
// and with a map that is hidden from others. A pending refresh of what others
// see does not make the result incomplete.
func TestMapSearchPrivacy(t *testing.T) {
	f, other := newMapFixture(t), newMapFixture(t)
	through := f.track("cycling", mapCrossing, nil)
	inside := f.track("running", "LINESTRING(11.9999 42,12.0001 42)", nil)
	hidden := f.track("hiking", mapCrossing, nil)
	f.exec(`UPDATE activities SET hide_map=true WHERE id=$1`, hidden)
	f.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active)
 VALUES($1,'Zone','circle',ST_SetSRID(ST_Point(12,42),4326),150,true)`, f.account)
	f.exec(`INSERT INTO privacy_track_refreshes(user_id) VALUES($1)`, f.account)
	reader, stranger := f.boundReader(), other.boundReader()
	check := func(step string) {
		t.Helper()
		if p := reader.page(mapCircle, "", 3); p.Incomplete {
			t.Errorf("%s: incomplete", step)
		}
		for id, box := range map[string][4]float64{through: {11.995, 42, 12.005, 42}, inside: {11.9999, 42, 12.0001, 42}, hidden: {11.995, 42, 12.005, 42}} {
			d := reader.detail(mapCircle, id, 200)
			var g struct {
				Type        string
				Coordinates [][][2]float64
			}
			if len(d.Lines) != 1 || json.Unmarshal(d.Lines[0].Geometry, &g) != nil || len(g.Coordinates) != 1 || d.BBox != box {
				t.Errorf("%s: %s is cut: %+v", step, id, d)
			}
			stranger.detail(mapCircle, id, 404)
		}
		stranger.page(mapCircle, "", 0)
	}
	check("no stored mask")
	f.exec(`UPDATE activity_tracks t SET track_public=skadia_privacy_mask_track(t.track_full,skadia_privacy_zones_geom($1))
 FROM activities a WHERE a.id=t.activity_id AND a.user_id=$1`, f.account)
	check("stored mask")
}

func TestMapSearchMultisport(t *testing.T) {
	f := newMapFixture(t)
	parent := f.track("multisport", "LINESTRING(11.995 42,12 42,12.005 42)", nil)
	first := f.track("running", "LINESTRING(11.995 42,12 42)", parent)
	second := f.track("cycling", "LINESTRING(12 42,12.005 42)", parent)
	f.exec(`UPDATE activities SET distance_m=CASE WHEN id=$2 THEN 999 ELSE 450 END WHERE user_id=$1`, f.account, parent)
	check := func(options, track string, n int) {
		t.Helper()
		p := f.page(mapCircle, options, 1)
		if p.Items[0].ID != parent || !slices.Equal(p.Items[0].TrackIDs, []string{track}) || len(p.Items[0].Sports) != n || *p.Totals.Distance.Sum != 999 {
			t.Fatalf("multisport: %+v", p.Items)
		}
		var d model.MapSearchDetail
		f.request(mapBody(mapCircle, options+`,"outing_id":"`+parent+`"`), 200, &d)
		if len(d.Lines) != 1 || d.Lines[0].TrackID != track || track == first && d.BBox[2] > 12 {
			t.Fatalf("wrong part %+v", d)
		}
	}
	check("", parent, 2)
	check(`,"filters":{"sport_type":"multisport,running"}`, first, 1)
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", second)
	check("", first, 1)
	f.exec("UPDATE activities SET exclude_from_heatmap=false WHERE id=$1", second)
	f.exec("DELETE FROM heatmap_lines WHERE activity_id=$1", second)
	check("", first, 1)
	f.exec("DELETE FROM activities WHERE id=$1", second)
	check("", first, 1)
}

func TestMapSearchWorldCopiesAndGaps(t *testing.T) {
	f := newMapFixture(t)
	id := f.track("cycling", "LINESTRING(179.995 10,179.999 10,-179.999 10,-179.995 10)", nil)
	f.page(`{"center":[180,10],"radius_m":20}`, "", 0)
	f.page(`{"center":[-180,10],"radius_m":120}`, "", 1)
	f.page(`{"polygon":[[179.99,9],[180.01,9],[180.01,11],[179.99,11]]}`, "", 1)
	f.page(`{"polygon":[[-540,9],[540,9],[540,11],[-540,11]]}`, "", 1)
	f.page(`{"polygon":[[-1,9],[1,9],[1,11],[-1,11]]}`, "", 0)
	merged := f.track("cycling", mapCrossing, nil)
	f.exec(`INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id) VALUES($1,$2,'gps',$3)`, merged, id, f.account)
	f.page(`{"center":[-180,10],"radius_m":120}`, "", 0)
}

func TestMapSearchLegacyFusion(t *testing.T) {
	f := newMapFixture(t)
	merged := f.track("running", mapCrossing, nil)
	for _, field := range []string{"gps", "heart_rate"} {
		source := f.track("running", "LINESTRING(13 42,13.001 42)", merged)
		f.exec(`INSERT INTO activity_fusion_memberships(merged_id,source_id,field_key,user_id) VALUES($1,$2,$3,$4)`, merged, source, field, f.account)
	}
	p := f.page(mapCircle, "", 1)
	if !slices.Equal(p.Items[0].TrackIDs, []string{merged}) {
		t.Fatal(p.Items)
	}
	f.detail(mapCircle, merged, 200)
	f.page(`{"center":[13,42],"radius_m":30}`, "", 0)
}

func TestMapSearchPendingRebuild(t *testing.T) {
	for _, order := range []string{"before", "after"} {
		t.Run(order, func(t *testing.T) {
			f := newMapFixture(t)
			id := f.track("running", mapCrossing, nil)
			recheck := func() {
				t.Helper()
				if err := f.h.DB.ConfirmAllLiftCandidates(t.Context(), f.account, id); err != nil {
					t.Fatal(err)
				}
			}
			if order == "before" {
				recheck()
			}
			// The edited-track backfill preserves the priority of a pending recheck.
			f.exec(`INSERT INTO activity_edits(activity_id,user_id,edit_type) VALUES($1,$2,'trim')`, id, f.account)
			f.exec(`INSERT INTO activity_derived_recompute_queue(activity_id,user_id,bulk,requested_at,rebuild_track_at)
 VALUES($1,$2,true,clock_timestamp(),clock_timestamp()) ON CONFLICT(activity_id) DO UPDATE
 SET requested_at=clock_timestamp(), rebuild_track_at=clock_timestamp(), recompute_derived=true`, id, f.account)
			if order == "after" {
				recheck()
			}
			items, err := f.h.DB.ClaimDerivedRecompute(t.Context(), f.account, 1, nil)
			if err != nil || len(items) != 1 || items[0].Bulk || items[0].RebuildTrackAt == nil || !items[0].RecheckTotals {
				t.Fatalf("rebuild and recheck: %+v, %v", items, err)
			}
			if !f.page(mapCircle, "", 0).Incomplete {
				t.Fatal("missing rebuild warning")
			}
			f.detail(mapCircle, id, 404)
			const kept = `{"center":[12.004,42],"radius_m":5}`
			f.exec(`UPDATE activity_tracks SET track_full=ST_GeomFromText('LINESTRING(12.003 42,12.005 42)',4326) WHERE activity_id=$1`, id)
			f.detail(kept, id, 404)
			if err := f.h.DB.FinishTrackRebuild(t.Context(), items[0]); err != nil {
				t.Fatal(err)
			}
			f.detail(mapCircle, id, 404)
			f.detail(kept, id, 200)
			f.page(kept, "", 1)
		})
	}
}

func TestMapSearchRemovedLegEdge(t *testing.T) {
	f := newMapFixture(t)
	whole := f.track("multisport", "LINESTRING(11.995 42,12.005 42,12 42.005,11.995 42,12 42.005,12.005 42,12.006 42,12.007 42)", nil)
	first := f.track("running", "LINESTRING(11.995 42,12 42.005,12.005 42,12.006 42)", whole)
	second := f.track("cycling", "LINESTRING(12.006 42,12.007 42)", whole)
	f.exec(`UPDATE activities SET started_at=started_at+interval '1 hour' WHERE id=$1`, second)
	f.page(mapCircle, "", 0)
	f.detail(mapCircle, whole, 404)
	d := f.detail(`{"center":[12,42.005],"radius_m":5}`, whole, 200)
	if len(d.Lines) != 1 || d.Lines[0].TrackID != first {
		t.Fatal("expected only the surviving leg")
	}
}

func TestMapSearchLegConnection(t *testing.T) {
	f := newMapFixture(t)
	reader := f.boundReader()
	whole := f.track("multisport", "LINESTRING(11.995 42,11.998 42,12.002 42,12.005 42)", nil)
	first := f.track("running", "LINESTRING(11.995 42,11.998 42)", whole)
	second := f.track("cycling", "LINESTRING(12.002 42,12.005 42)", whole)
	// Equal starts give no evidence for a directed connection.
	reader.page(mapCircle, "", 0)
	f.exec(`UPDATE activities SET started_at=started_at+interval '1 hour' WHERE id=$1`, second)
	reader.page(mapCircle, "", 1)
	if d := reader.detail(mapCircle, whole, 200); len(d.Lines) != 1 || d.Lines[0].TrackID != whole {
		t.Fatal("missing connection")
	}
	f.exec(`UPDATE activity_tracks SET track_public=ST_GeomFromText('MULTILINESTRING((11.995 42,11.996 42))',4326) WHERE activity_id=$1`, first)
	reader.page(mapCircle, "", 1)
	f.exec(`UPDATE activity_tracks SET track_full=ST_GeomFromText('LINESTRING(11.995 42,11.996 42)',4326) WHERE activity_id=$1`, first)
	reader.page(mapCircle, "", 0)
	reader.detail(mapCircle, whole, 404)
}

func TestMapSearchEditedLegConnection(t *testing.T) {
	for _, tc := range []struct {
		name, edit, data string
		cutStart         bool
	}{
		{"trim end", "trim", `{"trim_start":"2026-03-20T08:00:00Z","trim_end":"2026-03-20T08:01:00Z"}`, false},
		{"trim start", "trim", `{"trim_start":"2026-03-20T08:02:00Z","trim_end":"2026-03-20T08:03:00Z"}`, true},
		{"split end", "split", `{"part":1,"split_at":"2026-03-20T08:01:00Z"}`, false},
		{"split start", "split", `{"part":2,"split_at":"2026-03-20T08:02:00Z"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMapFixture(t)
			// Remove B-C from either A-B-C or B-C-D. In both cases the rebuilt
			// legs now end at B and start at C, just like a real connection.
			wholeLine := "LINESTRING(11.995 42,11.998 42,12.002 42,12.005 42)"
			if tc.edit == "split" {
				wholeLine = "LINESTRING(11.995 42,11.998 42,12.002 42,12.005 42,12.008 42)"
			}
			whole := f.track("multisport", wholeLine, nil)
			firstLine, secondLine := "LINESTRING(11.995 42,11.998 42,12.002 42)", "LINESTRING(12.002 42,12.005 42)"
			if tc.cutStart {
				firstLine, secondLine = "LINESTRING(11.995 42,11.998 42)", "LINESTRING(11.998 42,12.002 42,12.005 42)"
			}
			first := f.track("running", firstLine, whole)
			second := f.track("cycling", secondLine, whole)
			f.exec(`UPDATE activities SET started_at='2026-03-20T08:02:00Z' WHERE id=$1`, second)
			if tc.edit == "split" {
				third := f.track("hiking", "LINESTRING(12.005 42,12.008 42)", whole)
				f.exec(`UPDATE activities SET started_at='2026-03-20T08:03:00Z' WHERE id=$1`, third)
			}
			edited, offset := first, 0
			if tc.cutStart {
				edited, offset = second, 1
			}
			f.exec(`INSERT INTO activity_streams(activity_id,time,lat,lng)
 SELECT t.activity_id, '2026-03-20T08:00:00Z'::timestamptz + (p.path[1]-1+$2::int)*interval '1 minute',
        ST_Y(p.geom), ST_X(p.geom)
 FROM activity_tracks t CROSS JOIN LATERAL ST_DumpPoints(t.track_full) p WHERE t.activity_id=$1`, edited, offset)
			f.exec(`INSERT INTO activity_edits(activity_id,user_id,edit_type,edit_data) VALUES($1,$2,$3,$4)`, edited, f.account, tc.edit, tc.data)
			if err := f.h.DB.RebuildShownTrack(t.Context(), edited, f.account); err != nil {
				t.Fatal(err)
			}
			if err := f.h.DB.RebuildActivityHeatmapAtomic(t.Context(), f.account, edited); err != nil {
				t.Fatal(err)
			}

			reader := f.boundReader()
			reader.page(mapCircle, "", 0)
			reader.detail(mapCircle, whole, 404)
			for area, leg := range map[string]string{
				`{"center":[11.996,42],"radius_m":5}`: first,
				`{"center":[12.004,42],"radius_m":5}`: second,
			} {
				p := reader.page(area, "", 1)
				d := reader.detail(area, whole, 200)
				if !slices.Equal(p.Items[0].TrackIDs, []string{leg}) || len(d.Lines) != 1 || d.Lines[0].TrackID != leg {
					t.Fatal("expected only the surviving leg")
				}
			}
		})
	}
}

// An earlier version saved the parts of a track outside privacy zones. Until
// the activity is saved again, they are shown as they are.
func TestMapSearchManySavedParts(t *testing.T) {
	f := newMapFixture(t)
	id := f.track("running", "LINESTRING(12 42,12.00995 42)", nil)
	f.exec(`DELETE FROM heatmap_lines WHERE activity_id=$1`, id)
	f.exec(`INSERT INTO heatmap_lines(user_id,activity_id,sport_type,activity_date,geom,geom_3857)
 SELECT $1,$2,'running',CURRENT_DATE,g,ST_Transform(g,3857) FROM (
  SELECT ST_Translate(ST_GeomFromText('LINESTRING(12 42,12.00005 42)',4326),i*0.0001,0) g FROM generate_series(0,99) i ORDER BY i) p`, f.account, id)
	f.manyTracks()
	for area, count := range map[string]int{
		`{"polygon":[[12,41.99],[12.00004,41.99],[12.00004,42.01],[12,42.01]]}`: 1,
		`{"polygon":[[5,41],[13,41],[13,43],[5,43]]}`:                           526,
	} {
		f.page(area, "", count)
		d := f.detail(area, id, 200)
		var g struct{ Coordinates [][][2]float64 }
		if len(d.Lines) != 1 || json.Unmarshal(d.Lines[0].Geometry, &g) != nil || len(g.Coordinates) != 100 {
			t.Fatal("incomplete line")
		}
	}
	f.detail(`{"center":[12.000075,42],"radius_m":1}`, id, 404)
	f.detail(mapCircle, id, 200)
}

func TestMapSearchRangeTimezones(t *testing.T) {
	f := newMapFixture(t)
	first := f.track("running", mapCrossing, nil)
	f.exec(`UPDATE activities SET started_at='2026-04-04T23:30Z', timezone='Europe/Berlin' WHERE id=$1`, first)
	p := f.page(mapCircle, "", 1)
	if p.Totals.FirstTimezone == nil || *p.Totals.FirstTimezone != "Europe/Berlin" ||
		p.Totals.LastTimezone == nil || *p.Totals.LastTimezone != "Europe/Berlin" {
		t.Fatal("single outing must supply both time zones")
	}
	last := f.track("running", mapCrossing, nil)
	f.exec(`UPDATE activities SET started_at='2026-04-06T00:30Z', timezone='America/New_York' WHERE id=$1`, last)
	p = f.page(mapCircle, `,"limit":1`, 2)
	if p.Totals.FirstTimezone == nil || *p.Totals.FirstTimezone != "Europe/Berlin" ||
		p.Totals.LastTimezone == nil || *p.Totals.LastTimezone != "America/New_York" ||
		p.Totals.Last == nil || !p.Totals.Last.Equal(p.Items[0].StartedAt) {
		t.Fatal("range must use the zones of the first and last outings across pages")
	}
	f.exec(`UPDATE activities SET timezone=NULL WHERE id=$1`, first)
	if p = f.page(mapCircle, "", 2); p.Totals.FirstTimezone != nil || p.Totals.LastTimezone == nil {
		t.Fatal("missing zone inherited from another outing")
	}
}

func TestMapSearchFiltersBeforeHighlight(t *testing.T) {
	f := newMapFixture(t)
	hit := f.track("running", "LINESTRING(11.995 42,12 42,12.005 42,12.01 42)", nil)
	other := f.track("cycling", mapCrossing, nil)
	reader := f.boundReader()
	const filter = `,"filters":{"sport_type":"running"}`
	page := reader.page(mapCircle, filter, 1)
	if page.Items[0].ID != hit {
		t.Fatal("filter admitted the wrong spatial candidate")
	}
	var detail model.MapSearchDetail
	reader.request(mapBody(mapCircle, filter+`,"outing_id":"`+hit+`"`), 200, &detail)
	if len(detail.Lines) != 1 || detail.BBox[2] != 12.01 {
		t.Fatal("highlight lost the part outside the search area")
	}
	reader.request(mapBody(mapCircle, filter+`,"outing_id":"`+other+`"`), 404, nil)
}

func TestMapSearchOutingFilters(t *testing.T) {
	f := newMapFixture(t)
	main := f.track("cycling", "LINESTRING(13 42,13.001 42)", nil)
	second := f.track("running", mapCrossing, nil)
	if _, err := f.h.DB.CreateRecordingGroup(t.Context(), f.account, []string{main, second}, main, ""); err != nil {
		t.Fatal(err)
	}
	tag := uuid.NewString()
	f.exec("INSERT INTO tags(id,user_id,name) VALUES($1,$2,'Day trip')", tag, f.account)
	f.exec("INSERT INTO activity_tags(activity_id,tag_id) VALUES($1,$2)", second, tag)
	f.exec("UPDATE activities SET started_at='2026-03-21 01:00+00' WHERE id=$1", second)
	f.exec("UPDATE heatmap_lines SET activity_date='2026-03-21' WHERE activity_id=$1", second)
	const area = `{"center":[13,42],"radius_m":30}`
	filter := `,"filters":{"include_tags":"` + tag + `","date_to":"2026-03-20"}`
	for _, client := range []mapFixture{f, f.boundReader()} {
		client.page(mapCircle, `,"filters":{"sport_type":"running"}`, 0)
		client.page(mapCircle, `,"filters":{"sport_type":"cycling"}`, 0)
		client.page(mapCircle, `,"filters":{"sport_type":"cycling,running"}`, 1)
		client.page(area, `,"filters":{"exclude_tags":"`+tag+`"}`, 0)
		client.page(area, filter, 1)
		client.page(mapCircle, filter, 1)
		var d model.MapSearchDetail
		client.request(mapBody(mapCircle, filter+`,"outing_id":"`+main+`"`), 200, &d)
		if len(d.Lines) != 1 || d.Lines[0].TrackID != second {
			t.Fatal("wrong device highlighted")
		}
	}
	f.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", main)
	f.boundReader().page(mapCircle, filter, 0)
	f.exec("UPDATE activities SET exclude_from_heatmap=false,has_gps=false WHERE id=$1", main)
	f.boundReader().page(mapCircle, filter, 1)
}
