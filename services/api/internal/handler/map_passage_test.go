package handler

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

const passageSearch = `{"mode":"passages","filters":{"sport_type":""},"controls":[{"center":[12,42],"radius_m":30},{"center":[12.01,42],"radius_m":30}],"direction":"forward","sort":"date","order":"desc"`

func TestMapPassageRequestValidation(t *testing.T) {
	f := mapFixture{t, &Handler{}, uuid.NewString()}
	hash := strings.Repeat("a", 64)
	identity := `"passage_id":"` + hash + `","outing_id":"` + uuid.NewString() + `"`
	for _, body := range []string{
		mapBody(mapCircle, `,"passage_revision":""`), mapBody(mapCircle, `,"passage_id":""`), mapBody(mapCircle, `,"order":""`),
		mapBody(mapCircle, `,"direction":"forward"`), mapBody(mapCircle, `,"sort":"duration"`),
	} {
		f.request(body, 400, nil)
	}
	for _, extra := range []string{
		identity, identity + `,"passage_revision":"bad"`, identity + `,"passage_revision":"` + hash + `","limit":5`,
		`"passage_revision":"` + hash + `"`, `"passage_id":"` + hash + `"`,
		`"area":{}`, `"outing_id":""`, `"limit":101`, `"offset":1`, `"offset":-1`,
		`"revision":""`, `"revision":"bad"`, `"anchor_id":""`, `"passage_id":"` + uuid.NewString() + `"`,
		`"anchor_id":"` + hash + `","revision":"` + hash + `"`,
		`"passage_id":"` + hash + `","anchor_id":"` + hash + `"`,
		`"passage_id":"` + hash + `","offset":0`, `"passage_id":"` + hash + `","limit":10`,
		`"passage_id":"` + hash + `","revision":"` + hash + `"`,
		`"direction":"reverse"`, `"Sort":"date"`, `"user_id":"x"`,
	} {
		f.request(passageSearch+","+extra+"}", 400, nil)
	}
	for _, replacement := range [][2]string{
		{`"forward"`, `"both"`}, {`"date"`, `"time"`}, {`"desc"`, `"newest"`},
		{`"sport_type":""`, `"include_tags":"x"`}, {`"center":[12,42],`, ` `},
		{`[12,42]`, `[12,42,1]`}, {`[12,42]`, `null`}, {`[12,42]`, `[12,91]`},
		{`"radius_m":30`, `"radius_m":0`}, {`"radius_m":30`, `"radius_m":30,"radius_m":31`},
		{`"radius_m":30`, `"radius_m":30,"polygon":[]`}, {`[12.01,42]`, `[12,42]`},
		{`,{"center":[12.01,42],"radius_m":30}`, ` `},
	} {
		f.request(strings.Replace(passageSearch, replacement[0], replacement[1], 1)+"}", 400, nil)
	}
}

func TestMapPassageSearch(t *testing.T) {
	f := newMapFixture(t).boundReader()
	detail := passageSearch + `,"passage_id":"` + strings.Repeat("a", 64) + `","outing_id":"` + uuid.NewString() + `","passage_revision":"` + strings.Repeat("b", 64) + `"}`
	var page struct {
		model.MapPassagePage
		Counts map[string]int `json:"counts"`
	}
	f.request(passageSearch+"}", 200, &page)
	if page.Total != 0 || page.Items == nil || page.Limit != 50 || len(page.Revision) != 64 ||
		!maps.Equal(page.Counts, map[string]int{"forward": 0, "reverse": 0}) {
		t.Fatalf("empty search: %+v", page)
	}
	f.request(detail, 404, nil)
	var problem model.ProblemDetail
	f.request(passageSearch+`,"offset":1,"revision":"`+strings.Repeat("0", 64)+`"}`, 409, &problem)
	if problem.Code != "map_search_changed" {
		t.Fatalf("stale revision: %+v", problem)
	}
}

