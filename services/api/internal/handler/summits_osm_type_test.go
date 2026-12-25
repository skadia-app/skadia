package handler

import (
	"net/url"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestParseSummitOSMType(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", true}, // no parameter: any type (clients that only send the id)
		{"unknown", "unknown", true},
		{"N", "N", true},
		{"W", "W", true},
		{"R", "R", true},
		{"n", "", false},
		{"node", "", false},
		{"X", "", false},
	} {
		got, ok := parseSummitOSMType(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseSummitOSMType(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseSummitActivitiesFilter(t *testing.T) {
	id := new(int64(42))
	for _, tc := range []struct {
		osmID, query string
		want         database.SummitActivitiesFilter
		ok           bool
	}{
		// Older apps send only the id, or the id and its type.
		{"42", "", database.SummitActivitiesFilter{OSMID: id}, true},
		{"42", "osm_type=W", database.SummitActivitiesFilter{OSMID: id, OSMType: "W"}, true},
		{"42", "osm_type=N&category=pass&year=2026", database.SummitActivitiesFilter{OSMID: id, OSMType: "N", Category: "pass", Year: new(2026)}, true},
		{"0", "name=Peak", database.SummitActivitiesFilter{Name: "Peak"}, true},
		{"42", "osm_type=X", database.SummitActivitiesFilter{}, false},
		{"42", "category=hut", database.SummitActivitiesFilter{}, false},
		{"42", "year=soon", database.SummitActivitiesFilter{}, false},
		{"42", "year=0", database.SummitActivitiesFilter{}, false},
	} {
		query, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		got, problem := parseSummitActivitiesFilter(tc.osmID, query)
		if (problem == "") != tc.ok || tc.ok && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s?%s = %+v, %q; want %+v, %v", tc.osmID, tc.query, got, problem, tc.want, tc.ok)
		}
	}
}
