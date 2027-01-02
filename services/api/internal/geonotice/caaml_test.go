package geonotice

import (
	"crypto/tls"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/httpfetch"
)

// reportServer stands in for the service of a source of avalanche reports.
// Its reports are invented and only follow the form of the real ones.
type reportServer struct {
	*httptest.Server
	files map[string][]map[string]any // by language; a missing one is not found
	marks map[string]string           // ETag by language, "" for none
	// before runs ahead of each answer and may answer instead.
	before   func(w http.ResponseWriter, r *http.Request) bool
	requests []string
}

const (
	euregio     = "avalanche_euregio"
	carinthia   = "avalanche_carinthia"
	bavaria     = "avalanche_bavaria"
	switzerland = "avalanche_switzerland"
)

func newReportServer(t *testing.T, key string) (*reportServer, Source) {
	t.Helper()
	s := &reportServer{files: map[string][]map[string]any{}, marks: map[string]string{}}
	s.Server = httptest.NewTLSServer(s)
	t.Cleanup(s.Close)
	client := httpfetch.New(httpfetch.Options{
		AllowedHosts: []string{httpfetch.HostOf(s.URL)},
		TLSConfig:    &tls.Config{RootCAs: s.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs},
	})
	terms := termsOf(key)
	files := map[string]string{}
	for language := range terms.Files {
		files[language] = s.URL + "/" + language
	}
	terms.Files = files
	return s, avalancheReports(terms, client)
}

func (s *reportServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	if r.Header.Get("User-Agent") != "Skadia" || r.Header.Get("Accept-Encoding") != "gzip" {
		http.Error(w, "unexpected headers", http.StatusBadRequest)
		return
	}
	if s.before != nil && s.before(w, r) {
		return
	}
	language := strings.TrimPrefix(r.URL.Path, "/")
	reports, ok := s.files[language]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if mark := s.marks[language]; mark != "" {
		w.Header().Set("ETag", mark)
	}
	answer(w, map[string]any{"bulletins": append([]map[string]any{}, reports...)})
}

// publish replaces the file of a language and gives it a new mark.
func (s *reportServer) publish(language, mark string, reports ...map[string]any) {
	s.files[language], s.marks[language] = reports, mark
}

// evening is 17:00 in the Alps, when a report ends and the next one starts.
var evening = time.Date(2027, 1, 10, 16, 0, 0, 0, time.UTC)

func rating(value string, with map[string]any) map[string]any {
	r := map[string]any{"mainValue": value, "validTimePeriod": "all_day"}
	maps.Copy(r, with)
	return r
}

func above(m string) map[string]any { return map[string]any{"lowerBound": m} }
func below(m string) map[string]any { return map[string]any{"upperBound": m} }

// report is an avalanche report of level 2 that applies for a day from start.
func report(id string, start time.Time, regions []string, with map[string]any) map[string]any {
	list := []map[string]any{}
	for _, r := range regions {
		list = append(list, map[string]any{"regionID": r, "name": "ignored"})
	}
	b := map[string]any{
		"bulletinID": id, "lang": "de", "publicationTime": start.Add(-time.Hour).Format(time.RFC3339),
		"validTime": map[string]any{"startTime": start.Format(time.RFC3339), "endTime": start.AddDate(0, 0, 1).Format(time.RFC3339)},
		"regions":   list, "dangerRatings": []any{rating("moderate", nil)},
		"avalancheActivity": map[string]any{"highlights": "Erfundener Triebschnee.", "comment": "Erster Satz. <br/> Zweiter &amp; letzter Satz."},
	}
	maps.Copy(b, with)
	return b
}

// read returns the notices that a source makes of reports, by identifier.
func read(t *testing.T, key string, reports ...map[string]any) (map[string]*Notice, error) {
	t.Helper()
	raw, err := json.Marshal(reports)
	if err != nil {
		t.Fatal(err)
	}
	var list []bulletin
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	f := &reportFeed{terms: termsOf(key)}
	entries, err := f.entries(list, nil)
	notices := map[string]*Notice{}
	for _, e := range entries {
		if !f.terms.allows(e) || e.Notice.Report == nil {
			t.Errorf("%s may not be shown: %+v", e.ID, e)
		}
		notices[e.ID] = e.Notice
	}
	return notices, err
}

