package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// MapLayerFields are the settings that map layers of the instance and map
// layers of a user have in common. NewMapLayerFields checks a new layer,
// MapLayerPatch a change. A field added here needs an entry in mapLayerFields;
// the database, the API and the import take their field names from there. Only
// Secret has none, see MapLayerSecret.
type MapLayerFields struct {
	Role        string  `json:"role"` // "base" | "overlay"
	Name        string  `json:"name"`
	SourceKind  string  `json:"source_kind"` // "raster_tiles" | "vector_style" | "protomaps_offline" | "radar_composite"
	URLTemplate *string `json:"url_template,omitempty"`
	StyleURL    *string `json:"style_url,omitempty"`
	Attribution *string `json:"attribution,omitempty"`
	MinZoom     *int16  `json:"min_zoom,omitempty"`
	MaxZoom     *int16  `json:"max_zoom,omitempty"`
	// The tile size and the area are kept for raster tiles only.
	TileSize int16 `json:"tile_size"` // edge length of a tile image in pixels: 256 or 512
	// The area the layer covers in degrees, outside of which no tiles are
	// loaded: all four or none. An area cannot cross the date line.
	BoundsWest  *float64 `json:"bounds_west,omitempty"`
	BoundsSouth *float64 `json:"bounds_south,omitempty"`
	BoundsEast  *float64 `json:"bounds_east,omitempty"`
	BoundsNorth *float64 `json:"bounds_north,omitempty"`

	// The Skadia server loads the tiles and passes them on. Raster tiles only.
	ProxyThroughBackend bool `json:"proxy_through_backend"`
	// AuthHeader is the name of the header that carries Secret, nil if the
	// address does or the server asks for no key.
	AuthHeader *string `json:"auth_header,omitempty"`

	// TimeMode is "wms" if the address has TIME={time}, so that the web interface
	// can choose the time a map service shows, and "none" otherwise.
	TimeMode string `json:"time_mode"`

	// Category groups the layers in the web interface, one of mapLayerCategories.
	Category string `json:"category"`

	DefaultOpacity int16 `json:"default_opacity"`
	Enabled        bool  `json:"enabled"`
	SortOrder      int32 `json:"sort_order"`
	LabelsPeaks    bool  `json:"labels_peaks"` // base map draws its own summit names; evaluated for role "base" only

	Secret MapLayerSecret `json:"has_secret"`
}

// MapLayerScope tells whose layer is checked: a few rules differ.
type MapLayerScope int

const (
	InstanceMapLayer MapLayerScope = iota
	OwnMapLayer
)

func (s MapLayerScope) String() string {
	if s == OwnMapLayer {
		return "own"
	}
	return "instance"
}

// newMapLayerDefaults are the settings of a new layer that does not name them.
var newMapLayerDefaults = map[MapLayerScope]MapLayerFields{
	InstanceMapLayer: {TileSize: 256, TimeMode: "none", Category: "other"},
	OwnMapLayer:      {Role: "overlay", SourceKind: "raster_tiles", TileSize: 256, TimeMode: "none", Category: "other", Enabled: true},
}

// NewMapLayerFields returns the settings of a new layer from values, a decoded
// JSON object, after all checks. An address error comes last: the settings
// returned with it are complete.
func NewMapLayerFields(scope MapLayerScope, values map[string]any, validator LayerAddressValidator) (MapLayerFields, error) {
	f := newMapLayerDefaults[scope]
	if err := f.apply(values); err != nil {
		return f, err
	}
	if err := f.dropTileSettings(); err != nil {
		return f, err
	}
	if err := f.checkRules(scope, nil); err != nil {
		return f, err
	}
	return f, f.checkAddresses(validator)
}

const (
	mapLayerNameMaxLen        = 200
	mapLayerAttributionMaxLen = 500
	mapLayerMaxZoom           = 24
	mapLayerSortOrderLimit    = 2_000_000_000
	mapLayerMaxLongitude      = 180
	mapLayerMaxLatitude       = 85.0511 // edge of the Web Mercator map
)

