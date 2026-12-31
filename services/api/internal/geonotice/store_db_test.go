package geonotice

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// world is an installation whose source is a stand-in.
type world struct {
	*platform
	t      *testing.T
	source Source
	pool   *pgxpool.Pool // connections of the program
	owner  *pgxpool.Pool
	now    time.Time
	said   map[string]any // message of the last run
}

func newWorld(t *testing.T, records ...map[string]any) *world {
	t.Helper()
	w := &world{t: t, now: testDay.Add(9 * time.Hour)}
	w.platform, w.source = newPlatform(t, records...)
	w.pool, _, w.owner = strict.OpenPrepared(t, installation, dbaccount.Strict)
	return w
}

func (w *world) maps() context.Context { return dbaccount.System(w.t.Context(), dbaccount.Maps) }

func (w *world) attempt(full bool) error {
	w.said, w.requests = nil, nil
	return w.source.Run(w.maps(), w.pool, w.now, full, func(code string, params map[string]any) {
		if code == MessageLeftOut {
			w.said = params
		}
	})
}

func (w *world) run() {
	w.t.Helper()
	if err := w.attempt(false); err != nil {
		w.t.Fatal(err)
	}
}

// change makes the source say that something changed.
func (w *world) change(at string) {
	w.changes = []map[string]any{{"uuid": testID(1), "updated_at": at}}
}

func (w *world) loaded() bool {
	return slices.ContainsFunc(w.requests, func(r string) bool { return strings.Contains(r, "fields=all") })
}

type storedSource struct {
	revision string
	loads    int
	success  time.Time
}

func (w *world) state() (s storedSource) {
	w.t.Helper()
	if err := w.owner.QueryRow(w.t.Context(), `SELECT revision::text, loads, last_success_at FROM geo_notice_sources`).Scan(&s.revision, &s.loads, &s.success); err != nil {
		w.t.Fatal(err)
	}
	return s
}

// ids returns the numbers of the stored notices by their identifier.
func (w *world) ids() map[string]int64 {
	w.t.Helper()
	rows, err := w.owner.Query(w.t.Context(), `SELECT external_id, id FROM geo_notices`)
	if err != nil {
		w.t.Fatal(err)
	}
	ids := map[string]int64{}
	var external string
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&external, &id}, func() error { ids[external] = id; return nil }); err != nil {
		w.t.Fatal(err)
	}
	return ids
}

func (w *world) reader() Reader { return Reader{DB: w.pool, Sources: []Source{w.source}} }

// visitor is the context of a signed-in account.
func (w *world) visitor() context.Context {
	return dbaccount.As(w.t.Context(), "11111111-1111-4111-8111-111111111111")
}

func TestRunReplacesTheStock(t *testing.T) {
	w := newWorld(t, record(1, nil), record(2, nil), record(3, nil))
	w.run()
	first, ids := w.state(), w.ids()
	if len(ids) != 3 || first.loads != 1 || !first.success.Equal(w.now) || w.said != nil {
		t.Fatalf("first load: %+v %v %v", first, ids, w.said)
	}

	// Nothing changed: a success without a load.
	w.now = w.now.Add(time.Hour)
	w.run()
	if s := w.state(); w.loaded() || s.revision != first.revision || s.loads != 1 || !s.success.Equal(w.now) {
		t.Errorf("unchanged: loaded %v, %+v", w.loaded(), s)
	}

	// One changed, one gone, one new.
	w.records = []map[string]any{record(1, map[string]any{"name_de": "Neuer Name", "osm_ways": nil}), record(2, nil), record(4, nil)}
	w.change("2026-05-10T10:00:00Z")
	w.run()
	second, now := w.state(), w.ids()
	if second.revision == first.revision || second.loads != 2 {
		t.Errorf("a new stock has a new revision: %+v", second)
	}
	if len(now) != 3 || now[testID(1)] != ids[testID(1)] || now[testID(2)] != ids[testID(2)] || now[testID(4)] == 0 {
		t.Errorf("numbers before and after: %v %v", ids, now)
	}
	var name string
	var areas, ways int
	if err := w.owner.QueryRow(t.Context(), `SELECT names->>'de', (SELECT count(*) FROM geo_notice_areas WHERE notice_id = n.id),
		(SELECT count(*) FROM geo_notice_ways WHERE notice_id = n.id) FROM geo_notices n WHERE id = $1`, now[testID(1)]).Scan(&name, &areas, &ways); err != nil {
		t.Fatal(err)
	}
	if name != "Neuer Name" || areas != 1 || ways != 0 {
		t.Errorf("changed notice: %q, %d areas, %d ways", name, areas, ways)
	}

	// The source reports a change that leaves the content as it is.
	w.change("2026-05-10T11:00:00Z")
	w.run()
	if s := w.state(); !w.loaded() || s.revision != second.revision || s.loads != 3 {
		t.Errorf("same content: loaded %v, %+v", w.loaded(), s)
	}

	// A new day loads once, and an admin always gets a full load.
	w.now = w.now.AddDate(0, 0, 1)
	if w.run(); !w.loaded() {
		t.Error("no load on a new day")
	}
	if w.run(); w.loaded() {
		t.Error("a second load on the same day")
	}
	if err := w.attempt(true); err != nil || !w.loaded() {
		t.Errorf("started by hand: loaded %v, %v", w.loaded(), err)
	}
}

