package coverage

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

type pointReaderFunc func(layer string) (uint8, error)

func (f pointReaderFunc) SamplePointByLayer(_ context.Context, layer string, _, _ float64) (uint8, error) {
	return f(layer)
}

func TestParseQueryLayersCountsRepeatedNamesOnce(t *testing.T) {
	layers, err := ParseQueryLayers(" forest, traffic,,forest")
	if err != nil || !slices.Equal(layers, []string{"forest", "traffic"}) {
		t.Fatalf("layers = %v, %v", layers, err)
	}
	if layers, err = ParseQueryLayers(strings.Join(QueryLayers[:MaxQueryLayers], ",") + "," + QueryLayers[0]); err != nil || len(layers) != MaxQueryLayers {
		t.Fatalf("eight different layers = %v, %v", layers, err)
	}
	for _, raw := range []string{"", " , ", "../secret", strings.Join(QueryLayers[:MaxQueryLayers+1], ",")} {
		if _, err := ParseQueryLayers(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
	if len(QueryLayers) != 12 || len(OverviewLayers) != 7 {
		t.Fatalf("%d query and %d overview layers", len(QueryLayers), len(OverviewLayers))
	}
	for _, layer := range OverviewLayers {
		if !slices.Contains(QueryLayers, layer) {
			t.Errorf("overview layer %q cannot be queried", layer)
		}
	}
}

func TestQueryPointMarksUnreadLayers(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	reads := 0
	got := QueryPoint(ctx, pointReaderFunc(func(layer string) (uint8, error) {
		reads++
		switch layer {
		case "forest":
			return 0, nil
		case "noise":
			return 9, errors.New("synthetic")
		}
		cancel()
		return 4, nil
	}), []string{"forest", "noise", "traffic", "water"}, 0, 0)
	want := map[string]int{"forest": 0, "noise": UnknownValue, "traffic": 4, "water": UnknownValue}
	if !maps.Equal(got, want) || reads != 3 {
		t.Fatalf("values = %v after %d reads, want %v after 3", got, reads, want)
	}
}