func TestDangerLevels(t *testing.T) {
	ch := func(step string) map[string]any {
		return map[string]any{"customData": map[string]any{"CH": map[string]any{"subdivision": step}}}
	}
	for _, c := range []struct {
		name    string
		ratings []any
		level   int
		reason  NoLevel
		first   Rating
	}{
		{"one", []any{rating("considerable", nil)}, 3, "", Rating{Level: 3, Time: "all_day"}},
		{"two altitudes", []any{rating("moderate", map[string]any{"elevation": below("2400")}), rating("high", map[string]any{"elevation": above("2400")})},
			4, "", Rating{Level: 2, Below: "2400", Time: "all_day"}},
		{"the treeline", []any{rating("low", map[string]any{"elevation": above("treeline")})}, 1, "", Rating{Level: 1, Above: "treeline", Time: "all_day"}},
		{"rises during the day", []any{rating("low", map[string]any{"validTimePeriod": "earlier"}), rating("considerable", map[string]any{"validTimePeriod": "later", "elevation": above("1800")})},
			3, "", Rating{Level: 1, Time: "earlier"}},
		{"a step within the level", []any{rating("considerable", ch("plus"))}, 3, "", Rating{Level: 3, Step: "+", Time: "all_day"}},
		{"an unknown step, altitude and time", []any{rating("very_high", map[string]any{"elevation": above("high up"), "validTimePeriod": "noon", "customData": nil})},
			5, "", Rating{Level: 5, Unclear: true}},
		{"an unreadable altitude", []any{rating("low", map[string]any{"elevation": below("1800m")}), rating("considerable", map[string]any{"elevation": above("1800m")})},
			3, "", Rating{Level: 1, Time: "all_day", Unclear: true}},
		{"from the ground up", []any{rating("low", map[string]any{"elevation": above("0")})}, 1, "", Rating{Level: 1, Time: "all_day"}},
		{"an altitude as a number", []any{rating("low", map[string]any{"elevation": map[string]any{"upperBound": 1800, "lowerBound": nil}})}, 1, "", Rating{Level: 1, Below: "1800", Time: "all_day"}},
		{"no snow", []any{rating("no_snow", nil)}, 0, NoSnow, Rating{NoLevel: NoSnow, Time: "all_day"}},
		{"no rating below", []any{rating("no_rating", nil), rating("no_snow", nil)}, 0, NotRated, Rating{NoLevel: NotRated, Time: "all_day"}},
		{"no snow below", []any{rating("no_snow", map[string]any{"elevation": below("1500")}), rating("low", nil)}, 1, "", Rating{NoLevel: NoSnow, Below: "1500", Time: "all_day"}},
		// What cannot be read may be the highest level.
		{"one of two unreadable", []any{rating("extreme", nil), rating("moderate", nil)}, 0, Unreadable, Rating{NoLevel: Unreadable, Time: "all_day"}},
	} {
		// A second report keeps the share of unreadable ones at a half.
		notices, err := read(t, bavaria, report("a", evening, []string{"DE-BY-30"}, map[string]any{"dangerRatings": c.ratings}), report("b", evening, []string{"DE-BY-20"}, nil))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		r := notices["DE-BY/a"].Report
		if r.level() != c.level || r.NoLevel != c.reason || r.Ratings[0] != c.first {
			t.Errorf("%s: level %d, %q, %+v", c.name, r.level(), r.NoLevel, r.Ratings)
		}
	}
	notices, err := read(t, bavaria, report("a", evening, []string{"DE-BY-30"}, map[string]any{"dangerRatings": nil}), report("b", evening, []string{"DE-BY-20"}, nil))
	if err != nil || notices["DE-BY/a"].Report.NoLevel != Unreadable {
		t.Errorf("without any rating: %v", err)
	}
}

