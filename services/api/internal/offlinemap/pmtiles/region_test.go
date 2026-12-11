package pmtiles

import (
	"errors"
	"testing"

	"github.com/paulmach/orb"
)

func TestBboxRegion(t *testing.T) {
	result, err := BboxRegion("-1.906033,50.680367,1.097501,52.304934")
	noError(t, err)
	equal(t, -1.906033, result[0][0][0][0])
	equal(t, 52.304934, result[0][0][0][1])
	equal(t, 1.097501, result[0][0][2][0])
	equal(t, 50.680367, result[0][0][2][1])
}

func TestBboxRegionAntimeridianCrossing(t *testing.T) {
	result, err := BboxRegion("170,-10,-170,10")
	noError(t, err)
	equal(t, orb.MultiPolygon{
		{{{170, 10}, {180, 10}, {180, -10}, {170, -10}, {170, 10}}},
		{{{-180, 10}, {-170, 10}, {-170, -10}, {-180, -10}, {-180, 10}}},
	}, result)

	result, err = BboxRegion("179.5,-5,-179.5,5")
	noError(t, err)
	equal(t, orb.MultiPolygon{
		{{{179.5, 5}, {180, 5}, {180, -5}, {179.5, -5}, {179.5, 5}}},
		{{{-180, 5}, {-179.5, 5}, {-179.5, -5}, {-180, -5}, {-180, 5}}},
	}, result)
}

func TestBboxRegionInvalid(t *testing.T) {
	for _, in := range []string{"", "1,2,3", "1,2,3,4,5", "a,b,c,d"} {
		_, err := BboxRegion(in)
		if err == nil {
			t.Fatalf("%q was accepted", in)
		}
	}
}

func TestUnmarshalRegion(t *testing.T) {
	const ring = `[[[0, 0],[0,1],[1,1],[0,0]]]`
	for name, in := range map[string]string{
		"polygon":           `{"type": "Polygon", "coordinates": ` + ring + `}`,
		"multipolygon":      `{"type": "MultiPolygon", "coordinates": [` + ring + `]}`,
		"polygon feature":   `{"type": "Feature", "geometry": {"type": "Polygon", "coordinates": ` + ring + `}}`,
		"multipoly feature": `{"type": "Feature", "geometry": {"type": "MultiPolygon", "coordinates": [` + ring + `]}}`,
	} {
		result, err := UnmarshalRegion([]byte(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		equal(t, 1, len(result))
	}

	result, err := UnmarshalRegion([]byte(`{"type": "FeatureCollection", "features": [
		{"type": "Feature", "geometry": {"type": "MultiPolygon", "coordinates": [[[[0, 0],[0,1],[1,1],[0,0]]]]}},
		{"type": "Feature", "geometry": {"type": "Polygon", "coordinates": [[[1, 1],[1,2],[2,2],[1,1]]]}}]}`))
	noError(t, err)
	equal(t, 2, len(result))
}

func TestUnmarshalRegionInvalid(t *testing.T) {
	_, err := UnmarshalRegion([]byte(`{"type": "FeatureCollection", "features": []}`))
	isError(t, err)
	_, err = UnmarshalRegion([]byte(`{"type": "Point", "coordinates": [1, 2]}`))
	if !errors.Is(err, ErrNoGeometry) {
		t.Fatalf("point: %v", err)
	}
	_, err = UnmarshalRegion([]byte(`not json`))
	isError(t, err)
}