// MapLayerFieldError rejects the value of a map layer field. Code is stable:
// the API returns it and the web interface explains some of them. Error repeats
// no part of an address.
type MapLayerFieldError struct {
	Field string
	Code  string
	Err   error
}

func (e *MapLayerFieldError) Error() string { return e.Err.Error() }
func (e *MapLayerFieldError) Unwrap() error { return e.Err }

// mapLayerCategories mirrors a DB CHECK.
var mapLayerCategories = []string{"topographic", "aerial", "relief", "nature", "hazards", "weather", "routes", "other"}

// mapLayerField describes one field of MapLayerFields.
type mapLayerField struct {
	name string // in JSON and in the database
	// code and rule reject a value of the wrong type or one that valid refuses.
	code string
	rule string
	// ref returns a pointer to the field, so setting, comparing and storing it
	// need no code per field.
	ref func(*MapLayerFields) any
	// normalize, if set, runs after the field was set; stored is the layer before.
	normalize func(f, stored *MapLayerFields)
	// valid, if set, checks the field alone.
	valid func(*MapLayerFields, MapLayerScope) bool
}

func (f mapLayerField) invalid() error {
	return &MapLayerFieldError{f.name, f.code, errors.New(f.name + " " + f.rule)}
}

var (
	zoomRule   = fmt.Sprintf("must be an integer between 0 and %d", mapLayerMaxZoom)
	stringRule = "must be a string"

	mapLayerFields = []mapLayerField{
		{
			name: "role", code: "invalid_role", rule: "must be 'base' or 'overlay'",
			ref:   func(f *MapLayerFields) any { return &f.Role },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return f.Role == "base" || f.Role == "overlay" },
		},
		{
			name: "name", code: "invalid_name", rule: stringRule,
			ref:       func(f *MapLayerFields) any { return &f.Name },
			normalize: func(f, _ *MapLayerFields) { f.Name = strings.TrimSpace(f.Name) },
		},
		{
			// radar_composite is installed only by migration. Creation and
			// import check all fields. Updates check only the changed fields.
			name: "source_kind", code: "invalid_source_kind", rule: "is not supported",
			ref: func(f *MapLayerFields) any { return &f.SourceKind },
			valid: func(f *MapLayerFields, scope MapLayerScope) bool {
				return f.SourceKind == "raster_tiles" || f.SourceKind == "vector_style" ||
					f.SourceKind == "protomaps_offline" && scope == InstanceMapLayer
			},
		},
		{
			name: "url_template", code: "invalid_url", rule: stringRule,
			ref:       func(f *MapLayerFields) any { return &f.URLTemplate },
			normalize: func(f, stored *MapLayerFields) { f.URLTemplate = trimmedAddress(f.URLTemplate, stored.URLTemplate) },
		},
		{
			name: "style_url", code: "invalid_style_url", rule: stringRule,
			ref:       func(f *MapLayerFields) any { return &f.StyleURL },
			normalize: func(f, stored *MapLayerFields) { f.StyleURL = trimmedAddress(f.StyleURL, stored.StyleURL) },
		},
		{
			name: "attribution", code: "invalid_attribution", rule: stringRule,
			ref: func(f *MapLayerFields) any { return &f.Attribution },
			normalize: func(f, _ *MapLayerFields) {
				if f.Attribution != nil {
					f.Attribution = optionalText(SanitizeAttribution(*f.Attribution))
				}
			},
		},
		{
			name: "min_zoom", code: "invalid_zoom_range", rule: zoomRule,
			ref:   func(f *MapLayerFields) any { return &f.MinZoom },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return validZoomLimit(f.MinZoom) },
		},
		{
			name: "max_zoom", code: "invalid_zoom_range", rule: zoomRule,
			ref:   func(f *MapLayerFields) any { return &f.MaxZoom },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return validZoomLimit(f.MaxZoom) },
		},
		{
			name: "tile_size", code: "invalid_tile_size", rule: "must be 256 or 512",
			ref:   func(f *MapLayerFields) any { return &f.TileSize },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return f.TileSize == 256 || f.TileSize == 512 },
		},
		boundsField("bounds_west", mapLayerMaxLongitude, func(f *MapLayerFields) **float64 { return &f.BoundsWest }),
		boundsField("bounds_south", mapLayerMaxLatitude, func(f *MapLayerFields) **float64 { return &f.BoundsSouth }),
		boundsField("bounds_east", mapLayerMaxLongitude, func(f *MapLayerFields) **float64 { return &f.BoundsEast }),
		boundsField("bounds_north", mapLayerMaxLatitude, func(f *MapLayerFields) **float64 { return &f.BoundsNorth }),
		{
			name: "proxy_through_backend", code: "invalid_proxy", rule: "must be true or false",
			ref: func(f *MapLayerFields) any { return &f.ProxyThroughBackend },
		},
		{
			name: "auth_header", code: "auth_header_not_allowed",
			rule: fmt.Sprintf("must be the name of a header of at most %d characters that Skadia does not set itself", mapLayerAuthHeaderMaxLen),
			ref:  func(f *MapLayerFields) any { return &f.AuthHeader },
			normalize: func(f, _ *MapLayerFields) {
				if f.AuthHeader != nil {
					f.AuthHeader = optionalText(*f.AuthHeader)
				}
			},
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return validAuthHeader(f.AuthHeader) },
		},
		{
			name: "time_mode", code: "invalid_time_mode", rule: "must be 'none' or 'wms'",
			ref:   func(f *MapLayerFields) any { return &f.TimeMode },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return f.TimeMode == "none" || f.TimeMode == "wms" },
		},
		{
			name: "category", code: "invalid_category", rule: "must be one of " + strings.Join(mapLayerCategories, ", "),
			ref:   func(f *MapLayerFields) any { return &f.Category },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return slices.Contains(mapLayerCategories, f.Category) },
		},
		{
			name: "default_opacity", code: "invalid_opacity", rule: "must be an integer between 0 and 100",
			ref:   func(f *MapLayerFields) any { return &f.DefaultOpacity },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool { return f.DefaultOpacity >= 0 && f.DefaultOpacity <= 100 },
		},
		{
			name: "enabled", code: "invalid_enabled", rule: "must be true or false",
			ref: func(f *MapLayerFields) any { return &f.Enabled },
		},
		{
			name: "sort_order", code: "invalid_sort_order",
			rule: fmt.Sprintf("must be an integer between %d and %d", -mapLayerSortOrderLimit, mapLayerSortOrderLimit),
			ref:  func(f *MapLayerFields) any { return &f.SortOrder },
			valid: func(f *MapLayerFields, _ MapLayerScope) bool {
				return f.SortOrder >= -mapLayerSortOrderLimit && f.SortOrder <= mapLayerSortOrderLimit
			},
		},
		{
			name: "labels_peaks", code: "invalid_labels_peaks", rule: "must be true or false",
			ref: func(f *MapLayerFields) any { return &f.LabelsPeaks },
		},
	}
)

