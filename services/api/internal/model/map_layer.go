package model

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
)

// MapLayer represents a row in the map_layers table.
type MapLayer struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
	MapLayerFields
	IsSystem           bool    `json:"is_system"` // shipped with Skadia: protected fields, cannot be deleted
	RequiresCapability *string `json:"requires_capability,omitempty"`
	// TileVersion changes when a layer that is loaded through the Skadia server
	// gets other tiles. It is set for the response only.
	TileVersion string    `json:"tile_version,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ImmutableChanges returns the fields that differ from before although they
// must not change on a system layer.
func (m *MapLayer) ImmutableChanges(before *MapLayer) []string {
	changed := m.changedSince(before.MapLayerFields)
	if !reflect.DeepEqual(m.RequiresCapability, before.RequiresCapability) {
		changed = append(changed, "requires_capability")
	}
	return slices.DeleteFunc(changed, func(field string) bool {
		return !slices.Contains(systemLayerImmutableFields, field)
	})
}

// SystemLayerVisibility represents a row in system_layer_visibility.
type SystemLayerVisibility struct {
	LayerKey                  string    `json:"layer_key"`
	Enabled                   bool      `json:"enabled"`
	DefaultEnabledForNewUsers bool      `json:"default_enabled_for_new_users"`
	DefaultOpacity            *int16    `json:"default_opacity,omitempty"`
	LabelOverride             *string   `json:"label_override,omitempty"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

// UserMapLayer represents a row in user_map_layers.
// UserID is a UUID string matching users.id and middleware.GetUserID return type.
//
// After migration 000338, url_template is nullable (used by raster_tiles source kind only)
// and the row also carries role, source_kind, and style_url — matching the system map_layers
// table so that user layers can be treated uniformly in the frontend.
type UserMapLayer struct {
	ID     int64  `json:"id"`
	UserID string `json:"-"` // UUID; never expose in JSON
	MapLayerFields
	// TileVersion is the one of MapLayer.
	TileVersion string    `json:"tile_version,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// systemLayerImmutableFields may not be changed when is_system=true, enforced in
// database.UpdateMapLayer. An update never writes key and is_system.
var systemLayerImmutableFields = append([]string{
	"source_kind", "url_template", "style_url", "requires_capability", "tile_size", "proxy_through_backend", "auth_header", "time_mode",
}, mapLayerBoundsFields...)

// HasTile reports whether the tile exists and lies within the zoom range and
// the area of the layer. A tile that only touches the area counts, because the
// web interface may round to it.
func (f *MapLayerFields) HasTile(tile TileCoordinate) bool {
	lowest, highest := 0, mapLayerMaxZoom
	if f.URLTemplate != nil && strings.Contains(tileAddressingPart(*f.URLTemplate), "{quadkey}") {
		lowest = 1 // zoom 0 has no quadkey
	}
	if f.MinZoom != nil {
		lowest = max(lowest, int(*f.MinZoom))
	}
	if f.MaxZoom != nil {
		highest = int(*f.MaxZoom)
	}
	if tile.Z < lowest || tile.Z > highest {
		return false
	}
	tiles := 1 << tile.Z
	if tile.X < 0 || tile.X >= tiles || tile.Y < 0 || tile.Y >= tiles {
		return false
	}
	if f.BoundsWest == nil || f.BoundsSouth == nil || f.BoundsEast == nil || f.BoundsNorth == nil {
		return true
	}
	column := func(longitude float64) float64 { return (longitude + 180) / 360 * float64(tiles) }
	row := func(latitude float64) float64 {
		return (1 - math.Asinh(math.Tan(latitude*math.Pi/180))/math.Pi) / 2 * float64(tiles)
	}
	const rounding = 1e-6
	return float64(tile.X+1) >= column(*f.BoundsWest)-rounding && float64(tile.X) <= column(*f.BoundsEast)+rounding &&
		float64(tile.Y+1) >= row(*f.BoundsNorth)-rounding && float64(tile.Y) <= row(*f.BoundsSouth)+rounding
}
