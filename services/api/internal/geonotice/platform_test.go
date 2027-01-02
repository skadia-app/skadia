package geonotice

import (
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// platform stands in for the service. Its notices are invented and only
// follow the form of the real ones.
type platform struct {
	*httptest.Server
	pageSize int
	records  []map[string]any
	changes  []map[string]any // what updated_after finds
	deleted  []map[string]any
	// before runs ahead of each answer and may answer instead.
	before   func(w http.ResponseWriter, r *http.Request) bool
	requests []string
}

const (
	cc0Name, cc0URI     = "CC0 1.0", "https://creativecommons.org/publicdomain/zero/1.0/"
	byName, byURI       = "CC BY 4.0", "https://creativecommons.org/licenses/by/4.0/"
	swissName, swissURI = "opendata.swiss 0", "https://opendata.swiss/de/terms-of-use"
)

func newPlatform(t *testing.T, records ...map[string]any) (*platform, Source) {
	t.Helper()
	p := &platform{pageSize: 2, records: records}
	p.Server = httptest.NewTLSServer(p)
	t.Cleanup(p.Close)
	client := httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(p.URL)},
		TLSConfig:    &tls.Config{RootCAs: p.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
	})
	return p, DigitizeThePlanet(client, p.URL+"/api/v2/")
}

func (p *platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.requests = append(p.requests, r.URL.RequestURI())
	if r.Header.Get("User-Agent") != "Skadia" || r.Header.Get("Accept-Encoding") != "gzip" {
		http.Error(w, "unexpected headers", http.StatusBadRequest)
		return
	}
	if p.before != nil && p.before(w, r) {
		return
	}
	switch path := strings.TrimPrefix(r.URL.Path, "/api/v2/"); {
	case path == "closures-and-notices-sources":
		answer(w, []map[string]any{
			{"id": 1, "kind": "PLATFORM", "name": "Digitize the Planet", "url": "https://digitizetheplanet.org/"},
			{"id": 2, "kind": "EXTERNAL", "name": "Trail office", "url": "https://trails.example/"},
			{"id": 3, "kind": "EXTERNAL", "name": "Sample valley", "url": "javascript:alert(1)"},
		})
	case path == "closures-and-notices/deleted":
		p.page(w, r, p.deleted)
	case path == "closures-and-notices" && r.URL.Query().Has("updated_after"):
		p.page(w, r, p.changes)
	case path == "closures-and-notices":
		p.page(w, r, p.records)
	default:
		http.NotFound(w, r)
	}
}

func (p *platform) page(w http.ResponseWriter, r *http.Request, all []map[string]any) {
	number, _ := strconv.Atoi(r.URL.Query().Get("page"))
	from := min((number-1)*p.pageSize, len(all))
	to := min(from+p.pageSize, len(all))
	var next any
	if to < len(all) {
		next = "more"
	}
	answer(w, map[string]any{"count": len(all), "next": next, "results": append([]map[string]any{}, all[from:to]...)})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Encoding", "gzip")
	zipped := gzip.NewWriter(w)
	_ = json.NewEncoder(zipped).Encode(v)
	_ = zipped.Close()
}

func testID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// record is a closed trail; with changes some of its fields.
func record(n int, with map[string]any) map[string]any {
	r := map[string]any{
		"uuid": testID(n), "type": "CLOSURE", "reason_id": 6, "activity_ids": []int{50},
		"name": fmt.Sprintf("Trail %d", n), "name_de": fmt.Sprintf("Weg %d", n), "name_en": nil,
		"description": "", "description_de": "Die Brücke fehlt.",
		"start_on": "2026-05-04", "end_on": "2026-05-20", "end_on_preliminary": false,
		"daytime_start": nil, "daytime_end": nil, "updated_at": "2026-05-01T10:00:00.5Z",
		"source_id": 2, "license": map[string]any{"name": swissName, "uri": swissURI},
		"responsible_organization": map[string]any{"id": 9, "name": "Sample district", "url": "https://district.example/"},
		"geometry":                 map[string]any{"type": "MultiLineString", "coordinates": [][][]float64{{{9.0, 47.0}, {9.02, 47.0}}}},
		"one_way":                  false,
		"osm_ways":                 []map[string]any{{"way_id": 700 + n, "start": 0.9, "end": 0.1}},
	}
	maps.Copy(r, with)
	return r
}

var testDay = time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)