// mapLayerBoundsFields name the area of a layer. They are set together.
var mapLayerBoundsFields = []string{"bounds_west", "bounds_south", "bounds_east", "bounds_north"}

const invalidBoundsCode = "invalid_bounds"

func boundsField(name string, limit float64, ref func(*MapLayerFields) **float64) mapLayerField {
	return mapLayerField{
		name: name, code: invalidBoundsCode, rule: fmt.Sprintf("must be a number between %g and %g", -limit, limit),
		ref: func(f *MapLayerFields) any { return ref(f) },
		valid: func(f *MapLayerFields, _ MapLayerScope) bool {
			value := *ref(f)
			return value == nil || *value >= -limit && *value <= limit
		},
	}
}

func validZoomLimit(zoom *int16) bool { return zoom == nil || *zoom >= 0 && *zoom <= mapLayerMaxZoom }

// MapLayerFieldNames returns the names of all fields of MapLayerFields except
// Secret, in JSON and in the database.
func MapLayerFieldNames() []string {
	names := make([]string, len(mapLayerFields))
	for i, field := range mapLayerFields {
		names[i] = field.name
	}
	return names
}

// CheckMapLayerField checks a decoded JSON value for one field on its own. It is
// for settings that replace this field of a layer.
func CheckMapLayerField(name string, value any) error {
	for _, field := range mapLayerFields {
		if field.name != name {
			continue
		}
		var f MapLayerFields
		if !setJSONValue(field.ref(&f), value) || field.valid != nil && !field.valid(&f, InstanceMapLayer) {
			return field.invalid()
		}
		return nil
	}
	return fmt.Errorf("unknown map layer field %q", name)
}

