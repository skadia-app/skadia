package geonotice

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/geo"
)

func (w *world) addWay(id int64, line orb.LineString) {
	w.t.Helper()
	if _, err := w.owner.Exec(w.t.Context(), `INSERT INTO osm_ways (osm_id, highway, geom) VALUES ($1, 'path', ST_GeomFromText($2, 4326))`, id, geo.MarshalWKT(line)); err != nil {
		w.t.Fatal(err)
	}
}

// found returns the identifiers of the closures on a route, in its order.
func (w *world) found(route Route) []string {
	w.t.Helper()
	got, err := w.reader().OnRoute(w.visitor(), route, w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	external := map[int64]string{}
	for id, n := range w.ids() {
		external[n] = id
	}
	ids := []string{}
	for _, c := range got.Closures {
		ids = append(ids, external[c.ID])
	}
	return ids
}

func geometry(line orb.LineString) map[string]any {
	return map[string]any{"type": "MultiLineString", "coordinates": []orb.LineString{line}}
}

func TestClosuresOnARoute(t *testing.T) {
	trail := path(0, 0, 1000, 0)
	on := func(n int, from, to float64, with map[string]any) map[string]any {
		r := record(n, map[string]any{"geometry": geometry(path(from, 0, to, 0)), "osm_ways": nil})
		maps.Copy(r, with)
		return r
	}
	w := newWorld(t,
		on(1, 800, 900, nil),
		on(2, 100, 200, map[string]any{"osm_ways": []map[string]any{{"way_id": 1, "start": .1, "end": .2}}}),
		on(3, 300, 400, map[string]any{"activity_ids": []int{5}}),
		on(4, 300, 400, map[string]any{"activity_ids": []int{1}}),
		on(5, 300, 400, map[string]any{"activity_ids": []int{24}}),
		on(6, 300, 400, map[string]any{"type": "NOTICE"}),
		on(7, 500, 600, map[string]any{"activity_ids": []int{1, 50}}),
		on(8, 300, 400, map[string]any{"license": map[string]any{"name": "Unknown", "uri": "https://license.example/"}}),
		record(9, map[string]any{"geometry": map[string]any{"type": "Point", "coordinates": at(700, 900)}, "osm_ways": []map[string]any{{"way_id": 2, "start": 0, "end": 1}}}),
		on(10, 5000, 5100, nil),
	)
	w.addWay(1, trail)
	w.addWay(2, path(700, 0, 700, 900))
	w.run()

	hike, ride := Route{Lines: []orb.LineString{trail}}, Route{Lines: []orb.LineString{trail}, Cycling: true}
	if got, want := w.found(hike), []string{testID(2), testID(7), testID(1)}; !slices.Equal(got, want) {
		t.Errorf("hike: %v, want %v", got, want)
	}
	if got, want := w.found(ride), []string{testID(2), testID(3), testID(7), testID(1)}; !slices.Equal(got, want) {
		t.Errorf("ride: %v, want %v", got, want)
	}
	// The way of a point reaches further than any distance to the point.
	if got, want := w.found(Route{Lines: []orb.LineString{path(700, 0, 700, 300)}}), []string{testID(9)}; !slices.Equal(got, want) {
		t.Errorf("on the way of a point: %v, want %v", got, want)
	}
	if got := w.found(Route{Lines: []orb.LineString{path(0, 3000, 1000, 3000)}}); len(got) != 0 {
		t.Errorf("elsewhere: %v", got)
	}

	got, err := w.reader().OnRoute(w.visitor(), hike, w.now)
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.reader().Status(w.visitor(), w.now)
	if err != nil || got.TileState != st.TileState || !got.ServerTime.Equal(w.now) || got.LastSuccess == nil || !got.LastSuccess.Equal(w.now) || got.Stale {
		t.Errorf("state: %+v, status %+v %v", got, st, err)
	}
	if c := got.Closures[0]; c.Names["de"] != "Weg 2" || c.FirstDay != "2026-05-04" || c.Credit.License.Name != swissName || len(c.Stretches) != 1 || len(c.Stretches[0].Path) != 2 {
		t.Errorf("a closure: %+v", c)
	}
	if _, err := w.reader().OnRoute(w.visitor(), Route{}, w.now); !errors.Is(err, ErrRoute) {
		t.Errorf("no route: %v", err)
	}
}

// Closures that have ended are gone; a provisional end is none, and one that
// starts later is there for the browser to decide.
func TestClosuresOnARouteByTime(t *testing.T) {
	trail := path(0, 0, 1000, 0)
	var records []map[string]any
	for i, days := range [][2]string{{"2026-05-04", "2026-05-09"}, {"2026-05-04", "2026-05-10"}, {"2026-05-04", "2026-05-08"}, {"2026-07-01", "2026-08-01"}} {
		records = append(records, record(i+1, map[string]any{"geometry": geometry(path(float64(100*i), 0, float64(100*i+90), 0)), "osm_ways": nil,
			"start_on": days[0], "end_on": days[1], "end_on_preliminary": i == 2}))
	}
	w := newWorld(t, records...)
	w.run()
	w.now = testDay.Add(9 * time.Hour)
	if got, want := w.found(Route{Lines: []orb.LineString{trail}}), []string{testID(2), testID(3), testID(4)}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestClosuresOnARouteWithOldOrNoData(t *testing.T) {
	w := newWorld(t, record(1, map[string]any{"geometry": geometry(path(0, 0, 1000, 0)), "osm_ways": nil}))
	route := Route{Lines: []orb.LineString{path(0, 0, 1000, 0)}}
	got, err := w.reader().OnRoute(w.visitor(), route, w.now)
	if err != nil || got.LastSuccess != nil || got.Stale || len(got.Closures) != 0 || got.Closures == nil {
		t.Errorf("never loaded: %+v %v", got, err)
	}
	w.run()
	if got, err = w.reader().OnRoute(w.visitor(), route, w.now.Add(27*time.Hour)); err != nil || !got.Stale || got.LastSuccess == nil || len(got.Closures) != 1 {
		t.Errorf("not loaded for a day: %+v %v", got, err)
	}
	// The search follows a long route in many boxes.
	long := orb.LineString{at(-300_000, -200_000), at(0, 0), at(1000, 0), at(300_000, 100_000)}
	if got, err = w.reader().OnRoute(w.visitor(), Route{Lines: []orb.LineString{long}}, w.now); err != nil || len(got.Closures) != 1 {
		t.Errorf("a long route: %v %v", fmt.Sprint(len(got.Closures)), err)
	}
}