// noChanges is the signal of a platform without changes and deletions.
var noChanges = func() string {
	sum := sha256.Sum256([]byte("\n\n"))
	return hex.EncodeToString(sum[:])
}()

func load(t *testing.T, source Source) ([]Entry, error) {
	t.Helper()
	loaded, err := source.Load(t.Context(), testDay, noChanges)
	return loaded.Entries, err
}

// one loads a single record.
func one(t *testing.T, with map[string]any) Entry {
	t.Helper()
	_, source := newPlatform(t, record(1, with))
	entries, err := load(t, source)
	if err != nil || len(entries) != 1 {
		t.Fatalf("%d entries: %v", len(entries), err)
	}
	return entries[0]
}

func readable(t *testing.T, with map[string]any) *Notice {
	t.Helper()
	e := one(t, with)
	if e.Notice == nil {
		t.Fatalf("not readable: %s", e.Problem)
	}
	return e.Notice
}

func TestPlatformRecord(t *testing.T) {
	e := one(t, nil)
	n := e.Notice
	if n == nil {
		t.Fatal(e.Problem)
	}
	if e.ID != testID(1) || e.Publisher != (Party{ID: "2", Name: "Trail office", URL: "https://trails.example/"}) ||
		e.Organization != (Party{Name: "Sample district", URL: "https://district.example/"}) || e.License != (License{swissName, swissURI}) {
		t.Errorf("who and under which license: %+v", e)
	}
	if n.Kind != KindClosure || n.Reason != "construction" || !slices.Equal(n.Activities, []string{ActivityAccess}) {
		t.Errorf("what: %+v", n)
	}
	if !maps.Equal(n.Names, map[string]string{"de": "Weg 1"}) || !maps.Equal(n.Descriptions, map[string]string{"de": "Die Brücke fehlt."}) {
		t.Errorf("texts: %v %v", n.Names, n.Descriptions)
	}
	// Whole days in Zurich, two hours ahead of UTC in May.
	if n.Zone != "Europe/Zurich" || !n.From.Equal(time.Date(2026, 5, 3, 22, 0, 0, 0, time.UTC)) || !n.Until.Equal(time.Date(2026, 5, 20, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("when: %s %s – %s", n.Zone, n.From, n.Until)
	}
	if !slices.Equal(n.Ways, []Way{{ID: 701, Start: 0.9, End: 0.1}}) {
		t.Errorf("ways: %v", n.Ways)
	}
	if len(n.Areas) != 1 || n.Areas[0].Symbol != [2]float64{9.01, 47} {
		t.Errorf("areas: %+v", n.Areas)
	}
	if n.URL != "https://platform.digitizetheplanet.org/closures-and-notices/"+testID(1) {
		t.Errorf("address: %s", n.URL)
	}
}

func TestPlatformDays(t *testing.T) {
	at := func(lng, lat float64) map[string]any {
		return map[string]any{"type": "Point", "coordinates": []float64{lng, lat}}
	}
	for _, c := range []struct {
		name        string
		with        map[string]any
		zone        string
		from, until string
	}{
		{"clocks go forward", map[string]any{"start_on": "2026-03-29", "end_on": "2026-03-29"}, "Europe/Zurich", "2026-03-28T23:00:00Z", "2026-03-29T22:00:00Z"},
		{"clocks go back", map[string]any{"start_on": "2026-10-25", "end_on": "2026-10-25"}, "Europe/Zurich", "2026-10-24T22:00:00Z", "2026-10-25T23:00:00Z"},
		{"west of Greenwich", map[string]any{"geometry": at(-105.5, 40), "start_on": "2026-05-04", "end_on": "2026-05-04"}, "America/Denver", "2026-05-04T06:00:00Z", "2026-05-05T06:00:00Z"},
		{"far east", map[string]any{"geometry": at(172.6, -43.5), "start_on": "2026-06-04", "end_on": "2026-06-04"}, "Pacific/Auckland", "2026-06-03T12:00:00Z", "2026-06-04T12:00:00Z"},
	} {
		n := readable(t, c.with)
		if n.Zone != c.zone || n.From.UTC().Format(time.RFC3339) != c.from || n.Until.UTC().Format(time.RFC3339) != c.until {
			t.Errorf("%s: %s %s – %s", c.name, n.Zone, n.From.UTC().Format(time.RFC3339), n.Until.UTC().Format(time.RFC3339))
		}
	}
	n := readable(t, map[string]any{"end_on_preliminary": true, "daytime_start": "07:30:00", "daytime_end": "18:00:00", "one_way": true})
	if !n.EndProvisional || n.DayFrom != "07:30:00" || n.DayUntil != "18:00:00" || !n.OneWay {
		t.Errorf("open end and daily window: %+v", n)
	}
	if e := one(t, map[string]any{"start_on": "2026-05-04", "end_on": "2026-05-03"}); !e.Lifted || e.Notice != nil || e.Problem != "" {
		t.Errorf("an end before the start is a notice that was called off: %+v", e)
	}
}

func TestPlatformTexts(t *testing.T) {
	n := readable(t, map[string]any{
		"name_de": "Wald &amp; <b>Wiese</b>", "name_en": "  ", "name_fr": "Pont\u0000 \u202efermé",
		"description_de": "", "description_it": strings.Repeat("a", 5000),
	})
	if !maps.Equal(n.Names, map[string]string{"de": "Wald & <b>Wiese</b>", "fr": "Pont fermé"}) {
		t.Errorf("names: %q", n.Names)
	}
	if got := []rune(n.Descriptions["it"]); len(n.Descriptions) != 1 || len(got) != maxDescriptionRunes || got[len(got)-1] != '…' {
		t.Errorf("descriptions: %d characters", len(got))
	}
	e := one(t, map[string]any{"source_id": 3, "responsible_organization": map[string]any{"name": "Office", "url": "javascript:alert(1)"}})
	if e.Publisher.URL != "" || e.Organization.URL != "" {
		t.Errorf("only web addresses: %+v %+v", e.Publisher, e.Organization)
	}
	if e := one(t, map[string]any{"source_id": 99}); e.Publisher.ID != "99" || e.Publisher.Name != "Digitize the Planet" {
		t.Errorf("a publisher that is not in the list: %+v", e.Publisher)
	}
}

func TestPlatformKinds(t *testing.T) {
	n := readable(t, map[string]any{"type": "NOTICE", "reason_id": 999, "activity_ids": []int{5, 777, 1, 52}})
	if n.Kind != KindHint || n.Reason != ReasonOther || !slices.Equal(n.Activities, []string{ActivityClimbing, ActivityCycling, ActivityOther}) {
		t.Errorf("unknown reason and activity: %+v", n)
	}
	if n := readable(t, map[string]any{"reason_id": nil, "activity_ids": []int{}, "osm_ways": nil}); n.Reason != ReasonOther || !slices.Equal(n.Activities, []string{ActivityOther}) || len(n.Ways) != 0 {
		t.Errorf("nothing said: %+v", n)
	}
	if n := readable(t, map[string]any{"geometry": map[string]any{"type": "MultiPoint", "coordinates": [][]float64{{9, 47}, {9.1, 47.1}}}}); len(n.Areas) != 2 {
		t.Errorf("every point has a symbol: %+v", n.Areas)
	}
	for name, with := range map[string]map[string]any{
		"kind":       {"type": "WARNING"},
		"dates":      {"end_on": nil},
		"daytime":    {"daytime_start": "early"},
		"changed":    {"updated_at": nil},
		"direction":  {"one_way": nil},
		"no place":   {"geometry": nil},
		"empty line": {"geometry": map[string]any{"type": "MultiLineString", "coordinates": [][][]float64{}}},
		"open ring":  {"geometry": map[string]any{"type": "MultiPolygon", "coordinates": [][][][]float64{{{{9, 47}, {9.1, 47}, {9.1, 47.1}}}}}},
		"off earth":  {"geometry": map[string]any{"type": "Point", "coordinates": []float64{190, 47}}},
		"way share":  {"osm_ways": []map[string]any{{"way_id": 1, "start": 0, "end": 1.5}}},
	} {
		if e := one(t, with); e.Problem == "" || e.Notice != nil || e.ID != testID(1) || e.License.Name != swissName {
			t.Errorf("%s: want an unreadable entry with its license: %+v", name, e)
		}
	}
}

func TestPlatformPages(t *testing.T) {
	five := []map[string]any{record(1, nil), record(2, nil), record(3, nil), record(4, nil), record(5, nil)}
	p, source := newPlatform(t, five...)
	entries, err := load(t, source)
	if err != nil || len(entries) != 5 {
		t.Fatalf("%d entries: %v", len(entries), err)
	}
	if !slices.ContainsFunc(p.requests, func(asked string) bool {
		return strings.Contains(asked, "ends_after=2026-05-09") && strings.Contains(asked, "page=3")
	}) {
		t.Errorf("want the notices that still apply west of Greenwich, to the last page: %s", p.requests)
	}

	for name, spoil := range map[string]func(p *platform, w http.ResponseWriter, r *http.Request) bool{
		"a record less while turning the page": func(p *platform, _ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") == "2" {
				p.records = five[1:]
			}
			return false
		},
		"one deleted and one new": func(p *platform, _ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") == "2" {
				p.records = append(slices.Clone(five[:1:1]), five[1], five[1], five[3], five[4])
			}
			return false
		},
		"a failing page": func(_ *platform, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") == "3" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			return false
		},
		"a change while it is read": func(p *platform, _ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") == "3" {
				p.changes = []map[string]any{{"uuid": testID(1), "updated_at": "2026-05-10T10:00:00Z"}}
			}
			return false
		},
		"no publishers": func(_ *platform, w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "-sources") {
				w.WriteHeader(http.StatusBadGateway)
				return true
			}
			return false
		},
		"a broken page": func(_ *platform, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Get("page") == "2" {
				_, _ = w.Write([]byte(`{"count": 5, "results": [`))
				return true
			}
			return false
		},
		"a page without a total": func(_ *platform, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Has("page") {
				answer(w, map[string]any{"results": []any{}})
				return true
			}
			return false
		},
		"pages without end": func(_ *platform, w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Query().Has("page") {
				answer(w, map[string]any{"count": 0, "next": "more", "results": []any{}})
				return true
			}
			return false
		},
	} {
		p, source := newPlatform(t, five...)
		p.before = func(w http.ResponseWriter, r *http.Request) bool { return spoil(p, w, r) }
		if entries, err := load(t, source); err == nil {
			t.Errorf("%s: took %d entries for the whole stock", name, len(entries))
		}
	}

	_, source = newPlatform(t, record(1, map[string]any{"uuid": ""}))
	if _, err := load(t, source); err == nil {
		t.Error("a record without an identifier was accepted")
	}
}