// IsMapLayerField reports whether the API takes name as a field of
// MapLayerFields.
func IsMapLayerField(name string) bool {
	return name == mapLayerSecretField || slices.Contains(MapLayerFieldNames(), name)
}

// MapLayerColumns returns the database columns of MapLayerFields.
func MapLayerColumns() []string { return append(MapLayerFieldNames(), MapLayerSecretColumns...) }

// Refs returns pointers to all values in the order of MapLayerColumns, to read
// them from a database row or write them to it.
func (f *MapLayerFields) Refs() []any {
	refs := make([]any, len(mapLayerFields), len(mapLayerFields)+len(MapLayerSecretColumns))
	for i, field := range mapLayerFields {
		refs[i] = field.ref(f)
	}
	return append(refs, &f.Secret.Encrypted, &f.Secret.Origins)
}

// WriteTo replaces the values of row that belong to a field by the ones of the
// layer. It adds none.
func (f *MapLayerFields) WriteTo(row map[string]any) {
	for _, field := range mapLayerFields {
		if _, present := row[field.name]; !present {
			continue
		}
		value := reflect.ValueOf(field.ref(f)).Elem()
		switch {
		case value.Kind() != reflect.Pointer:
			row[field.name] = value.Interface()
		case value.IsNil():
			row[field.name] = nil
		default:
			row[field.name] = value.Elem().Interface()
		}
	}
}

// apply sets the fields that occur in values, a decoded JSON object, and leaves
// the others. null clears an optional field and is rejected for the others.
// Texts are stored without surrounding spaces and an empty optional one as
// null; an attribution is sanitized. The sides of the area are accepted only
// together: a single one would be combined with sides the sender may not know.
// Other keys of values are ignored.
func (f *MapLayerFields) apply(values map[string]any) error {
	missing := slices.DeleteFunc(slices.Clone(mapLayerBoundsFields), func(name string) bool {
		_, present := values[name]
		return present
	})
	if len(missing) > 0 && len(missing) < len(mapLayerBoundsFields) {
		return incompleteBounds(missing[0])
	}
	before := *f
	for _, field := range mapLayerFields {
		value, present := values[field.name]
		if !present {
			continue
		}
		if !setJSONValue(field.ref(f), value) {
			return field.invalid()
		}
		if field.normalize != nil {
			field.normalize(f, &before)
		}
	}
	return f.applySecret(values)
}

// dropTileSettings resets the settings that only raster tiles have, so that they
// do not come back when the layer gets another kind of source. Values that no
// layer can have are rejected all the same.
func (f *MapLayerFields) dropTileSettings() error {
	if f.SourceKind == "raster_tiles" {
		return nil
	}
	for _, field := range mapLayerFields {
		if (field.name == "tile_size" || field.name == "time_mode" || slices.Contains(mapLayerBoundsFields, field.name)) && !field.valid(f, InstanceMapLayer) {
			return field.invalid()
		}
	}
	if err := checkMapLayerBounds(f, InstanceMapLayer); err != nil {
		return err
	}
	f.TileSize, f.TimeMode = newMapLayerDefaults[InstanceMapLayer].TileSize, newMapLayerDefaults[InstanceMapLayer].TimeMode
	f.BoundsWest, f.BoundsSouth, f.BoundsEast, f.BoundsNorth = nil, nil, nil, nil
	return nil
}