func TestMapPassageSelection(t *testing.T) {
	setup := newMapFixture(t)
	f := setup.boundReader()
	const line = "LINESTRING(12 42,12.01 42,12 42,12.01 42)"
	id := setup.track("cycling", line, nil)
	other := setup.track("cycling", line, nil)
	start := time.Date(2026, 3, 20, 8, 0, 0, 0, time.UTC)
	seconds := [...]int{0, 57, 142, 255}
	var points []model.StreamPoint
	for i, x := range []float64{12, 12.01, 12, 12.01} {
		points = append(points, model.StreamPoint{Time: start.Add(time.Duration(seconds[i]) * time.Second), Lat: new(42.0), Lng: &x})
	}
	insertStreams(t, setup.h.DB, id, points)
	insertStreams(t, setup.h.DB, other, points)
	if _, err := setup.h.DB.CreateRecordingGroup(t.Context(), setup.account, []string{id, other}, id, ""); err != nil {
		t.Fatal(err)
	}
	search := strings.Replace(passageSearch, `"sport_type":""`, `"sport_type":"cycling"`, 1)
	var page model.MapPassagePage
	f.request(search+`,"limit":1}`, 200, &page)
	if page.Counts != (model.MapPassageCounts{Forward: 2, Reverse: 1}) || page.Total != 2 || len(page.Items) != 1 ||
		page.Items[0].DurationS != 105 || page.Items[0].Occurrence != 2 || page.Items[0].OutingID != id || !mapDigest.MatchString(page.Items[0].ID) {
		t.Fatalf("repeated crossing: %+v", page)
	}
	var second, reverse model.MapPassagePage
	f.request(search+`,"limit":1,"offset":1,"revision":"`+page.Revision+`"}`, 200, &second)
	f.request(strings.Replace(search, "forward", "reverse", 1)+"}", 200, &reverse)
	if len(second.Items) != 1 || second.Items[0].DurationS != 53 || second.Counts != page.Counts ||
		len(reverse.Items) != 1 || reverse.Items[0].DurationS != 79 || reverse.Counts != page.Counts {
		t.Fatalf("outbound and return: %+v, %+v", second, reverse)
	}
	selected := page.Items[0].ID
	revision := page.Items[0].PassageRevision
	if !mapDigest.MatchString(revision) {
		t.Fatal("missing passage revision")
	}
	detail := search + `,"passage_id":"` + selected + `","outing_id":"` + id + `","passage_revision":"` + revision + `"}`
	f.request(strings.Replace(detail, revision, strings.Repeat("0", 64), 1), 409, nil)
	f.request(strings.Replace(detail, id, other, 1), 404, nil)
	var d struct {
		model.MapSearchDetail
		Counts json.RawMessage `json:"counts"`
	}
	f.request(detail, 200, &d)
	if d.Counts != nil || d.ID != selected || len(d.Lines) != 1 || d.Lines[0].TrackID != id || d.BBox[0] <= 12 || d.BBox[2] >= 12.01 {
		t.Fatalf("unclipped crossing: %+v", d)
	}
	var area map[string]json.RawMessage
	f.request(mapBody(mapCircle, ""), 200, &area)
	if _, ok := area["counts"]; ok {
		t.Fatal("area result included passage counts")
	}
	foreign := mapFixture{t, f.h, insertTestUser(t, setup.h.DB.Pool)}
	foreign.request(detail, 404, nil)
	var empty model.MapPassagePage
	foreign.request(search+"}", 200, &empty)
	if empty.Counts != (model.MapPassageCounts{}) {
		t.Fatalf("another account's counts: %+v", empty)
	}
	// Neither a zone around the start nor a map hidden from others changes
	// what the owner finds.
	setup.exec(`INSERT INTO user_privacy_zones(user_id,name,zone_type,center,radius_m,is_active)
 VALUES($1,'Zone','circle',ST_SetSRID(ST_Point(12,42),4326),150,true)`, f.account)
	setup.exec("UPDATE activities SET hide_map=true WHERE id=$1", id)
	var unchanged model.MapPassagePage
	f.request(search+`,"limit":1,"offset":1,"revision":"`+page.Revision+`"}`, 200, &unchanged)
	if !reflect.DeepEqual(unchanged, second) {
		t.Fatalf("result with a zone %+v, without %+v", unchanged, second)
	}
	f.request(detail, 200, nil)
	setup.exec("UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", id)
	f.request(detail, 404, nil)
	f.request(search+`,"offset":1,"revision":"`+page.Revision+`"}`, 409, nil)
}
