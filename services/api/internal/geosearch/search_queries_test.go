package geosearch

import (
	"reflect"
	"strings"
	"testing"
)

func TestLocalQueryArgumentsWithLocalityAndReference(t *testing.T) {
	in := queryInput{
		text: "Example", limit: 7,
		area: []byte{1, 2, 3},
		near: &Point{Lat: 1.2, Lng: 3.4}, reference: &Point{Lat: 5.6, Lng: 7.8},
	}
	for _, tc := range []struct {
		name         string
		build        func(queryInput) builtQuery
		wantArgs     []any
		wantDistance string
	}{
		{"street names", buildStreetNameQuery, []any{"Example", 7, []byte{1, 2, 3}, 28, 3.4, 1.2},
			"ST_Distance(w.geom::geography, ST_SetSRID(ST_MakePoint($5::float8, $6::float8), 4326)::geography) AS dist_m"},
		{"similar streets", buildStreetSearchQuery, []any{"Example", 7, []byte{1, 2, 3}, 28, 3.4, 1.2},
			"ST_Distance(w.geom::geography, ST_SetSRID(ST_MakePoint($5::float8, $6::float8), 4326)::geography) AS dist_m"},
		{"place names", buildPlaceNameQuery, []any{"Example", 7, []byte{1, 2, 3}, 3.4, 1.2, 7.8, 5.6},
			"ST_Distance(geom::geography, ST_SetSRID(ST_MakePoint($6::float8, $7::float8), 4326)::geography) AS ref_dist_m"},
		{"similar places", buildPlaceSearchQuery, []any{"Example", 7, []byte{1, 2, 3}, 3.4, 1.2, 7.8, 5.6},
			"ST_Distance(geom::geography, ST_SetSRID(ST_MakePoint($6::float8, $7::float8), 4326)::geography) AS ref_dist_m"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.build(in)
			if !reflect.DeepEqual(got.args, tc.wantArgs) {
				t.Fatalf("arguments = %#v, want %#v", got.args, tc.wantArgs)
			}
			if !strings.Contains(got.sql, tc.wantDistance) {
				t.Fatalf("query does not use the expected distance arguments: %s", got.sql)
			}
		})
	}
}