// setJSONValue sets the variable ref points to from a decoded JSON value and
// reports whether the types match. An optional variable gets a new pointer:
// copies of the layer share the old one.
func setJSONValue(ref, value any) bool {
	target := reflect.ValueOf(ref).Elem()
	if value == nil && target.Kind() != reflect.Pointer {
		return false
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return false
	}
	decoded := reflect.New(target.Type())
	if json.Unmarshal(raw, decoded.Interface()) != nil {
		return false
	}
	target.Set(decoded.Elem())
	return true
}

func optionalText(text string) *string {
	if text = strings.TrimSpace(text); text == "" {
		return nil
	}
	return &text
}

// trimmedAddress returns the address without surrounding spaces, or the stored
// one when it differs from it in nothing else.
func trimmedAddress(address, stored *string) *string {
	if address == nil {
		return nil
	}
	trimmed := optionalText(*address)
	if trimmed != nil && stored != nil && strings.TrimSpace(*stored) == *trimmed {
		return stored
	}
	return trimmed
}

// changedSince returns the names of the fields that differ from before.
func (f MapLayerFields) changedSince(before MapLayerFields) []string {
	changed := []string{}
	for _, field := range mapLayerFields {
		if !reflect.DeepEqual(field.ref(&f), field.ref(&before)) {
			changed = append(changed, field.name)
		}
	}
	if !reflect.DeepEqual(f.Secret, before.Secret) {
		changed = append(changed, mapLayerSecretField)
	}
	return changed
}

// mapLayerRule is a rule about several fields of a layer, or one with an error
// code of its own.
type mapLayerRule struct {
	fields []string
	check  func(*MapLayerFields, MapLayerScope) error
}

var mapLayerRules = []mapLayerRule{
	{[]string{"name"}, checkMapLayerName},
	{[]string{"source_kind", "url_template", "style_url"}, checkAddressKind},
	{[]string{"attribution"}, func(f *MapLayerFields, _ MapLayerScope) error {
		if f.Attribution != nil && utf8.RuneCountInString(*f.Attribution) > mapLayerAttributionMaxLen {
			return &MapLayerFieldError{"attribution", "attribution_too_long",
				fmt.Errorf("attribution must be at most %d characters", mapLayerAttributionMaxLen)}
		}
		return nil
	}},
	{[]string{"min_zoom", "max_zoom"}, func(f *MapLayerFields, _ MapLayerScope) error {
		if f.MinZoom != nil && f.MaxZoom != nil && *f.MinZoom > *f.MaxZoom {
			return &MapLayerFieldError{"min_zoom", "invalid_zoom_range", errors.New("min_zoom must be <= max_zoom")}
		}
		return nil
	}},
	{[]string{"source_kind", "url_template", "min_zoom", "max_zoom"}, func(f *MapLayerFields, _ MapLayerScope) error {
		if f.SourceKind == "raster_tiles" && f.URLTemplate != nil && f.MaxZoom != nil && *f.MaxZoom < 1 &&
			strings.Contains(tileAddressingPart(*f.URLTemplate), "{quadkey}") {
			return &MapLayerFieldError{"max_zoom", "invalid_zoom_range", errors.New("max_zoom must be at least 1 for a quadkey address")}
		}
		return nil
	}},
	{mapLayerBoundsFields, checkMapLayerBounds},
	{[]string{"source_kind", "proxy_through_backend"}, checkProxyKind},
	{[]string{"url_template", "proxy_through_backend"}, checkDirectAddress},
	{[]string{"url_template", "time_mode"}, checkTimeMode},
	{[]string{"role", "proxy_through_backend", "time_mode"}, func(f *MapLayerFields, _ MapLayerScope) error {
		// Mirrors a DB CHECK.
		if f.TimeMode == "none" || f.Role == "overlay" && !f.ProxyThroughBackend {
			return nil
		}
		return &MapLayerFieldError{"time_mode", "time_requires_direct_overlay",
			errors.New("a map with a time must be an overlay and cannot use proxy_through_backend")}
	}},
}

