package geonotice

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// winter is an installation with one source of avalanche reports.
type winter struct {
	*reportServer
	t      *testing.T
	source Source
	pool   *pgxpool.Pool
	now    time.Time
	said   map[string]any // the gaps of the last run
}

func newWinter(t *testing.T, key string) *winter {
	t.Helper()
	w := &winter{t: t, now: evening.Add(10 * time.Minute)}
	w.reportServer, w.source = newReportServer(t, key)
	w.pool, _, _ = strict.OpenPrepared(t, installation, dbaccount.Strict)
	return w
}

func (w *winter) attempt() error {
	w.said, w.requests = nil, nil
	return w.source.Run(dbaccount.System(w.t.Context(), dbaccount.Maps), w.pool, w.now, false, func(code string, params map[string]any) {
		if code == MessageGaps {
			w.said = params
		}
	})
}

func (w *winter) run() {
	w.t.Helper()
	if err := w.attempt(); err != nil {
		w.t.Fatal(err)
	}
}

func (w *winter) reader() Reader { return Reader{DB: w.pool, Sources: []Source{w.source}} }

func (w *winter) visitor() context.Context {
	return dbaccount.As(w.t.Context(), "11111111-1111-4111-8111-111111111111")
}

func (w *winter) report(region string) RegionReport {
	w.t.Helper()
	d, err := w.reader().RegionReport(w.visitor(), region, w.now)
	if err != nil {
		w.t.Fatalf("%s: %v", region, err)
	}
	return d
}