func TestRunKeepsTheStockOnFailure(t *testing.T) {
	w := newWorld(t, record(1, nil), record(2, nil), record(3, nil))
	w.run()
	before, ids := w.state(), w.ids()
	fails := func(name string) {
		t.Helper()
		if err := w.attempt(false); err == nil {
			t.Errorf("%s: no error", name)
		}
		if after := w.state(); after != before || len(w.ids()) != len(ids) {
			t.Errorf("%s: %+v became %+v", name, before, after)
		}
	}
	w.change("2026-05-10T10:00:00Z")
	stock := w.records
	w.records = nil
	fails("empty answer")
	w.records = stock[:2]
	w.before = func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.RawQuery, "fields=all") {
			w.change("2026-05-10T10:00:01Z")
		}
		return false
	}
	fails("change during the load")
	w.before = func(rw http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("page") == "2" {
			rw.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	}
	w.records = stock
	fails("abort between two pages")
	w.before = func(rw http.ResponseWriter, _ *http.Request) bool { rw.WriteHeader(http.StatusBadGateway); return true }
	fails("service down")
	w.before = nil

	// The database refuses the last statements: nothing of the stock stays.
	w.records = []map[string]any{record(1, map[string]any{"name_de": "Halb"})}
	if _, err := w.owner.Exec(t.Context(), `ALTER TABLE geo_notice_sources ADD CONSTRAINT stop CHECK (loads < 2)`); err != nil {
		t.Fatal(err)
	}
	fails("abort while saving")
	if _, err := w.owner.Exec(t.Context(), `ALTER TABLE geo_notice_sources DROP CONSTRAINT stop`); err != nil {
		t.Fatal(err)
	}

	// A start by hand that fails is still a full load when it is repeated.
	w.run()
	w.before = func(rw http.ResponseWriter, _ *http.Request) bool { rw.WriteHeader(http.StatusBadGateway); return true }
	if err := w.attempt(true); err == nil {
		t.Fatal("no error")
	}
	w.before = nil
	if w.run(); !w.loaded() {
		t.Error("the repetition of a start by hand did not load")
	}
}

func TestRunDropsALateStock(t *testing.T) {
	w := newWorld(t, record(1, nil))
	w.run()
	w.change("2026-05-10T10:00:00Z")
	// While this run reads, another one stores a newer stock.
	entered := false
	w.before = func(_ http.ResponseWriter, r *http.Request) bool {
		if entered || !strings.Contains(r.URL.RawQuery, "fields=all") {
			return false
		}
		entered = true
		if _, err := w.owner.Exec(t.Context(), `UPDATE geo_notice_sources SET loads = loads + 1, signal = 'newer'`); err != nil {
			t.Error(err)
		}
		w.records = nil
		w.records = append(w.records, record(1, map[string]any{"name_de": "Verspätet"}))
		return false
	}
	before := w.state()
	w.run()
	after := w.state()
	var name, signal string
	if err := w.owner.QueryRow(t.Context(), `SELECT names->>'de', signal FROM geo_notices, geo_notice_sources`).Scan(&name, &signal); err != nil {
		t.Fatal(err)
	}
	if !entered || name != "Weg 1" || signal != "newer" || after.revision != before.revision || after.loads != before.loads+1 {
		t.Errorf("the late stock was stored: %q %q %+v", name, signal, after)
	}
}