func TestProblemsAndTexts(t *testing.T) {
	problem := func(kind, comment string) map[string]any {
		return map[string]any{"problemType": kind, "aspects": []string{"W", "N", "n/a", "NE"}, "elevation": above("2000"), "comment": comment}
	}
	notices, err := read(t, switzerland, report("a", evening, []string{"CH-1114"}, map[string]any{
		"avalancheActivity": nil,
		"avalancheProblems": []any{problem("wind_slab", "Gemeinsamer Text. <br/> Ende."), problem("new_snow", "Gemeinsamer Text. <br/> Ende."), problem("flying_snow", "<p>Eigener <b>Text</b> unter < 5 m.</p><p>Ende</p>")},
	}))
	if err != nil {
		t.Fatal(err)
	}
	n := notices["CH/a"]
	if len(n.Names) != 0 || n.Descriptions["de"] != "Gemeinsamer Text.\nEnde.\n\nEigener Text unter < 5 m.\nEnde" {
		t.Errorf("texts of the problems: %q %q", n.Names, n.Descriptions)
	}
	p := n.Report.Problems
	if len(p) != 3 || p[0].Type != "wind_slab" || !slices.Equal(p[0].Aspects, []string{"N", "NE", "W"}) || p[0].Band != (Band{Above: "2000", Time: "all_day"}) || p[2].Type != "other" {
		t.Errorf("problems: %+v", p)
	}

	notices, err = read(t, bavaria, report("a", evening, []string{"DE-BY-30"}, map[string]any{"highlights": "Spontane Lawinen sind zu erwarten."}))
	if err != nil {
		t.Fatal(err)
	}
	n = notices["DE-BY/a"]
	if n.Names["de"] != "Erfundener Triebschnee." || n.Descriptions["de"] != "Spontane Lawinen sind zu erwarten.\n\nErster Satz.\nZweiter & letzter Satz." {
		t.Errorf("texts: %q %q", n.Names, n.Descriptions)
	}
	if !n.Report.Published.Equal(evening.Add(-time.Hour)) || !n.From.Equal(evening) || !n.Until.Equal(evening.AddDate(0, 0, 1)) || n.URL != "https://lawinenwarndienst.bayern.de/" {
		t.Errorf("times and address: %+v", n)
	}
}

func regionIDs(n *Notice) []string {
	var ids []string
	if n != nil {
		for _, a := range n.Areas {
			ids = append(ids, a.Region)
		}
	}
	return ids
}

func TestReportsBelongToTheirServices(t *testing.T) {
	// One report for three services, and a region that another source has.
	shared := report("a", evening, []string{"AT-07-19", "IT-32-BZ-01-01", "IT-32-TN-01", "AT-02-03-02", "AT-07-20"}, nil)
	notices, err := read(t, euregio, shared)
	if err != nil {
		t.Fatal(err)
	}
	if got := regionIDs(notices["AT-07/a"]); !slices.Equal(got, []string{"AT-07-19", "AT-07-20"}) {
		t.Errorf("Tyrol: %v", got)
	}
	if len(regionIDs(notices["IT-32-BZ/a"])) != 1 || len(regionIDs(notices["IT-32-TN/a"])) != 1 || len(notices) != 6 {
		t.Errorf("notices: %d", len(notices))
	}
	if rest := notices["IT-32-TN/rest"]; len(rest.Areas) != 20 || rest.Report.NoLevel != NoReport || rest.Report.level() != 0 || !rest.Until.Equal(evening.AddDate(0, 0, 1)) || rest.Areas[0].Names["it"] == "" {
		t.Errorf("regions without a report: %+v", rest.Report)
	}
	if notices, err = read(t, carinthia, shared); err != nil || len(notices) != 2 || !slices.Equal(regionIDs(notices["AT-02/a"]), []string{"AT-02-03-02"}) {
		t.Errorf("Carinthia: %v %v", notices, err)
	}
	// What belongs to others is not even checked.
	broken := report("b", evening, []string{"AT-02-03-02"}, map[string]any{"validTime": nil, "dangerRatings": nil})
	if notices, err = read(t, euregio, broken); err != nil || len(notices) != 0 {
		t.Errorf("a report for others: %v %v", notices, err)
	}

	// Named twice in one report is no contradiction.
	notices, err = read(t, bavaria, report("a", evening, []string{"DE-BY-30", "DE-BY-30"}, nil))
	if err != nil || !slices.Equal(regionIDs(notices["DE-BY/a"]), []string{"DE-BY-30"}) {
		t.Errorf("a region twice in a report: %v %v", notices, err)
	}

	// A region without an outline is counted, and the ones without a report
	// may have got a new outline.
	notices, err = read(t, bavaria, report("a", evening, []string{"DE-BY-30", "DE-BY-99"}, nil))
	if err != nil || !slices.Equal(notices["DE-BY/a"].Report.UnknownRegions, []string{"DE-BY-99"}) || notices["DE-BY/rest"].Report.NoLevel != OldRegions {
		t.Errorf("unknown region: %+v %v", notices["DE-BY/rest"], err)
	}
}