func (w *winter) service(id string) ServiceStatus {
	w.t.Helper()
	st, err := w.reader().AvalancheStatus(w.visitor(), w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	return st.Services[slices.IndexFunc(st.Services, func(s ServiceStatus) bool { return s.ID == id })]
}

func level(d RegionReport) int {
	if d.Level == nil {
		return 0
	}
	return *d.Level
}

var (
	high  = map[string]any{"dangerRatings": []any{rating("high", nil)}}
	tyrol = []string{"AT-07-19"}
)

func TestIssuesFollowEachOther(t *testing.T) {
	w := newWinter(t, euregio)
	st, err := w.reader().AvalancheStatus(w.visitor(), w.now)
	if err != nil || len(st.Services) != 3 || st.Services[0].Until != nil || st.Sources[0].LastSuccess != nil {
		t.Fatalf("before the first run: %+v %v", st, err)
	}
	// A new installation in summer: the files are missing, and that is fine.
	if w.run(); w.service("AT-07").Until != nil {
		t.Error("a report out of nothing")
	}

	w.publish("de", "1", report("a", evening, append([]string{"IT-32-TN-01"}, tyrol...), high))
	w.run()
	if d := w.report("AT-07-19"); level(d) != 4 || d.Names["de"] == "" || d.Names["it"] == "" || d.Titles["de"] != "Erfundener Triebschnee." ||
		d.Publisher.Name != "Lawinenwarndienst des Landes Tirol" || d.Credit.Author.Name != d.Publisher.Name || !d.Credit.Required ||
		d.Credit.License.Name != "CC BY 4.0" || len(d.Credit.Datasets) != 1 || d.Source.Name != "avalanche.report" || d.Stale || d.Published == nil {
		t.Errorf("report: %+v", d)
	}
	if d := w.report("AT-07-20"); d.Level != nil || d.NoLevel != NoReport || len(d.Titles) != 0 {
		t.Errorf("a region without a report: %+v", d)
	}
	until := evening.AddDate(0, 0, 1)
	if s := w.service("AT-07"); s.Until == nil || !s.Until.Equal(until) || s.UnknownRegions != 0 {
		t.Errorf("service: %+v", s)
	}

	// Unchanged: only the marks are asked for.
	if w.run(); slices.ContainsFunc(w.requests, func(r string) bool { return strings.HasPrefix(r, "GET") }) {
		t.Errorf("loaded without a change: %v", w.requests)
	}

	// An update in the morning.
	w.now = evening.Add(15 * time.Hour)
	w.publish("de", "2", report("a", evening, append([]string{"IT-32-TN-01"}, tyrol...), nil))
	if w.run(); level(w.report("AT-07-19")) != 2 {
		t.Error("the update is missing")
	}

	// The next issue is there early, and nobody sees it before it begins.
	w.now = until.Add(-30 * time.Minute)
	w.publish("de", "3", report("b", until, tyrol, high))
	if w.run(); level(w.report("AT-07-19")) != 2 {
		t.Error("an issue applies before it begins")
	}
	w.now = until.Add(time.Minute)
	if w.run(); level(w.report("AT-07-19")) != 4 {
		t.Error("an issue that has begun is missing")
	}
	// The Trentino has none any more; its last one stays, and is over.
	if d := w.report("IT-32-TN-01"); level(d) != 2 || !d.Until.Equal(until) {
		t.Errorf("the last report of a service: %+v", d)
	}

	// Something goes wrong while the report applies.
	stored := w.report("AT-07-19")
	for name, breaks := range map[string]func(){
		"empty":      func() { w.publish("de", "4") },
		"gone":       func() { delete(w.files, "de") },
		"old again":  func() { w.publish("de", "2", report("a", evening, tyrol, nil)) },
		"unreadable": func() { w.publish("de", "5", report("c", until, tyrol, map[string]any{"validTime": nil})) },
		"not a list": func() {
			w.before = func(rw http.ResponseWriter, _ *http.Request) bool { answer(rw, map[string]any{}); return true }
		},
		"unavailable": func() {
			w.before = func(rw http.ResponseWriter, _ *http.Request) bool { rw.WriteHeader(http.StatusBadGateway); return true }
		},
	} {
		breaks()
		if err := w.attempt(); err == nil {
			t.Errorf("%s: no error", name)
		}
		if w.before = nil; level(w.report("AT-07-19")) != 4 || !w.report("AT-07-19").Until.Equal(stored.Until) {
			t.Errorf("%s: the stored report is gone", name)
		}
	}
	w.now = w.now.Add(2 * time.Hour)
	if !w.report("AT-07-19").Stale {
		t.Error("two hours without a success are not visible")
	}

	// Afterwards the same is a success: the season is over.
	w.now = until.AddDate(0, 3, 0)
	delete(w.files, "de")
	if w.run(); level(w.report("AT-07-19")) != 4 || w.report("AT-07-19").Stale {
		t.Error("the last report of the season is gone or outdated")
	}
	if s := w.service("AT-07"); !s.Until.Equal(until.AddDate(0, 0, 1)) {
		t.Errorf("end of the season: %+v", s)
	}
	// The first one of the next season.
	next := time.Date(2027, 12, 1, 16, 0, 0, 0, time.UTC)
	w.now = next.Add(time.Hour)
	w.publish("de", "6", report("d", next, tyrol, nil))
	if w.run(); level(w.report("AT-07-19")) != 2 {
		t.Error("the new season does not start")
	}
}

// One service goes missing from a file that it shares with others: its report
// stays, and its age shows, while the others are as fresh as the file.
func TestServiceMissingFromTheSource(t *testing.T) {
	w := newWinter(t, euregio)
	trentino := []string{"IT-32-TN-01"}
	fresh := func(when, region string, success time.Time, stale bool) {
		t.Helper()
		service := "AT-07"
		if region == trentino[0] {
			service = "IT-32-TN"
		}
		d, s := w.report(region), w.service(service)
		if d.LastSuccess == nil || !d.LastSuccess.Equal(success) || d.Stale != stale {
			t.Errorf("%s: report for %s: %v, stale %v; want %v, %v", when, region, d.LastSuccess, d.Stale, success, stale)
		}
		if s.LastSuccess == nil || !s.LastSuccess.Equal(success) || s.Stale != stale {
			t.Errorf("%s: service %s: %v, stale %v; want %v, %v", when, service, s.LastSuccess, s.Stale, success, stale)
		}
	}
	w.publish("de", "1", report("a", evening, tyrol, nil), report("b", evening, trentino, high))
	w.run()
	w.now = w.now.Add(15 * time.Minute)
	w.run() // unchanged, which confirms both
	both := w.now
	fresh("both", tyrol[0], both, false)
	fresh("both", trentino[0], both, false)

	// The next file has only one of them.
	w.now = both.Add(15 * time.Minute)
	w.publish("de", "2", report("a", evening, tyrol, high))
	w.run()
	fresh("just missing", tyrol[0], w.now, false)
	fresh("just missing", trentino[0], both, false)
	if level(w.report(tyrol[0])) != 4 || level(w.report(trentino[0])) != 4 {
		t.Error("the update of one or the report of the other is gone")
	}
	// It stays missing, both in an unchanged file and in a new one.
	w.now = both.Add(91 * time.Minute)
	w.run()
	fresh("unchanged file", tyrol[0], w.now, false)
	fresh("unchanged file", trentino[0], both, true)
	w.now = both.Add(2 * time.Hour)
	w.publish("de", "3", report("a", evening, tyrol, nil))
	w.run()
	fresh("new file", tyrol[0], w.now, false)
	fresh("new file", trentino[0], both, true)

	// Then the source fails as a whole: each keeps its own time.
	loaded := w.now
	w.before = func(rw http.ResponseWriter, _ *http.Request) bool { rw.WriteHeader(http.StatusBadGateway); return true }
	w.now = loaded.Add(91 * time.Minute)
	if err := w.attempt(); err == nil {
		t.Error("a source that fails is a success")
	}
	w.before = nil
	fresh("source fails", tyrol[0], loaded, true)
	fresh("source fails", trentino[0], both, true)

	// It is back, and then only has its next issue, which has not begun.
	w.now = both.Add(4 * time.Hour)
	w.publish("de", "4", report("a", evening, tyrol, nil), report("b", evening, trentino, high))
	w.run()
	fresh("back", trentino[0], w.now, false)
	until := evening.AddDate(0, 0, 1)
	w.now = until.Add(-30 * time.Minute)
	w.publish("de", "5", report("a", evening, tyrol, nil), report("c", until, trentino, nil))
	w.run()
	fresh("next issue", trentino[0], w.now, false)
	if d := w.report(trentino[0]); level(d) != 4 || !d.Until.Equal(until) {
		t.Errorf("the next issue applies early: %+v", d)
	}

	// Missing again; once its report is over there is nothing to confirm.
	w.now = until.Add(-20 * time.Minute)
	w.publish("de", "6", report("a", evening, tyrol, nil))
	w.run()
	fresh("last day", trentino[0], until.Add(-30*time.Minute), false)
	w.now = until.Add(2 * time.Hour)
	w.run()
	fresh("over, unchanged file", trentino[0], w.now, false)
	w.now = until.Add(3 * time.Hour)
	w.publish("de", "7", report("d", until, tyrol, nil))
	if w.run(); !w.service("IT-32-TN").Until.Equal(until) {
		t.Error("the end of the last report is gone")
	}
	fresh("over", trentino[0], w.now, false)
}

func TestTranslations(t *testing.T) {
	w := newWinter(t, bavaria)
	region := []string{"DE-BY-30"}
	english := map[string]any{"avalancheActivity": map[string]any{"highlights": "Invented wind slab."}}
	w.publish("de", "1", report("a", evening, region, nil))
	w.run()
	if d := w.report("DE-BY-30"); len(d.Titles) != 1 {
		t.Errorf("without a translation: %v", d.Titles)
	}
	// It comes later, but first for another report.
	w.publish("en", "e1", report("z", evening, region, english))
	if w.run(); len(w.report("DE-BY-30").Titles) != 1 {
		t.Error("the text of another report")
	}
	// The server announces it and then fails: the level does not wait for it.
	w.publish("de", "2", report("a", evening, region, high))
	w.publish("en", "e2", report("a", evening, region, english))
	w.before = func(rw http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/en" {
			rw.WriteHeader(http.StatusBadGateway)
			return true
		}
		return false
	}
	if w.run(); level(w.report("DE-BY-30")) != 4 || len(w.report("DE-BY-30").Titles) != 1 {
		t.Error("the level waits for a translation")
	}
	w.before = nil
	if w.run(); w.report("DE-BY-30").Titles["en"] != "Invented wind slab." {
		t.Error("the translation is never loaded again")
	}

	// The report changes between the question and the answer.
	w.publish("de", "3", report("a", evening, region, nil))
	w.before = func(rw http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/de" {
			w.marks["de"] = "4"
		}
		return false
	}
	if err := w.attempt(); err == nil {
		t.Error("a change while reading goes unnoticed")
	}
	// Without marks the content decides.
	w.before, w.marks = nil, map[string]string{}
	if w.run(); level(w.report("DE-BY-30")) != 2 {
		t.Error("not loaded without a mark")
	}
	w.publish("de", "", report("a", evening, region, high))
	if w.run(); level(w.report("DE-BY-30")) != 4 {
		t.Error("a change without a mark goes unnoticed")
	}
}