func TestPlatformAnswerSize(t *testing.T) {
	p, source := newPlatform(t)
	p.before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header().Set("Content-Encoding", "gzip")
		zipped := gzip.NewWriter(w)
		block := []byte(strings.Repeat(" ", 1<<20))
		for range maxPageBytes>>20 + 1 {
			_, _ = zipped.Write(block)
		}
		_ = zipped.Close()
		return true
	}
	if _, err := load(t, source); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("an answer that grows beyond the limit when unpacked: %v", err)
	}

	// The pages of a listing share one limit.
	p.before = nil
	url, left := p.URL+"/api/v2/closures-and-notices-sources", int64(1000)
	var list []any
	for pages := 0; ; pages++ {
		err := getJSON(t.Context(), source.Feed.(*platformFeed).client, url, &left, &list)
		if err == nil && pages < 10 {
			continue
		}
		if pages == 0 || !errors.Is(err, errTooLarge) {
			t.Errorf("after %d pages: %v", pages, err)
		}
		return
	}
}

func TestPlatformSignal(t *testing.T) {
	p, source := newPlatform(t)
	p.changes = []map[string]any{{"uuid": testID(1), "updated_at": "2026-05-09T10:00:00Z"}, {"uuid": testID(2), "updated_at": "2026-05-09T11:00:00Z"}, {"uuid": testID(3), "updated_at": "2026-05-09T12:00:00Z"}}
	signal := func() string {
		t.Helper()
		s, err := source.Signal(t.Context(), testDay)
		if err != nil {
			t.Fatal(err)
		}
		return signalOf(testDay, s)
	}
	first := signal()
	if !strings.Contains(p.requests[0], "updated_after=2026-05-09") {
		t.Errorf("asked %s", p.requests[0])
	}
	slices.Reverse(p.changes)
	if signal() != first {
		t.Error("the order of the source is no change")
	}
	p.changes[0]["updated_at"] = "2026-05-09T12:00:01Z"
	second := signal()
	p.deleted = []map[string]any{{"uuid": testID(4), "name": "Trail", "deleted_at": "2026-05-09T13:00:00Z"}}
	third := signal()
	tomorrow := testDay.AddDate(0, 0, 1)
	next, err := source.Signal(t.Context(), tomorrow)
	next = signalOf(tomorrow, next)
	if err != nil || len(map[string]bool{first: true, second: true, third: true, next: true}) != 4 {
		t.Errorf("a change, a deletion and a new day each count: %v", err)
	}
}