func TestUnusableReports(t *testing.T) {
	one := []string{"DE-BY-30"}
	valid := func(from, until string) map[string]any {
		return map[string]any{"validTime": map[string]any{"startTime": from, "endTime": until}}
	}
	for name, reports := range map[string][]map[string]any{
		"no regions":               {report("a", evening, nil, nil)},
		"a region in two reports":  {report("a", evening, one, nil), report("b", evening, one, nil)},
		"no validity":              {report("a", evening, one, map[string]any{"validTime": nil})},
		"ends before it starts":    {report("a", evening, one, valid("2027-01-10T16:00:00Z", "2027-01-10T15:00:00Z"))},
		"applies for a year":       {report("a", evening, one, valid("2027-01-10T16:00:00Z", "2028-01-11T16:00:00Z"))},
		"most levels are unusable": {report("a", evening, one, map[string]any{"dangerRatings": []any{rating("four", nil)}})},
	} {
		if _, err := read(t, bavaria, reports...); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRegions(t *testing.T) {
	services := AvalancheServices()
	if !slices.Equal(services, []string{"AT-07", "IT-32-BZ", "IT-32-TN", "AT-02", "DE-BY", "CH"}) {
		t.Fatalf("services: %v", services)
	}
	for _, service := range services {
		regions := regionsOf(service)
		if len(regions) < 10 {
			t.Errorf("%s has %d regions", service, len(regions))
		}
		for _, r := range regions {
			if _, ok := symbolPoint(r.Geometry.Coordinates); !ok || !strings.HasPrefix(r.ID, service+"-") || len(r.Names) != 5 {
				t.Errorf("region %s is incomplete", r.ID)
			}
		}
	}
	r := Region{Start: "2026-11-01", End: "2027-11-01"}
	for day, want := range map[string]bool{"2026-10-31": false, "2026-11-01": true, "2027-10-31": true, "2027-11-01": false} {
		if r.appliesOn(day) != want {
			t.Errorf("on %s: want %v", day, want)
		}
	}
}

// A report uses the outlines of the day it is made for, not of the evening
// on which it starts.
func TestOutlinesOfTheDay(t *testing.T) {
	shipped := regionsOf
	t.Cleanup(func() { regionsOf = shipped })
	old, renewed := shipped("DE-BY")[0], shipped("DE-BY")[1]
	renewed.ID, old.Start, old.End, renewed.Start = old.ID, "", "2027-01-11", "2027-01-11"
	regionsOf = func(string) []Region { return []Region{old, renewed} }
	for _, c := range []struct {
		start time.Time
		want  Region
	}{{evening.AddDate(0, 0, -1), old}, {evening, renewed}} {
		notices, err := read(t, bavaria, report("a", c.start, []string{old.ID}, nil))
		if err != nil || len(notices) != 1 {
			t.Fatalf("%d notices: %v", len(notices), err)
		}
		if areas := notices["DE-BY/a"].Areas; len(areas) != 1 || !maps.Equal(areas[0].Names, c.want.Names) {
			t.Errorf("from %s: %+v, want %v", c.start, areas, c.want.Names)
		}
	}
}

func TestMergeIssues(t *testing.T) {
	now := evening.Add(time.Hour)
	day := 24 * time.Hour
	entries := func(publisher string, from time.Time) []Entry {
		return []Entry{{ID: publisher + "/new", Publisher: Party{ID: publisher}, Notice: &Notice{From: from, Until: from.Add(day)}}}
	}
	old := func(until time.Time) storedIssue { return storedIssue{until, []string{"A/old"}} }
	for _, c := range []struct {
		name   string
		loaded []Entry
		stored map[string]storedIssue
		keep   []string
		again  bool
		fails  bool
	}{
		{"first issue", entries("A", evening), nil, []string{"A/new"}, false, false},
		{"first issue is over", entries("A", evening.Add(-day)), nil, []string{"A/new"}, false, false},
		{"follows one that is over", entries("A", evening), map[string]storedIssue{"A": old(evening)}, []string{"A/new"}, false, false},
		{"update in the morning", entries("A", evening), map[string]storedIssue{"A": old(evening.Add(day))}, []string{"A/new"}, false, false},
		{"starts later", entries("A", now.Add(time.Minute)), map[string]storedIssue{"A": old(evening.Add(day))}, []string{"A/old"}, true, false},
		{"starts later, nothing stored", entries("A", now.Add(time.Minute)), nil, nil, true, false},
		{"is over while one applies", entries("A", evening.Add(-day)), map[string]storedIssue{"A": old(evening.Add(day))}, nil, false, true},
		{"older than one that is over", entries("A", evening.Add(-3*day)), map[string]storedIssue{"A": old(evening)}, []string{"A/old"}, false, false},
		{"nothing while one applies", nil, map[string]storedIssue{"A": old(evening.Add(day))}, nil, false, true},
		{"nothing in summer", nil, map[string]storedIssue{"A": old(evening)}, []string{"A/old"}, false, false},
		{"nothing at all", nil, nil, nil, false, false},
		{"only a part has begun", append(entries("A", evening), Entry{ID: "A/next", Publisher: Party{ID: "A"}, Notice: &Notice{From: now.Add(time.Minute), Until: now.Add(day)}}), nil, nil, false, true},
		{"a part has begun later than the rest", append(entries("A", evening), Entry{ID: "A/update", Publisher: Party{ID: "A"}, Notice: &Notice{From: now, Until: now.Add(day)}}), nil, []string{"A/new", "A/update"}, false, false},
		{"a service has ended its season", entries("B", evening), map[string]storedIssue{"A": old(evening)}, []string{"A/old", "B/new"}, false, false},
		{"a service is missing early", entries("B", evening), map[string]storedIssue{"A": old(evening.Add(day))}, []string{"A/old", "B/new"}, false, false},
	} {
		st := stock{store: c.loaded}
		again, err := st.mergeIssues(c.stored, now)
		if (err != nil) != c.fails || err == nil && again != c.again {
			t.Errorf("%s: again %v, %v", c.name, again, err)
		}
		slices.Sort(st.keep)
		if err == nil && !slices.Equal(st.keep, c.keep) {
			t.Errorf("%s: %v stays, want %v", c.name, st.keep, c.keep)
		}
		if early := c.name == "a service is missing early"; early != slices.Equal(st.unconfirmed, []string{"A"}) || !early && len(st.unconfirmed) > 0 {
			t.Errorf("%s: unconfirmed: %v", c.name, st.unconfirmed)
		}
	}
	st := stock{left: leftOut{unlicensed: 1}}
	if again, err := st.mergeIssues(map[string]storedIssue{"A": old(evening.Add(day))}, now); err != nil || again || len(st.keep) != 0 {
		t.Errorf("without a license something stays: %v %v", st.keep, err)
	}
}