func TestGapsOfReports(t *testing.T) {
	w := newWinter(t, bavaria)
	w.publish("de", "1", report("a", evening, []string{"DE-BY-30", "DE-BY-98", "DE-BY-99"}, nil),
		report("b", evening, []string{"DE-BY-20"}, map[string]any{"dangerRatings": []any{rating("odd", nil)}}))
	for range 2 { // loaded, then unchanged
		w.run()
		if w.said["regions"] != 2 || w.said["reports"] != 1 || w.said["detail"] != "DE-BY/b; DE-BY-98; DE-BY-99" {
			t.Errorf("message: %v", w.said)
		}
	}
	if s := w.service("DE-BY"); s.UnknownRegions != 2 {
		t.Errorf("status: %+v", s)
	}
	if d := w.report("DE-BY-30"); d.UnknownRegions != nil {
		t.Errorf("a report names regions elsewhere: %v", d.UnknownRegions)
	}
	w.now = w.now.AddDate(0, 0, 1)
	if w.run(); w.said != nil || w.service("DE-BY").UnknownRegions != 0 {
		t.Errorf("a report that is over has gaps: %v", w.said)
	}
}

func TestAvalancheTiles(t *testing.T) {
	w := newWinter(t, switzerland)
	r := w.reader()
	w.publish("de", "1", report("a", evening, []string{"CH-1114"}, high), report("b", evening, []string{"CH-1111"}, map[string]any{"dangerRatings": []any{rating("odd", nil)}}))
	w.run()
	data, state, err := r.AvalancheTile(w.visitor(), 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	layers := layersOf(t, data)
	// The smallest regions are no area at this size, but keep their number.
	if len(layers["regions"]) < 140 || len(layers["numbers"]) != 149 || len(data) > 100_000 {
		t.Errorf("the whole world: %d regions, %d numbers, %d bytes", len(layers["regions"]), len(layers["numbers"]), len(data))
	}
	gaps := 0
	for _, f := range layers["regions"] {
		p := f.Properties
		if p["gap"] == true {
			gaps++
		}
		switch p["region"] {
		case "CH-1114":
			if p["level"] != float64(4) || p["gap"] != false || p["from"] != float64(evening.Unix()) || p["until"] != float64(evening.AddDate(0, 0, 1).Unix()) {
				t.Errorf("report: %v", p)
			}
		case "CH-1111":
			if _, ok := p["level"]; ok || p["gap"] != true {
				t.Errorf("unreadable level: %v", p)
			}
		}
	}
	if gaps != 1 {
		t.Errorf("%d gaps, want only the unreadable level", gaps)
	}
	for z, tile := range map[uint32][2]uint32{4: {8, 5}, 5: {16, 11}, 6: {33, 22}, 8: {133, 90}} {
		if data, _, err := r.AvalancheTile(w.visitor(), z, tile[0], tile[1]); err != nil || len(data) == 0 || len(data) > 100_000 {
			t.Errorf("tile of zoom %d: %d bytes, %v", z, len(data), err)
		}
	}
	st, err := r.AvalancheStatus(w.visitor(), w.now)
	if err != nil || st.TileState != state || st.Services[0].Feedback == "" || len(st.Sources[0].Credits) != 1 || st.Sources[0].Credits[0].Author.Name != w.source.Name {
		t.Errorf("status: %+v %v", st, err)
	}

	// Closures and reports do not see each other.
	closures := Reader{DB: w.pool, Sources: []Source{DigitizeThePlanet(nil, "")}}
	if data, other, err := closures.Tile(w.visitor(), 0, 0, 0); err != nil || len(data) != 0 || other == state {
		t.Errorf("reports among the closures: %d bytes, %v", len(data), err)
	}
	if _, err := closures.Detail(w.visitor(), 1, w.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("a report as a closure: %v", err)
	}

	// The license is struck off: gone at once, and from the next load on.
	r.Sources[0].Licenses = nil
	if data, _, err := r.AvalancheTile(w.visitor(), 0, 0, 0); err != nil || len(data) != 0 {
		t.Errorf("shown without a license: %d bytes, %v", len(data), err)
	}
	if _, err := r.RegionReport(w.visitor(), "CH-1114", w.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("a report without a license: %v", err)
	}
	if _, err := w.reader().RegionReport(w.visitor(), "CH-0000", w.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown region: %v", err)
	}
}
