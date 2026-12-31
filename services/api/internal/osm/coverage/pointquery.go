package coverage

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// MaxQueryLayers is the number of different layers one point query may name.
const MaxQueryLayers = 8

// UnknownValue is the value of a layer that could not be read at the point.
const UnknownValue = -1

// QueryLayers are the layers a point query accepts.
var QueryLayers = []string{
	LayerForest, LayerLanduse, LayerWater, LayerProtected, LayerUrbanization, LayerRiverProximity,
	LayerNoise, LayerTraffic, "populate", "industrial", "mw_density", "hw_density",
}

// OverviewLayers are the QueryLayers an overview of an area reports.
var OverviewLayers = []string{
	LayerForest, LayerWater, LayerRiverProximity, LayerProtected, LayerNoise, LayerTraffic, LayerUrbanization,
}

// PointReader reads one layer value at a point.
type PointReader interface {
	SamplePointByLayer(ctx context.Context, layer string, lat, lon float64) (uint8, error)
}

// ParseQueryLayers reads a comma-separated layer list. Repeated names count
// once.
func ParseQueryLayers(raw string) ([]string, error) {
	layers := make([]string, 0, MaxQueryLayers)
	for part := range strings.SplitSeq(raw, ",") {
		layer := strings.TrimSpace(part)
		if layer == "" || slices.Contains(layers, layer) {
			continue
		}
		if !slices.Contains(QueryLayers, layer) {
			return nil, fmt.Errorf("invalid coverage layer %q", layer)
		}
		layers = append(layers, layer)
	}
	if len(layers) == 0 {
		return nil, fmt.Errorf("at least one coverage layer is required")
	}
	if len(layers) > MaxQueryLayers {
		return nil, fmt.Errorf("too many coverage layers (max %d)", MaxQueryLayers)
	}
	return layers, nil
}

// QueryPoint reads the raw codes of the layers at a point, UnknownValue for a
// layer that cannot be read. Once ctx is done it reads no further layer.
func QueryPoint(ctx context.Context, r PointReader, layers []string, lat, lon float64) map[string]int {
	values := make(map[string]int, len(layers))
	for _, layer := range layers {
		values[layer] = UnknownValue
		if ctx.Err() != nil {
			continue
		}
		if v, err := r.SamplePointByLayer(ctx, layer, lat, lon); err == nil {
			values[layer] = int(v)
		}
	}
	return values
}
