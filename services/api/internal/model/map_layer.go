package model

import (
	"reflect"
	"slices"
	"time"
)

// MapLayer represents a row in the map_layers table.
type MapLayer struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
	MapLayerFields
	IsSystem            bool      `json:"is_system"` // shipped with Skadia: protected fields, cannot be deleted
	ProxyThroughBackend bool      `json:"proxy_through_backend"`
	RequiresCapability  *string   `json:"requires_capability,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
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
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// systemLayerImmutableFields may not be changed when is_system=true, enforced in
// database.UpdateMapLayer. An update never writes key and is_system.
var systemLayerImmutableFields = append([]string{
	"source_kind", "url_template", "style_url", "requires_capability", "tile_size",
}, mapLayerBoundsFields...)