func incompleteBounds(missing string) error {
	return &MapLayerFieldError{missing, invalidBoundsCode,
		errors.New("bounds_west, bounds_south, bounds_east and bounds_north must be set together")}
}

// checkMapLayerBounds mirrors the DB CHECK on the area.
func checkMapLayerBounds(f *MapLayerFields, _ MapLayerScope) error {
	sides := []*float64{f.BoundsWest, f.BoundsSouth, f.BoundsEast, f.BoundsNorth}
	switch missing := slices.Index(sides, nil); {
	case missing < 0:
	case slices.ContainsFunc(sides, func(side *float64) bool { return side != nil }):
		return incompleteBounds(mapLayerBoundsFields[missing])
	default:
		return nil
	}
	switch {
	case *f.BoundsWest >= *f.BoundsEast:
		return &MapLayerFieldError{"bounds_west", invalidBoundsCode, errors.New("bounds_west must be < bounds_east")}
	case *f.BoundsSouth >= *f.BoundsNorth:
		return &MapLayerFieldError{"bounds_south", invalidBoundsCode, errors.New("bounds_south must be < bounds_north")}
	}
	return nil
}

// checkRules checks a whole layer without network access. With changed == nil,
// for a new layer, all rules apply. Otherwise a rule applies only if one of its
// fields is among the changed ones, so a layer that was stored before a rule
// existed can still be edited.
func (f *MapLayerFields) checkRules(scope MapLayerScope, changed []string) error {
	for _, field := range mapLayerFields {
		if field.valid != nil && (changed == nil || slices.Contains(changed, field.name)) && !field.valid(f, scope) {
			return field.invalid()
		}
	}
	for _, rule := range slices.Concat(mapLayerRules, mapLayerSecretRules) {
		if changed != nil && !containsAny(changed, rule.fields) {
			continue
		}
		if err := rule.check(f, scope); err != nil {
			return err
		}
	}
	return nil
}

func containsAny(names, wanted []string) bool {
	return slices.ContainsFunc(wanted, func(name string) bool { return slices.Contains(names, name) })
}

func checkMapLayerName(f *MapLayerFields, _ MapLayerScope) error {
	// Characters, not bytes, like the DB CHECK.
	switch length := utf8.RuneCountInString(f.Name); {
	case length == 0:
		return &MapLayerFieldError{"name", "name_required", errors.New("name must not be empty")}
	case length > mapLayerNameMaxLen:
		return &MapLayerFieldError{"name", "name_too_long", fmt.Errorf("name must be at most %d characters", mapLayerNameMaxLen)}
	}
	return nil
}

// checkAddressKind mirrors the DB CHECK on url_template and style_url.
func checkAddressKind(f *MapLayerFields, _ MapLayerScope) error {
	wantTemplate, wantStyle := f.SourceKind == "raster_tiles", f.SourceKind == "vector_style"
	field := ""
	switch {
	case (f.URLTemplate != nil) != wantTemplate:
		field = "url_template"
	case (f.StyleURL != nil) != wantStyle:
		field = "style_url"
	default:
		return nil
	}
	return &MapLayerFieldError{field, "url_source_kind_mismatch",
		errors.New("url_template/style_url must match source_kind: raster_tiles needs url_template, vector_style needs style_url, protomaps_offline and radar_composite need neither")}
}

func checkProxyKind(f *MapLayerFields, _ MapLayerScope) error {
	if !f.ProxyThroughBackend || f.SourceKind == "raster_tiles" {
		return nil
	}
	return &MapLayerFieldError{"proxy_through_backend", "proxy_requires_raster",
		errors.New("only raster_tiles can be loaded through the Skadia server")}
}

