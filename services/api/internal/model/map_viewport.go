package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MapViewportMaxBytes = 4096

var ErrInvalidMapViewport = errors.New("invalid map viewport")

// MapViewport is the user's selected view, not a transient offline fallback.
type MapViewport struct {
	Center    [2]float64 `json:"center"`
	Zoom      float64    `json:"zoom"`
	ViewMode  string     `json:"viewMode"`
	BaseStyle string     `json:"baseStyle"`
}

// ParseMapViewport accepts a complete preference or null, never a partial update.
// HTTP and personal-data restore use the same validation and normalization.
func ParseMapViewport(raw []byte) (*MapViewport, error) {
	if len(raw) == 0 || len(raw) > MapViewportMaxBytes {
		return nil, ErrInvalidMapViewport
	}
	var body *struct {
		Center    []*float64 `json:"center"`
		Zoom      *float64   `json:"zoom"`
		ViewMode  *string    `json:"viewMode"`
		BaseStyle *string    `json:"baseStyle"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return nil, ErrInvalidMapViewport
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, ErrInvalidMapViewport
	}
	if body == nil {
		return nil, nil
	}
	if len(body.Center) != 2 || body.Center[0] == nil || body.Center[1] == nil || body.Zoom == nil || body.ViewMode == nil || body.BaseStyle == nil {
		return nil, ErrInvalidMapViewport
	}
	value, err := NormalizeMapViewport(MapViewport{Center: [2]float64{*body.Center[0], *body.Center[1]}, Zoom: *body.Zoom, ViewMode: *body.ViewMode, BaseStyle: *body.BaseStyle})
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func NormalizeMapViewport(v MapViewport) (MapViewport, error) {
	for _, n := range []float64{v.Center[0], v.Center[1], v.Zoom} {
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return MapViewport{}, ErrInvalidMapViewport
		}
	}
	if v.Center[1] < -90 || v.Center[1] > 90 || v.Zoom < 0 || v.Zoom > 24 {
		return MapViewport{}, ErrInvalidMapViewport
	}
	switch v.ViewMode {
	case "off", "tracks", "heatmap", "terra_incognita":
	default:
		return MapViewport{}, ErrInvalidMapViewport
	}
	// Layer keys are existing free-text identifiers, not URLs or account IDs.
	if len(v.BaseStyle) > 256 || strings.TrimSpace(v.BaseStyle) == "" || !utf8.ValidString(v.BaseStyle) || strings.ContainsFunc(v.BaseStyle, unicode.IsControl) {
		return MapViewport{}, ErrInvalidMapViewport
	}
	// Reduce before adding the offset to avoid overflow for finite wrapped values.
	lng := math.Mod(v.Center[0], 360)
	if lng >= 180 {
		lng -= 360
	}
	if lng < -180 {
		lng += 360
	}
	v.Center[0] = lng
	return v, nil
}