func TestRunLeavesOut(t *testing.T) {
	records := []map[string]any{}
	for n := range 12 {
		records = append(records, record(n+1, nil))
	}
	w := newWorld(t, records...)
	w.run()
	ids := w.ids()

	w.records = slices.Clone(records)
	w.records[0] = record(1, map[string]any{"type": "WARNING"})                                           // unreadable
	w.records[1] = record(2, map[string]any{"license": map[string]any{"name": "House rules", "uri": ""}}) // license unknown
	w.records[2] = record(3, map[string]any{"start_on": "2026-05-04", "end_on": "2026-05-01"})            // called off
	w.records[3] = record(4, map[string]any{"license": nil})
	w.change("2026-05-10T10:00:00Z")
	w.run()
	now := w.ids()
	if now[testID(1)] != ids[testID(1)] || now[testID(2)] != 0 || now[testID(3)] != 0 || now[testID(4)] != 0 || len(now) != 9 {
		t.Errorf("stored: %v", now)
	}
	check := func() {
		t.Helper()
		detail, _ := w.said["detail"].(string)
		if w.said["skipped"] != 2 || w.said["unlicensed"] != 2 || !strings.Contains(detail, "House rules (Trail office): 1") || !strings.Contains(detail, testID(1)) {
			t.Errorf("message: %v", w.said)
		}
	}
	check()
	w.run() // unchanged, and still incomplete
	if w.loaded() {
		t.Error("loaded without a change")
	}
	check()
	if st, err := w.reader().Status(w.visitor(), w.now); err != nil || st.Sources[0].Unlicensed != 2 {
		t.Errorf("status: %+v %v", st, err)
	}

	// All of them lose their license: the stock is complete, only empty.
	for n := range w.records {
		w.records[n] = record(n+1, map[string]any{"license": map[string]any{"name": swissName, "uri": "https://elsewhere.example/"}})
	}
	w.change("2026-05-10T11:00:00Z")
	w.run()
	if len(w.ids()) != 0 || w.said["unlicensed"] != 12 {
		t.Errorf("stored without a license: %v %v", w.ids(), w.said)
	}
}

func layersOf(t *testing.T, data []byte) map[string][]*geojson.Feature {
	t.Helper()
	layers, err := mvt.Unmarshal(data)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]*geojson.Feature{}
	for _, l := range layers {
		out[l.Name] = l.Features
	}
	return out
}