// errProxyRequired refuses an address that only the Skadia server could load.
var errProxyRequired = &MapLayerFieldError{"proxy_through_backend", "proxy_required",
	errors.New("a browser does not load an address with http or in a private network, only proxy_through_backend allows it")}

// checkDirectAddress refuses plain http and private IP addresses, which only the
// Skadia server could load. Whether it may is checked once the layer asks for it.
// With http it also refuses the addresses nobody loads from; checkAddresses does
// that for https, and it judges names by the addresses they lead to.
func checkDirectAddress(f *MapLayerFields, _ MapLayerScope) error {
	if f.URLTemplate == nil || f.ProxyThroughBackend {
		return nil
	}
	servers, err := tileTemplateServers(*f.URLTemplate, true)
	if err != nil {
		return nil //nolint:nilerr // the check of the address reports the form
	}
	blocked := checkAll(servers, func(server TileServer) error { return blockPrivateHostLiteral(server.Host) })
	private := errors.Is(blocked, ErrPrivateNetwork)
	if !private && !slices.ContainsFunc(servers, func(server TileServer) bool { return server.Scheme == "http" }) {
		return nil
	}
	if blocked != nil && !private {
		// The Skadia server does not load from there either.
		return &MapLayerFieldError{"url_template", layerAddressErrorCode(blocked, "invalid_url"), blocked}
	}
	return errProxyRequired
}

func checkTimeMode(f *MapLayerFields, _ MapLayerScope) error {
	if (f.URLTemplate != nil && usesTime(*f.URLTemplate)) == (f.TimeMode == "wms") {
		return nil
	}
	return &MapLayerFieldError{"time_mode", "time_mode_mismatch",
		errors.New("time_mode must be 'wms' if url_template contains {time}, and 'none' otherwise")}
}

// LayerAddressValidator checks the form of an address and the servers it names.
type LayerAddressValidator interface {
	URLTemplate(tpl string) error
	// ProxiedURLTemplate is URLTemplate for a layer the Skadia server loads.
	ProxiedURLTemplate(tpl string) error
	StyleURL(style string) error
}

// checkAddresses checks the address of the layer, which may look up host
// names. A PATCH calls it only when the address changes, so a layer whose
// server cannot be resolved can still be renamed or switched off.
func (f *MapLayerFields) checkAddresses(validator LayerAddressValidator) error {
	if f.URLTemplate != nil {
		check := validator.URLTemplate
		if f.ProxyThroughBackend {
			check = validator.ProxiedURLTemplate
		}
		err := check(*f.URLTemplate)
		if !f.ProxyThroughBackend && errors.Is(err, ErrPrivateNetwork) {
			return errProxyRequired
		}
		if err != nil {
			return &MapLayerFieldError{"url_template", layerAddressErrorCode(err, "invalid_url"), err}
		}
	}
	if f.StyleURL != nil {
		if err := validator.StyleURL(*f.StyleURL); err != nil {
			return &MapLayerFieldError{"style_url", layerAddressErrorCode(err, "invalid_style_url"), err}
		}
	}
	return nil
}

func layerAddressErrorCode(err error, fallback string) string {
	if form, ok := errors.AsType[*TileTemplateError](err); ok {
		return form.Code
	}
	switch {
	case errors.Is(err, ErrPrivateIPBlocked), errors.Is(err, ErrBlockedHostname):
		return "private_address_blocked"
	case errors.Is(err, ErrProxyTargetBlocked):
		return "proxy_target_blocked"
	case errors.Is(err, ErrProxyTargetNotAllowed):
		return "proxy_target_not_allowed"
	case errors.Is(err, ErrHostResolutionFailed):
		return "host_resolution_failed"
	case errors.Is(err, ErrHTTPSRequired):
		return "https_required"
	case errors.Is(err, ErrStyleURLTooLong):
		return "style_url_too_long"
	}
	return fallback
}
