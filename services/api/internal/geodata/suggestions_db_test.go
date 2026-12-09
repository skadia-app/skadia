package geodata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The suggestion tests use synthetic square "countries" in the open South
// Pacific, where no other test places activities, so rows other tests
// committed to the shared test database cannot reach them.

// squarePolygon returns a GeoJSON MultiPolygon of the box w, s, e, n.
func squarePolygon(w, s, e, n float64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"type":"MultiPolygon","coordinates":[[[[%[1]g,%[2]g],[%[3]g,%[2]g],[%[3]g,%[4]g],[%[1]g,%[4]g],[%[1]g,%[2]g]]]]}`,
		w, s, e, n))
}

// suggestionTestCatalogue lists the regions in order; extra polygons belong
// to catalogue areas that are no suggestion region.
func suggestionTestCatalogue(regions []string, polys map[string]json.RawMessage) suggestionCatalogue {
	return suggestionCatalogue{
		regions: regions,
		polygon: func(id string) (json.RawMessage, bool) { p, ok := polys[id]; return p, ok },
	}
}

// suggestionFixture inserts users and activities inside a transaction.
type suggestionFixture struct {
	t  *testing.T
	tx pgx.Tx
}

func newSuggestionFixture(t *testing.T) *suggestionFixture {
	t.Helper()
	return &suggestionFixture{t: t, tx: storeTestTx(t)}
}

// user inserts a user; deleted marks it as deleted.
func (f *suggestionFixture) user(deleted bool) string {
	f.t.Helper()
	id := uuid.NewString()
	if _, err := f.tx.Exec(context.Background(), `
		INSERT INTO users (id, username, email, email_verified, registration_source, is_admin, is_active, deleted_at)
		VALUES ($1, $2, $3, true, 'test', false, true, CASE WHEN $4 THEN now() END)`,
		id, "sugg-"+id, "sugg-"+id+"@example.test", deleted); err != nil {
		f.t.Fatalf("insert user: %v", err)
	}
	return id
}

// activityOpts are the filter columns of a test activity.
type activityOpts struct {
	virtual, indoor bool
	parent          string
	noLocation      bool
}

// activity inserts an activity of user starting at lon, lat and returns
// its id.
func (f *suggestionFixture) activity(user string, lon, lat float64, o activityOpts) string {
	f.t.Helper()
	var parent *string
	if o.parent != "" {
		parent = &o.parent
	}
	var id string
	if err := f.tx.QueryRow(context.Background(), `
		INSERT INTO activities (user_id, sport_type, started_at, start_location, is_virtual, is_indoor, parent_id)
		VALUES ($1, 'cycling', now(), CASE WHEN $6 THEN NULL ELSE ST_SetSRID(ST_MakePoint($2, $3), 4326) END, $4, $5, $7)
		RETURNING id`, user, lon, lat, o.virtual, o.indoor, o.noLocation, parent).Scan(&id); err != nil {
		f.t.Fatalf("insert activity: %v", err)
	}
	return id
}

func strPtr(s string) *string { return &s }

func TestSuggestions_CountsThresholdAndPrivacy(t *testing.T) {
	f := newSuggestionFixture(t)
	ctx := context.Background()

	polys := map[string]json.RawMessage{
		"x": squarePolygon(-150, -40, -148, -38),
		"y": squarePolygon(-147, -40, -145, -38),
		"z": squarePolygon(-144, -40, -142, -38),
		"v": squarePolygon(-150, -36, -148, -34),
		"u": squarePolygon(-144, -36, -142, -34),
		// Two buffers that overlap on -148..-147.
		"w1": squarePolygon(-150, -44, -147, -42),
		"w2": squarePolygon(-148, -44, -145, -42),
		// Catalogue area that is no suggestion region (a subdivision).
		"zcover": squarePolygon(-143.5, -39.5, -143, -39),
	}
	cat := suggestionTestCatalogue([]string{"u", "v", "w1", "w2", "x", "y", "z"}, polys)

	areas := []Area{
		// OSM data from its catalogue polygon: covers.
		{ID: "zcover", Kind: AreaKindCatalog, BBox: BBox{MinLon: -170, MinLat: -60, MaxLon: -100, MaxLat: -10},
			Features: []Feature{FeatureOSMData}},
		// The region's own area without OSM data: covers nothing, is offered
		// for a change.
		{ID: "z", Kind: AreaKindCatalog, BBox: BBox{MinLon: -144, MinLat: -40, MaxLon: -142, MaxLat: -38},
			Features: []Feature{FeatureElevation}},
		// OSM data but being deleted: covers nothing.
		{ID: "area-del", Kind: AreaKindBBox, BBox: BBox{MinLon: -142.6, MinLat: -38.6, MaxLon: -142.2, MaxLat: -38.2},
			Features: []Feature{FeatureOSMData}, RequestedOps: []Op{OpDelete}},
		// A rectangle with OSM data: covers its bbox (off the grid cells,
		// so its points are tested one by one).
		{ID: "area-rect", Kind: AreaKindBBox, BBox: BBox{MinLon: -149.6, MinLat: -35.6, MaxLon: -149.1, MaxLat: -35.1},
			Features: []Feature{FeatureOSMData}},
		// A catalogue area outside the catalogue (adopted id): covers its
		// stored bbox (one whole grid cell).
		{ID: "adopted-q", Kind: AreaKindCatalog, BBox: BBox{MinLon: -143.5, MinLat: -35.5, MaxLon: -143, MaxLat: -35},
			Features: []Feature{FeatureOSMData}},
	}

	a, b, c, d := f.user(false), f.user(false), f.user(false), f.user(false)
	e, g, h := f.user(false), f.user(false), f.user(true)

	// X: B, C, D -> listed, own 0, others 3, no box.
	f.activity(b, -149.5, -39.5, activityOpts{})
	f.activity(b, -149.4, -39.4, activityOpts{})
	f.activity(c, -148.5, -38.5, activityOpts{})
	f.activity(d, -149, -39, activityOpts{})

	// Y: B, C -> not listed. Each excluded activity would be a third user.
	f.activity(b, -146.5, -39.5, activityOpts{})
	f.activity(c, -146, -39, activityOpts{})
	f.activity(d, -145.5, -38.5, activityOpts{virtual: true})
	f.activity(e, -145.5, -39.5, activityOpts{indoor: true})
	parent := f.activity(g, -100, -50, activityOpts{}) // open sea: in no region
	f.activity(g, -146.2, -38.8, activityOpts{parent: parent})
	f.activity(h, -146.4, -38.4, activityOpts{})
	f.activity(e, 0, 0, activityOpts{noLocation: true})

	// Z: A twice (one in the region's own area without OSM data, one in
	// an area being deleted) + B -> own 2, others 0, box from A only.
	f.activity(a, -143.8, -39.8, activityOpts{})
	f.activity(a, -142.4, -38.4, activityOpts{})
	f.activity(a, -143.2, -39.2, activityOpts{})              // inside zcover: not counted
	f.activity(a, -142.1, -38.1, activityOpts{virtual: true}) // virtual: not counted
	f.activity(a, -142.9, -39.0, activityOpts{indoor: true})  // indoor: not counted
	f.activity(b, -142.05, -38.05, activityOpts{})            // outside A's extent

	// V: B, C, D but D's point lies in the rectangle area -> no other
	// users; A's point in the same grid cell, outside the rectangle,
	// counts -> own 1, others 0.
	f.activity(b, -148.5, -34.5, activityOpts{})
	f.activity(c, -148.6, -34.6, activityOpts{})
	f.activity(d, -149.2, -35.2, activityOpts{})
	f.activity(a, -149.05, -35.05, activityOpts{})

	// U: B, C, D but C's point lies in the adopted area's bbox -> not listed.
	f.activity(b, -142.5, -34.5, activityOpts{})
	f.activity(c, -143.2, -35.2, activityOpts{})
	f.activity(d, -142.6, -34.6, activityOpts{})

	// W: A's point in both buffers, deeper in w2 (0.8 from its edge
	// against 0.2 from w1's) -> w2 only.
	f.activity(a, -147.2, -43, activityOpts{})

	got, err := suggestionsFrom(ctx, f.tx, a, areas, cat)
	if err != nil {
		t.Fatal(err)
	}
	want := []Suggestion{
		{RegionID: "z", OwnActivities: 2, OtherUsers: 0,
			OwnBBox: &BBox{MinLon: -143.8, MinLat: -39.8, MaxLon: -142.4, MaxLat: -38.4}, AreaID: strPtr("z")},
		{RegionID: "v", OwnActivities: 1, OtherUsers: 0,
			OwnBBox: &BBox{MinLon: -149.05, MinLat: -35.05, MaxLon: -149.05, MaxLat: -35.05}},
		{RegionID: "w2", OwnActivities: 1, OtherUsers: 0,
			OwnBBox: &BBox{MinLon: -147.2, MinLat: -43, MaxLon: -147.2, MaxLat: -43}},
		{RegionID: "x", OwnActivities: 0, OtherUsers: 3},
	}
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(want)
		t.Fatalf("suggestions\n got %s\nwant %s", gj, wj)
	}

	// Another admin sees B, C, D's country the same way and A's countries
	// only where three other users are: none.
	got, err = suggestionsFrom(ctx, f.tx, b, areas, cat)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(got))
	for i, s := range got {
		ids[i] = s.RegionID
	}
	// B has own points in x, y, z, v, u.
	if want := []string{"x", "u", "v", "y", "z"}; !slices.Equal(ids, want) {
		t.Fatalf("admin B: regions %v, want %v", ids, want)
	}
	for _, s := range got {
		if s.OtherUsers != 0 {
			t.Errorf("admin B: %s reports %d other users below the threshold", s.RegionID, s.OtherUsers)
		}
		if s.OwnBBox == nil {
			t.Errorf("admin B: %s without own box", s.RegionID)
		}
	}
}

func TestSuggestions_EqualDepthFallsBackToID(t *testing.T) {
	f := newSuggestionFixture(t)
	polys := map[string]json.RawMessage{
		"w1": squarePolygon(-150, -44, -147, -42),
		"w2": squarePolygon(-148, -44, -145, -42),
	}
	a := f.user(false)
	// 0.5 from both edges.
	f.activity(a, -147.5, -43, activityOpts{})
	got, err := suggestionsFrom(context.Background(), f.tx, a, nil,
		suggestionTestCatalogue([]string{"w2", "w1"}, polys))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RegionID != "w1" || got[0].OwnActivities != 1 {
		t.Fatalf("got %+v, want w1 with one own activity", got)
	}
}

func TestSuggestions_NoRegionsAndNoPoints(t *testing.T) {
	f := newSuggestionFixture(t)
	a := f.user(false)
	got, err := suggestionsFrom(context.Background(), f.tx, a, nil, suggestionTestCatalogue(nil, nil))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no regions: %v %v", got, err)
	}
	got, err = suggestionsFrom(context.Background(), f.tx, a, nil,
		suggestionTestCatalogue([]string{"x"}, map[string]json.RawMessage{"x": squarePolygon(-150, -40, -148, -38)}))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no points: %v %v", got, err)
	}
}

// TestSuggestions_RealCatalogue runs the query with the real catalogue
// polygons: the catalogue loads, every country polygon is valid input, and
// a point far inside a country names it.
func TestSuggestions_RealCatalogue(t *testing.T) {
	f := newSuggestionFixture(t)
	cat := catalogueSuggestions()
	if len(cat.regions) < 150 {
		t.Fatalf("catalogue suggestion regions: %d", len(cat.regions))
	}
	a := f.user(false)
	// Synthetic point in the middle of the Australian interior.
	f.activity(a, 134, -25, activityOpts{})
	got, err := Suggestions(context.Background(), f.tx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The query counts every user's activities, so rows other tests left in
	// the shared database may add further regions: only the region of the
	// synthetic point is asserted.
	au := findSuggestion(got, "australia")
	if au == nil || au.OwnActivities != 1 {
		t.Fatalf("got %+v, want australia with one own activity", got)
	}
	// A catalogue area with OSM data covers its polygon.
	got, err = Suggestions(context.Background(), f.tx, a, []Area{
		{ID: "australia", Kind: AreaKindCatalog, BBox: BBox{MinLon: 110, MinLat: -45, MaxLon: 155, MaxLat: -10},
			Features: []Feature{FeatureOSMData}},
	})
	if err != nil || findSuggestion(got, "australia") != nil {
		t.Fatalf("covered: %+v %v", got, err)
	}
}

func findSuggestion(list []Suggestion, regionID string) *Suggestion {
	for i := range list {
		if list[i].RegionID == regionID {
			return &list[i]
		}
	}
	return nil
}

// TestSuggestion_ShapeCarriesNoForeignCoordinates pins the fields of the
// result: a new field must be checked against the privacy rule (only
// aggregates, coordinates only from the admin's own activities).
func TestSuggestion_ShapeCarriesNoForeignCoordinates(t *testing.T) {
	var names []string
	typ := reflect.TypeFor[Suggestion]()
	for i := range typ.NumField() {
		names = append(names, typ.Field(i).Name+" "+typ.Field(i).Type.String())
	}
	want := []string{"RegionID string", "OwnActivities int", "OtherUsers int", "OwnBBox *geodata.BBox", "AreaID *string"}
	if !slices.Equal(names, want) {
		t.Fatalf("Suggestion fields %v, want %v", names, want)
	}
}

func TestSuggestionCache_KeyTTLErrorsAndSharing(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	var (
		mu    sync.Mutex
		calls int
		fail  error
		gate  chan struct{}
	)
	c := NewSuggestionCache(10 * time.Minute)
	c.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	c.compute = func(_ context.Context, _ DB, admin string, areas []Area) ([]Suggestion, error) {
		mu.Lock()
		calls++
		err, g := fail, gate
		mu.Unlock()
		if g != nil {
			<-g
		}
		if err != nil {
			return nil, err
		}
		return []Suggestion{{RegionID: admin, OwnActivities: len(areas)}}, nil
	}
	ctx := context.Background()
	get := func(admin string, areas []Area) ([]Suggestion, error) { return c.Suggestions(ctx, nil, admin, areas) }
	count := func() int { mu.Lock(); defer mu.Unlock(); return calls }

	osmArea := Area{ID: "x", Kind: AreaKindCatalog, Features: []Feature{FeatureOSMData}}
	if _, err := get("a", []Area{osmArea}); err != nil || count() != 1 {
		t.Fatalf("first: %v calls %d", err, count())
	}
	// Same admin, same relevant area state (other fields differ): cached.
	other := osmArea
	other.Label, other.DesiredRev = "Renamed", 7
	if _, err := get("a", []Area{other}); err != nil || count() != 1 {
		t.Fatalf("irrelevant change: %v calls %d", err, count())
	}
	// Another admin, a deletion, a feature change: computed again.
	if _, err := get("b", []Area{osmArea}); err != nil || count() != 2 {
		t.Fatalf("other admin: calls %d", count())
	}
	deleting := osmArea
	deleting.RequestedOps = []Op{OpDelete}
	if _, err := get("a", []Area{deleting}); err != nil || count() != 3 {
		t.Fatalf("deletion: calls %d", count())
	}
	noOSM := osmArea
	noOSM.Features = []Feature{FeatureElevation}
	if _, err := get("a", []Area{noOSM}); err != nil || count() != 4 {
		t.Fatalf("features: calls %d", count())
	}
	// After the TTL: computed again.
	mu.Lock()
	now = now.Add(10 * time.Minute)
	mu.Unlock()
	if _, err := get("a", []Area{osmArea}); err != nil || count() != 5 {
		t.Fatalf("expired: calls %d", count())
	}
	// A failure is returned and not kept.
	mu.Lock()
	fail = errors.New("boom")
	mu.Unlock()
	if _, err := get("c", nil); err == nil || count() != 6 {
		t.Fatalf("failure: %v calls %d", err, count())
	}
	mu.Lock()
	fail = nil
	mu.Unlock()
	if got, err := get("c", nil); err != nil || len(got) != 1 || count() != 7 {
		t.Fatalf("after failure: %v %v calls %d", got, err, count())
	}
	// Concurrent requests for one key share one computation; a caller
	// whose context ends stops waiting without cancelling it.
	mu.Lock()
	gate = make(chan struct{})
	mu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Suggestions(cctx, nil, "d", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: %v", err)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if got, err := get("d", nil); err != nil || len(got) != 1 {
				t.Errorf("shared: %v %v", got, err)
			}
		})
	}
	for {
		c.mu.Lock()
		e := c.entries["d|"+suggestionAreaKey(nil)]
		c.mu.Unlock()
		if e != nil {
			break
		}
		runtime.Gosched()
	}
	close(gate)
	wg.Wait()
	if count() != 8 {
		t.Fatalf("shared computation: calls %d", count())
	}
}

// TestSuggestions_RegionBeingDeletedIsLeftOut: a region whose own area is
// being deleted offers no action (a change answers area_deleting, an add
// area_exists), so it is not listed, with or without OSM data; the area
// still covers nothing.
func TestSuggestions_RegionBeingDeletedIsLeftOut(t *testing.T) {
	f := newSuggestionFixture(t)
	polys := map[string]json.RawMessage{
		"x": squarePolygon(-150, -40, -148, -38),
		"y": squarePolygon(-147, -40, -145, -38),
		"z": squarePolygon(-144, -40, -142, -38),
	}
	cat := suggestionTestCatalogue([]string{"x", "y", "z"}, polys)
	a := f.user(false)
	f.activity(a, -149, -39, activityOpts{})
	f.activity(a, -146, -39, activityOpts{})
	f.activity(a, -143, -39, activityOpts{})
	deleting := []Op{OpDelete}
	areas := []Area{
		{ID: "x", Kind: AreaKindCatalog, BBox: BBox{MinLon: -150, MinLat: -40, MaxLon: -148, MaxLat: -38},
			Features: []Feature{FeatureOSMData}, RequestedOps: deleting},
		{ID: "y", Kind: AreaKindCatalog, BBox: BBox{MinLon: -147, MinLat: -40, MaxLon: -145, MaxLat: -38},
			Features: []Feature{FeatureElevation}, RequestedOps: deleting},
		// A rectangle being deleted inside z does not hide z.
		{ID: "area-del", Kind: AreaKindBBox, BBox: BBox{MinLon: -143.5, MinLat: -39.5, MaxLon: -142.5, MaxLat: -38.5},
			Features: []Feature{FeatureOSMData}, RequestedOps: deleting},
	}
	got, err := suggestionsFrom(context.Background(), f.tx, a, areas, cat)
	if err != nil {
		t.Fatal(err)
	}
	want := []Suggestion{{RegionID: "z", OwnActivities: 1,
		OwnBBox: &BBox{MinLon: -143, MinLat: -39, MaxLon: -143, MaxLat: -39}}}
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.Marshal(got)
		t.Fatalf("got %s, want only z", gj)
	}
}