func TestTiles(t *testing.T) {
	bowtie := [][][][]float64{{{{9.0, 47.0}, {9.03, 47.03}, {9.03, 47.0}, {9.0, 47.02}, {9.0, 47.0}}}}
	w := newWorld(t,
		record(1, nil),
		record(2, map[string]any{"activity_ids": []int{1}, "end_on_preliminary": true, "geometry": map[string]any{"type": "Point", "coordinates": []float64{9.01, 47.01}}}),
		record(3, map[string]any{"type": "NOTICE", "geometry": map[string]any{"type": "MultiPoint", "coordinates": [][]float64{{9.01, 47.02}, {9.02, 47.02}}}}),
		record(4, map[string]any{"geometry": map[string]any{"type": "MultiPolygon", "coordinates": bowtie}}),
		record(5, map[string]any{"geometry": map[string]any{"type": "Point", "coordinates": []float64{-70, -33}}}),
	)
	r := w.reader()
	if data, state, err := r.Tile(w.visitor(), 0, 0, 0); err != nil || len(data) != 0 || state == "" {
		t.Fatalf("before the first load: %d bytes, %q, %v", len(data), state, err)
	}
	w.run()
	data, state, err := r.Tile(w.visitor(), 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if world := layersOf(t, data); len(world["symbols"]) != 6 || len(world["shapes"]) != 0 {
		t.Errorf("the whole world: %d symbols, %d shapes", len(world["symbols"]), len(world["shapes"]))
	}

	// Next to the edge of the world: the north-east, north-west and south-west quarter.
	for tile, want := range map[[2]uint32]int{{1, 0}: 5, {0, 0}: 0, {0, 1}: 1} {
		data, _, err := r.Tile(w.visitor(), 1, tile[0], tile[1])
		if err != nil || len(layersOf(t, data)["symbols"]) != want {
			t.Errorf("tile %v: %d symbols, want %d, %v", tile, len(layersOf(t, data)["symbols"]), want, err)
		}
	}

	// 9.0–9.03 east, 47.0–47.03 north.
	data, again, err := r.Tile(w.visitor(), 8, 134, 90)
	if err != nil || again != state {
		t.Fatalf("state %q and %q: %v", state, again, err)
	}
	near, ids := layersOf(t, data), w.ids()
	if len(near["symbols"]) != 5 || len(near["shapes"]) != 2 {
		t.Fatalf("near: %d symbols, %d shapes", len(near["symbols"]), len(near["shapes"]))
	}
	for _, f := range near["symbols"] {
		p := f.Properties
		switch id := int64(p["id"].(float64)); id {
		case ids[testID(1)]:
			if p["kind"] != "closure" || p["climbing_only"] != false || p["from"] != float64(1777845600) || p["until"] != float64(1779314400) || p["first_day"] != "2026-05-04" {
				t.Errorf("properties: %v", p)
			}
		case ids[testID(2)]:
			if _, ok := p["until"]; ok || p["climbing_only"] != true {
				t.Errorf("a climbing rock without an end: %v", p)
			}
		case ids[testID(3)]:
			if p["kind"] != "hint" {
				t.Errorf("hint: %v", p)
			}
		}
	}
	if data, _, err := r.Tile(w.visitor(), 14, 0, 0); err != nil || len(data) != 0 {
		t.Errorf("an empty place: %d bytes, %v", len(data), err)
	}

	// A new stock and other licenses are new states.
	w.records = w.records[:1]
	w.change("2026-05-10T10:00:00Z")
	w.run()
	data, next, err := r.Tile(w.visitor(), 8, 134, 90)
	if err != nil || next == state || len(layersOf(t, data)["symbols"]) != 1 {
		t.Errorf("after a change: state %q, %v", next, err)
	}
	r.Sources[0].Licenses = slices.DeleteFunc(slices.Clone(r.Sources[0].Licenses), func(l CheckedLicense) bool { return l.Name == swissName })
	if data, _, err := r.Tile(w.visitor(), 8, 134, 90); err != nil || len(data) != 0 {
		t.Errorf("shown without a license: %d bytes, %v", len(data), err)
	}
	if _, err := r.Detail(w.visitor(), w.ids()[testID(1)], w.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("details without a license: %v", err)
	}
	if st, err := r.Status(w.visitor(), w.now); err != nil || st.Sources[0].Unlicensed != 1 || len(st.Sources[0].Credits) != 0 {
		t.Errorf("status without the license: %+v %v", st, err)
	}
}

func TestStatusAndDetail(t *testing.T) {
	w := newWorld(t,
		record(1, map[string]any{"daytime_start": "07:30:00", "daytime_end": "18:00:00"}),
		record(2, map[string]any{"activity_ids": []int{5}}),
		record(3, map[string]any{"source_id": 3, "license": map[string]any{"name": cc0Name, "uri": cc0URI}, "end_on_preliminary": true, "responsible_organization": nil}),
	)
	r := w.reader()
	st, err := r.Status(w.visitor(), w.now)
	if err != nil || len(st.Sources) != 1 || st.Sources[0].LastSuccess != nil || st.Sources[0].Stale || st.TileState == "" {
		t.Fatalf("before the first load: %+v %v", st, err)
	}
	w.run()
	if st, err = r.Status(w.visitor(), w.now.Add(26*time.Hour)); err != nil || st.Sources[0].Stale {
		t.Errorf("after 26 hours: %+v %v", st, err)
	}
	_, state, err := r.Tile(w.visitor(), 0, 0, 0)
	if err != nil || state != st.TileState {
		t.Errorf("status and tiles name different states: %q %q %v", st.TileState, state, err)
	}
	credits := st.Sources[0].Credits
	if len(credits) != 2 || credits[0].Author.Name != "Trail office" || !credits[0].Required || len(credits[0].Datasets) != 3 ||
		credits[1].Author.Name != "Sample valley" || credits[1].Required || len(credits[1].Datasets) != 0 {
		t.Errorf("credits: %+v", credits)
	}

	ids := w.ids()
	d, err := r.Detail(w.visitor(), ids[testID(1)], w.now.Add(27*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if d.FirstDay != "2026-05-04" || d.LastDay != "2026-05-20" || d.DayFrom != "07:30" || d.DayUntil != "18:00" || d.EndProvisional || !d.Stale ||
		d.Names["de"] != "Weg 1" || d.Organization == nil || d.Organization.Name != "Sample district" || d.Publisher.Name != "Trail office" ||
		len(d.Credit.Datasets) != 1 || d.Credit.License.Name != swissName || d.Source.Name != "Digitize the Planet" {
		t.Errorf("details: %+v", d)
	}
	if d, err := r.Detail(w.visitor(), ids[testID(3)], w.now); err != nil || !d.EndProvisional || d.Organization != nil || d.Stale {
		t.Errorf("without an end and an organization: %+v %v", d, err)
	}
	if _, err := r.Detail(w.visitor(), 1<<40, w.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown number: %v", err)
	}
	// Only the task writes.
	var may bool
	if err := w.pool.QueryRow(w.visitor(), `SELECT has_table_privilege('geo_notices', 'INSERT, UPDATE, DELETE')`).Scan(&may); err != nil || may {
		t.Errorf("an account may write notices: %v %v", may, err)
	}
}
