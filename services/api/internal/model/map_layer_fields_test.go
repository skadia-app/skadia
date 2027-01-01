package model

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const testTemplate = "https://tiles.example.org/{z}/{x}/{y}.png"

func rasterFields() MapLayerFields {
	return MapLayerFields{
		Role: "overlay", Name: "Contours", SourceKind: "raster_tiles", URLTemplate: new(testTemplate),
		Attribution: new("Example"), MinZoom: new(int16(4)), MaxZoom: new(int16(12)), TileSize: 256, TimeMode: "none", Category: "relief",
		DefaultOpacity: 80, Enabled: true,
	}
}

const testTimeTemplate = "https://maps.example.org/wms?SERVICE=WMS&TIME={time}&BBOX={bbox-epsg-3857}"

func setTime(f *MapLayerFields) { f.URLTemplate, f.TimeMode = new(testTimeTemplate), "wms" }

func setBounds(f *MapLayerFields, west, south, east, north float64) {
	f.BoundsWest, f.BoundsSouth, f.BoundsEast, f.BoundsNorth = &west, &south, &east, &north
}

func boundsValues(west, south, east, north any) map[string]any {
	return map[string]any{"bounds_west": west, "bounds_south": south, "bounds_east": east, "bounds_north": north}
}

func fieldErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if invalid, ok := errors.AsType[*MapLayerFieldError](err); ok {
		return invalid.Code
	}
	return "no field error: " + err.Error()
}

func storedRaster() (MapLayerFields, error) { return rasterFields(), nil }

// addressRecorder answers every address check with err.
type addressRecorder struct {
	err     error
	checked []string
}

func (r *addressRecorder) URLTemplate(tpl string) error {
	r.checked = append(r.checked, tpl)
	return r.err
}
func (r *addressRecorder) ProxiedURLTemplate(tpl string) error {
	return r.URLTemplate("proxied " + tpl)
}
func (r *addressRecorder) StyleURL(style string) error { return r.URLTemplate(style) }

func TestMapLayerFields_Apply(t *testing.T) {
	stored := rasterFields()
	layer := stored
	err := layer.apply(map[string]any{
		"name": "  Summits ", "attribution": `<b>By</b> <script>x</script>Example`,
		"min_zoom": nil, "max_zoom": float64(9), "enabled": false, "sort_order": float64(-5), "unknown": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := rasterFields()
	want.Name, want.Attribution, want.MinZoom, want.MaxZoom = "Summits", new("By Example"), nil, new(int16(9))
	want.Enabled, want.SortOrder = false, -5
	if !reflect.DeepEqual(layer, want) {
		t.Errorf("got %+v, want %+v", layer, want)
	}
	// The copy it was made from keeps its values: both shared the pointers.
	if !reflect.DeepEqual(stored, rasterFields()) {
		t.Errorf("the stored layer changed: %+v", stored)
	}
}

func TestMapLayerFields_Apply_EmptyTextsBecomeNull(t *testing.T) {
	layer := rasterFields()
	if err := layer.apply(map[string]any{"attribution": "  ", "url_template": "", "style_url": " "}); err != nil {
		t.Fatal(err)
	}
	if layer.Attribution != nil || layer.URLTemplate != nil || layer.StyleURL != nil {
		t.Errorf("got %+v", layer)
	}
}

// Addresses are stored without surrounding spaces, but spaces alone are no
// change of an address stored with them.
func TestMapLayerFields_Apply_TrimsAddresses(t *testing.T) {
	layer := rasterFields()
	if err := layer.apply(map[string]any{"url_template": " https://other.example.org/{z}/{x}/{y}.png "}); err != nil {
		t.Fatal(err)
	}
	if *layer.URLTemplate != "https://other.example.org/{z}/{x}/{y}.png" {
		t.Errorf("stored %q", *layer.URLTemplate)
	}
	spaced := rasterFields()
	spaced.URLTemplate = new(" " + testTemplate)
	layer = spaced
	if err := layer.apply(map[string]any{"url_template": testTemplate + " "}); err != nil {
		t.Fatal(err)
	}
	if changed := layer.changedSince(spaced); len(changed) != 0 {
		t.Errorf("changed %v", changed)
	}
}

func TestMapLayerFields_Apply_RejectsWrongValues(t *testing.T) {
	codes := map[string]string{
		"role": "invalid_role", "name": "invalid_name", "source_kind": "invalid_source_kind",
		"url_template": "invalid_url", "style_url": "invalid_style_url", "attribution": "invalid_attribution",
		"min_zoom": "invalid_zoom_range", "max_zoom": "invalid_zoom_range", "default_opacity": "invalid_opacity",
		"enabled": "invalid_enabled", "sort_order": "invalid_sort_order", "labels_peaks": "invalid_labels_peaks",
		"tile_size": "invalid_tile_size", "proxy_through_backend": "invalid_proxy", "auth_header": "auth_header_not_allowed", "time_mode": "invalid_time_mode", "category": "invalid_category",
		"bounds_west": "invalid_bounds", "bounds_south": "invalid_bounds", "bounds_east": "invalid_bounds", "bounds_north": "invalid_bounds",
	}
	if len(codes) != len(mapLayerFields) {
		t.Fatalf("%d fields tested, there are %d", len(codes), len(mapLayerFields))
	}
	optional := append([]string{"url_template", "style_url", "attribution", "min_zoom", "max_zoom", "auth_header"}, mapLayerBoundsFields...)
	for field, code := range codes {
		wrong := []any{map[string]any{}, []any{"x"}}
		if !slices.Contains(optional, field) {
			wrong = append(wrong, nil)
		}
		switch field {
		case "enabled", "labels_peaks", "proxy_through_backend":
			wrong = append(wrong, "true", float64(1))
		case "min_zoom", "max_zoom", "default_opacity", "sort_order", "tile_size":
			wrong = append(wrong, "4", true, 4.5, 1e30)
		case "bounds_west", "bounds_south", "bounds_east", "bounds_north":
			wrong = append(wrong, "4", true)
		default:
			wrong = append(wrong, true, float64(1))
		}
		for _, value := range wrong {
			layer := rasterFields()
			values := map[string]any{field: value}
			if slices.Contains(mapLayerBoundsFields, field) {
				values = boundsValues(nil, nil, nil, nil)
				values[field] = value
			}
			if got := fieldErrorCode(layer.apply(values)); got != code {
				t.Errorf("%s = %v: code %q, want %q", field, value, got, code)
			}
		}
	}
}

// The sides of the area are set or cleared together, also when the layer
// already has the others.
func TestMapLayerFields_Apply_Bounds(t *testing.T) {
	layer := rasterFields()
	if err := layer.apply(boundsValues(10.5, 47.0, 12.0, 48.25)); err != nil {
		t.Fatal(err)
	}
	want := rasterFields()
	setBounds(&want, 10.5, 47, 12, 48.25)
	if !reflect.DeepEqual(layer, want) {
		t.Errorf("got %+v, want %+v", layer, want)
	}
	for _, field := range mapLayerBoundsFields {
		if got := fieldErrorCode(layer.apply(map[string]any{field: 11.0})); got != "invalid_bounds" {
			t.Errorf("only %s: code %q", field, got)
		}
		values := boundsValues(nil, nil, nil, nil)
		delete(values, field)
		if got := fieldErrorCode(layer.apply(values)); got != "invalid_bounds" {
			t.Errorf("without %s: code %q", field, got)
		}
	}
	if err := layer.apply(boundsValues(nil, nil, nil, nil)); err != nil || !reflect.DeepEqual(layer, rasterFields()) {
		t.Errorf("cleared: %+v, %v", layer, err)
	}
}

func TestMapLayerFieldsCheckRules(t *testing.T) {
	for name, tc := range map[string]struct {
		edit  func(*MapLayerFields)
		scope MapLayerScope
		code  string
	}{
		"valid raster": {func(*MapLayerFields) {}, OwnMapLayer, ""},
		"valid style": {func(f *MapLayerFields) {
			f.SourceKind, f.URLTemplate, f.StyleURL = "vector_style", nil, new("https://tiles.example.org/style.json")
		}, OwnMapLayer, ""},
		"offline map of the instance": {func(f *MapLayerFields) { f.SourceKind, f.URLTemplate = "protomaps_offline", nil }, InstanceMapLayer, ""},
		"offline map of a user":       {func(f *MapLayerFields) { f.SourceKind, f.URLTemplate = "protomaps_offline", nil }, OwnMapLayer, "invalid_source_kind"},
		"offline map with an address": {func(f *MapLayerFields) { f.SourceKind = "protomaps_offline" }, InstanceMapLayer, "url_source_kind_mismatch"},
		"unknown kind":                {func(f *MapLayerFields) { f.SourceKind = "other" }, InstanceMapLayer, "invalid_source_kind"},
		"raster without address":      {func(f *MapLayerFields) { f.URLTemplate = nil }, OwnMapLayer, "url_source_kind_mismatch"},
		"raster with a style":         {func(f *MapLayerFields) { f.StyleURL = new("/api/v1/style.json") }, OwnMapLayer, "url_source_kind_mismatch"},
		"role":                        {func(f *MapLayerFields) { f.Role = "top" }, OwnMapLayer, "invalid_role"},
		"no name":                     {func(f *MapLayerFields) { f.Name = "" }, OwnMapLayer, "name_required"},
		"200 characters":              {func(f *MapLayerFields) { f.Name = strings.Repeat("ü", 200) }, OwnMapLayer, ""},
		"201 characters":              {func(f *MapLayerFields) { f.Name = strings.Repeat("ü", 201) }, OwnMapLayer, "name_too_long"},
		"attribution fits":            {func(f *MapLayerFields) { f.Attribution = new(strings.Repeat("ü", 500)) }, OwnMapLayer, ""},
		"attribution too long":        {func(f *MapLayerFields) { f.Attribution = new(strings.Repeat("ü", 501)) }, OwnMapLayer, "attribution_too_long"},
		"zoom below 0":                {func(f *MapLayerFields) { f.MinZoom = new(int16(-1)) }, OwnMapLayer, "invalid_zoom_range"},
		"zoom above 24":               {func(f *MapLayerFields) { f.MaxZoom = new(int16(25)) }, OwnMapLayer, "invalid_zoom_range"},
		"zoom limits swapped":         {func(f *MapLayerFields) { f.MinZoom = new(int16(13)) }, OwnMapLayer, "invalid_zoom_range"},
		"equal zoom limits":           {func(f *MapLayerFields) { f.MinZoom = new(int16(12)) }, OwnMapLayer, ""},
		"one zoom limit":              {func(f *MapLayerFields) { f.MinZoom, f.MaxZoom = new(int16(20)), nil }, OwnMapLayer, ""},
		"opacity":                     {func(f *MapLayerFields) { f.DefaultOpacity = 101 }, OwnMapLayer, "invalid_opacity"},
		"large tiles":                 {func(f *MapLayerFields) { f.TileSize = 512 }, OwnMapLayer, ""},
		"other tile size":             {func(f *MapLayerFields) { f.TileSize = 1024 }, OwnMapLayer, "invalid_tile_size"},
		"area":                        {func(f *MapLayerFields) { setBounds(f, 10, 47, 12, 48) }, OwnMapLayer, ""},
		"whole map":                   {func(f *MapLayerFields) { setBounds(f, -180, -85.0511, 180, 85.0511) }, OwnMapLayer, ""},
		"beyond the date line":        {func(f *MapLayerFields) { setBounds(f, 170, -20, 190, -10) }, OwnMapLayer, "invalid_bounds"},
		"across the date line":        {func(f *MapLayerFields) { setBounds(f, 170, -20, -170, -10) }, OwnMapLayer, "invalid_bounds"},
		"south of the map":            {func(f *MapLayerFields) { setBounds(f, 10, -86, 12, 48) }, OwnMapLayer, "invalid_bounds"},
		"north of the map":            {func(f *MapLayerFields) { setBounds(f, 10, 47, 12, 85.06) }, OwnMapLayer, "invalid_bounds"},
		"area without width":          {func(f *MapLayerFields) { setBounds(f, 10, 47, 10, 48) }, OwnMapLayer, "invalid_bounds"},
		"area without height":         {func(f *MapLayerFields) { setBounds(f, 10, 47, 12, 47) }, OwnMapLayer, "invalid_bounds"},
		"south and north swapped":     {func(f *MapLayerFields) { setBounds(f, 10, 48, 12, 47) }, OwnMapLayer, "invalid_bounds"},
		"one side missing":            {func(f *MapLayerFields) { setBounds(f, 10, 47, 12, 48); f.BoundsNorth = nil }, OwnMapLayer, "invalid_bounds"},
		"through the server":          {func(f *MapLayerFields) { f.ProxyThroughBackend = true }, InstanceMapLayer, ""},
		"own through the server":      {func(f *MapLayerFields) { f.ProxyThroughBackend = true }, OwnMapLayer, ""},
		"style through the server": {func(f *MapLayerFields) {
			f.SourceKind, f.StyleURL, f.URLTemplate, f.ProxyThroughBackend = "vector_style", f.URLTemplate, nil, true
		}, InstanceMapLayer, "proxy_requires_raster"},
		"http through the server":             {func(f *MapLayerFields) { proxied(f, "http://192.168.1.50:8080/{z}/{x}/{y}.png") }, InstanceMapLayer, ""},
		"http":                                {func(f *MapLayerFields) { f.URLTemplate = new("http://tiles.example.org/{z}/{x}/{y}.png") }, InstanceMapLayer, "proxy_required"},
		"private address":                     {func(f *MapLayerFields) { f.URLTemplate = new("https://192.168.1.50/{z}/{x}/{y}.png") }, InstanceMapLayer, "proxy_required"},
		"private address among the servers":   {func(f *MapLayerFields) { f.URLTemplate = new("https://{switch:9,10}.0.0.1/{z}/{x}/{y}.png") }, InstanceMapLayer, "proxy_required"},
		"private address in another notation": {func(f *MapLayerFields) { f.URLTemplate = new("https://0xC0A80132/{z}/{x}/{y}.png") }, InstanceMapLayer, "proxy_required"},
		"loopback address, never allowed":     {func(f *MapLayerFields) { f.URLTemplate = new("https://127.0.0.1/{z}/{x}/{y}.png") }, InstanceMapLayer, ""},
		"own with http":                       {func(f *MapLayerFields) { f.URLTemplate = new("http://tiles.example.org/{z}/{x}/{y}.png") }, OwnMapLayer, "proxy_required"},
		"http to the own machine":             {func(f *MapLayerFields) { f.URLTemplate = new("http://localhost:8080/{z}/{x}/{y}.png") }, OwnMapLayer, "private_address_blocked"},
		"http to a loopback address":          {func(f *MapLayerFields) { f.URLTemplate = new("http://127.1/{z}/{x}/{y}.png") }, OwnMapLayer, "private_address_blocked"},
		"http to a metadata service":          {func(f *MapLayerFields) { f.URLTemplate = new("http://169.254.169.254/{z}/{x}/{y}.png") }, OwnMapLayer, "private_address_blocked"},
		"http to a container":                 {func(f *MapLayerFields) { f.URLTemplate = new("http://postgres/{z}/{x}/{y}.png") }, OwnMapLayer, "private_address_blocked"},
		"private and loopback, never allowed": {func(f *MapLayerFields) { f.URLTemplate = new("https://{switch:10,127}.0.0.1/{z}/{x}/{y}.png") }, OwnMapLayer, ""},
		"time":                                {setTime, OwnMapLayer, ""},
		"time without its address":            {func(f *MapLayerFields) { f.TimeMode = "wms" }, OwnMapLayer, "time_mode_mismatch"},
		"address with an undeclared time":     {func(f *MapLayerFields) { setTime(f); f.TimeMode = "none" }, InstanceMapLayer, "time_mode_mismatch"},
		"unknown kind of time":                {func(f *MapLayerFields) { f.TimeMode = "range" }, OwnMapLayer, "invalid_time_mode"},
		"base map with a time":                {func(f *MapLayerFields) { setTime(f); f.Role = "base" }, OwnMapLayer, "time_requires_direct_overlay"},
		"time through the server":             {func(f *MapLayerFields) { setTime(f); f.ProxyThroughBackend = true }, InstanceMapLayer, "time_requires_direct_overlay"},
		"category":                            {func(f *MapLayerFields) { f.Category = "weather" }, OwnMapLayer, ""},
		"unknown category":                    {func(f *MapLayerFields) { f.Category = "Weather" }, InstanceMapLayer, "invalid_category"},
		"sort order":                          {func(f *MapLayerFields) { f.SortOrder = 2_000_000_001 }, OwnMapLayer, "invalid_sort_order"},
	} {
		layer := rasterFields()
		tc.edit(&layer)
		if got := fieldErrorCode(layer.checkRules(tc.scope, nil)); got != tc.code {
			t.Errorf("%s: code %q, want %q", name, got, tc.code)
		}
	}
}

func proxied(f *MapLayerFields, address string) {
	f.URLTemplate, f.ProxyThroughBackend = &address, true
}

// Who loads the tiles decides which server a layer may have, so switching the
// proxy is checked like another address.
func TestMapLayerPatch_ProxyChecksTheServer(t *testing.T) {
	addresses := &addressRecorder{}
	patch, err := PrepareMapLayerPatch(InstanceMapLayer, map[string]any{"proxy_through_backend": true}, storedRaster, addresses)
	if err != nil || !patch.ChangesAddress() || !slices.Equal(addresses.checked, []string{"proxied " + testTemplate}) {
		t.Errorf("switched on: %v, checked %q", err, addresses.checked)
	}

	stored := func() (MapLayerFields, error) {
		layer := rasterFields()
		proxied(&layer, "http://nas.example.org/{z}/{x}/{y}.png")
		return layer, nil
	}
	addresses = &addressRecorder{}
	patch, err = PrepareMapLayerPatch(InstanceMapLayer, map[string]any{"proxy_through_backend": false}, stored, addresses)
	if err != nil {
		t.Fatal(err)
	}
	layer, _ := stored()
	if got := fieldErrorCode(patch.Apply(&layer)); got != "proxy_required" || len(addresses.checked) != 0 {
		t.Errorf("switched off: code %q, checked %q", got, addresses.checked)
	}
}

// A layer stored before a rule existed can be edited, but the fields of the
// rule cannot be changed to other values that break it.
func TestMapLayerFieldsCheckRules_OnlyForChangedFields(t *testing.T) {
	layer := rasterFields()
	layer.MinZoom = new(int16(15))
	for changed, code := range map[string]string{
		"name": "", "enabled": "", "min_zoom": "invalid_zoom_range", "max_zoom": "invalid_zoom_range",
	} {
		if got := fieldErrorCode(layer.checkRules(OwnMapLayer, []string{changed})); got != code {
			t.Errorf("%s changed: code %q, want %q", changed, got, code)
		}
	}
	if err := layer.checkRules(OwnMapLayer, []string{}); err != nil {
		t.Errorf("nothing changed: %v", err)
	}
}

func TestMapLayerFieldsCheckAddresses_ErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		err             error
		template, style string
	}{
		{nil, "", ""},
		{&TileTemplateError{TileTemplateTooLong, "too long"}, TileTemplateTooLong, TileTemplateTooLong},
		{ErrPrivateIPBlocked, "private_address_blocked", "private_address_blocked"},
		{ErrPrivateNetwork, "proxy_required", "private_address_blocked"},
		{ErrBlockedHostname, "private_address_blocked", "private_address_blocked"},
		{fmt.Errorf("wrapped: %w", ErrHostResolutionFailed), "host_resolution_failed", "host_resolution_failed"},
		{ErrHTTPSRequired, "https_required", "https_required"},
		{fmt.Errorf("wrapped: %w", ErrProxyTargetNotAllowed), "proxy_target_not_allowed", "proxy_target_not_allowed"},
		{fmt.Errorf("wrapped: %w", ErrProxyTargetBlocked), "proxy_target_blocked", "proxy_target_blocked"},
		{ErrStyleURLTooLong, "style_url_too_long", "style_url_too_long"},
		{ErrInvalidHost, "invalid_url", "invalid_style_url"},
	} {
		raster := rasterFields()
		if got := fieldErrorCode(raster.checkAddresses(&addressRecorder{err: tc.err})); got != tc.template {
			t.Errorf("url_template, %v: code %q, want %q", tc.err, got, tc.template)
		}
		vector := MapLayerFields{SourceKind: "vector_style", StyleURL: new("https://tiles.example.org/style.json")}
		if got := fieldErrorCode(vector.checkAddresses(&addressRecorder{err: tc.err})); got != tc.style {
			t.Errorf("style_url, %v: code %q, want %q", tc.err, got, tc.style)
		}
	}
}

func TestMapLayerPatch_ChecksOnlyAChangedAddress(t *testing.T) {
	unreachable := &addressRecorder{err: ErrHostResolutionFailed}
	patch, err := PrepareMapLayerPatch(OwnMapLayer,
		map[string]any{"name": "Renamed", "url_template": " " + testTemplate, "source_kind": "raster_tiles"}, storedRaster, unreachable)
	if err != nil || len(unreachable.checked) != 0 || patch.ChangesAddress() {
		t.Fatalf("unchanged address: %v, checked %v", err, unreachable.checked)
	}
	_, err = PrepareMapLayerPatch(OwnMapLayer,
		map[string]any{"url_template": "https://other.example.org/{z}/{x}/{y}.png"}, storedRaster, unreachable)
	if got := fieldErrorCode(err); got != "host_resolution_failed" {
		t.Errorf("changed address: code %q", got)
	}
}

// Without an address the layer is read only once, under the lock.
func TestMapLayerPatch_ReadsOnlyForAnAddress(t *testing.T) {
	failing := func() (MapLayerFields, error) { return MapLayerFields{}, errors.New("read") }
	if _, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"enabled": false}, failing, &addressRecorder{}); err != nil {
		t.Error(err)
	}
	if _, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"style_url": nil}, failing, &addressRecorder{}); err == nil {
		t.Error("address without reading the layer")
	}
}

func TestNewMapLayerFields_Defaults(t *testing.T) {
	values := map[string]any{"name": "Contours", "url_template": testTemplate}
	own, err := NewMapLayerFields(OwnMapLayer, values, &addressRecorder{})
	if err != nil || own.Role != "overlay" || own.SourceKind != "raster_tiles" || own.TileSize != 256 || !own.Enabled {
		t.Errorf("own layer: %+v, %v", own, err)
	}
	_, err = NewMapLayerFields(InstanceMapLayer, values, &addressRecorder{})
	if got := fieldErrorCode(err); got != "invalid_role" {
		t.Errorf("instance layer without a role: code %q", got)
	}
	own, err = NewMapLayerFields(OwnMapLayer, values, &addressRecorder{err: ErrHostResolutionFailed})
	if got := fieldErrorCode(err); got != "host_resolution_failed" || own.URLTemplate == nil {
		t.Errorf("unresolvable server: code %q, %+v", got, own)
	}
}

func TestMapLayerFieldsWriteTo(t *testing.T) {
	layer := rasterFields()
	layer.Attribution = nil
	row := map[string]any{"name": " Contours ", "min_zoom": 4.0, "attribution": "", "id": 7}
	layer.WriteTo(row)
	if want := map[string]any{"name": "Contours", "min_zoom": int16(4), "attribution": nil, "id": 7}; !reflect.DeepEqual(row, want) {
		t.Errorf("got %#v", row)
	}
}

// Every field of the struct but the last is in the table under its JSON name.
func TestMapLayerFields_TableIsComplete(t *testing.T) {
	var names []string
	for field := range reflect.TypeFor[MapLayerFields]().Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		names = append(names, name)
	}
	if table := append(MapLayerFieldNames(), "has_secret"); !slices.Equal(names, table) {
		t.Errorf("struct %v, table %v", names, table)
	}
	layer := rasterFields()
	value := reflect.ValueOf(&layer).Elem()
	for i, ref := range layer.Refs()[:len(MapLayerFieldNames())] {
		if ref != value.Field(i).Addr().Interface() {
			t.Errorf("%s points to another field", names[i])
		}
	}
}

// A patch that breaks a rule is refused without a lookup, also when the rule
// holds again by the time the layer is locked.
func TestMapLayerPatch_NoLookupForAnInvalidPatch(t *testing.T) {
	addresses := &addressRecorder{}
	patch, err := PrepareMapLayerPatch(OwnMapLayer,
		map[string]any{"url_template": "https://other.example.org/{z}/{x}/{y}.png", "max_zoom": float64(2)}, storedRaster, addresses)
	if err != nil {
		t.Fatal(err)
	}
	locked := rasterFields()
	if got := fieldErrorCode(patch.Apply(&locked)); got != "invalid_zoom_range" {
		t.Errorf("code %q", got)
	}
	locked = rasterFields()
	locked.MinZoom = new(int16(1))
	if err := patch.Apply(&locked); !errors.Is(err, ErrMapLayerChanged) {
		t.Errorf("rule holds again: %v", err)
	}
	if len(addresses.checked) != 0 {
		t.Errorf("checked %v", addresses.checked)
	}
}

func TestCheckMapLayerField(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		ok    bool
	}{
		{"default_opacity", float64(40), true},
		{"default_opacity", float64(140), false},
		{"default_opacity", "40", false},
		{"opacity", float64(40), false},
	} {
		if err := CheckMapLayerField(tc.name, tc.value); (err == nil) != tc.ok {
			t.Errorf("%s = %v: %v", tc.name, tc.value, err)
		}
	}
}

func TestMapLayerPatch_ChecksTheLockedLayer(t *testing.T) {
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"min_zoom": float64(10)}, storedRaster, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	locked := rasterFields()
	locked.MaxZoom = new(int16(8))
	if got := fieldErrorCode(patch.Apply(&locked)); got != "invalid_zoom_range" {
		t.Errorf("code %q", got)
	}
}

func TestMapLayerPatch_AddressChangedMeanwhile(t *testing.T) {
	const other, third = "https://other.example.org/{z}/{x}/{y}.png", "https://third.example.org/{z}/{x}/{y}.png"
	for name, tc := range map[string]struct {
		values  map[string]any
		address string
		want    error
	}{
		"address and changed row":      {map[string]any{"url_template": other}, third, ErrMapLayerChanged},
		"old address and changed row":  {map[string]any{"url_template": testTemplate, "name": "Renamed"}, third, ErrMapLayerChanged},
		"other field and changed row":  {map[string]any{"name": "Renamed"}, third, nil},
		"address and unchanged row":    {map[string]any{"url_template": other}, testTemplate, nil},
		"same address, unchanged row":  {map[string]any{"url_template": testTemplate}, testTemplate, nil},
		"both changed to same address": {map[string]any{"url_template": other}, other, ErrMapLayerChanged},
	} {
		patch, err := PrepareMapLayerPatch(OwnMapLayer, tc.values, storedRaster, &addressRecorder{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		locked := rasterFields()
		locked.URLTemplate = new(tc.address)
		if err := patch.Apply(&locked); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

func TestMapLayerPatch_SwitchesTheKindOfSource(t *testing.T) {
	const style = "https://tiles.example.org/style.json"
	addresses := &addressRecorder{}
	values := map[string]any{"source_kind": "vector_style", "style_url": style}
	patch, err := PrepareMapLayerPatch(OwnMapLayer, values, storedRaster, addresses)
	if err != nil {
		t.Fatal(err)
	}
	layer := rasterFields()
	if err := patch.Apply(&layer); err != nil {
		t.Fatal(err)
	}
	if layer.URLTemplate != nil || layer.StyleURL == nil || *layer.StyleURL != style || !patch.ChangesAddress() ||
		!slices.Equal(addresses.checked, []string{style}) {
		t.Errorf("got %+v, checked %v", layer, addresses.checked)
	}

	maps.DeleteFunc(values, func(field string, _ any) bool { return field == "style_url" })
	patch, err = PrepareMapLayerPatch(OwnMapLayer, values, storedRaster, addresses)
	if err != nil {
		t.Fatal(err)
	}
	layer = rasterFields()
	if got := fieldErrorCode(patch.Apply(&layer)); got != "url_source_kind_mismatch" {
		t.Errorf("without an address: code %q", got)
	}
}

func TestMapLayerFields_TileSettingsOnlyForRasterTiles(t *testing.T) {
	const style = "https://tiles.example.org/style.json"
	hasNone := func(f MapLayerFields) bool {
		return f.TileSize == 256 && f.TimeMode == "none" && f.BoundsWest == nil && f.BoundsSouth == nil && f.BoundsEast == nil && f.BoundsNorth == nil
	}
	created, err := NewMapLayerFields(OwnMapLayer, map[string]any{
		"name": "Contours", "source_kind": "vector_style", "style_url": style, "tile_size": float64(512),
		"bounds_west": float64(10), "bounds_south": float64(47), "bounds_east": float64(12), "bounds_north": float64(48),
	}, &addressRecorder{})
	if err != nil || !hasNone(created) {
		t.Errorf("new layer: %+v (%v)", created, err)
	}

	for field, sent := range map[string]map[string]any{
		"tile_size":   {"tile_size": float64(300)},
		"time_mode":   {"time_mode": "range"},
		"bounds_west": {"bounds_west": float64(500), "bounds_south": float64(47), "bounds_east": float64(12), "bounds_north": float64(48)},
		"bounds_east": {"bounds_west": float64(12), "bounds_south": float64(47), "bounds_east": float64(10), "bounds_north": float64(48)},
	} {
		values := map[string]any{"name": "Contours", "source_kind": "vector_style", "style_url": style}
		maps.Copy(values, sent)
		want := cmp.Or(map[string]string{"tile_size": "invalid_tile_size", "time_mode": "invalid_time_mode"}[field], "invalid_bounds")
		if _, err := NewMapLayerFields(OwnMapLayer, values, &addressRecorder{}); fieldErrorCode(err) != want {
			t.Errorf("impossible %s: got %v, want %s", field, err, want)
		}
	}

	raster := rasterFields()
	raster.TileSize = 512
	setTime(&raster)
	setBounds(&raster, 10, 47, 12, 48)
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"source_kind": "vector_style", "style_url": style},
		func() (MapLayerFields, error) { return raster, nil }, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	if err := patch.Apply(&raster); err != nil || !hasNone(raster) {
		t.Errorf("another kind: %+v (%v)", raster, err)
	}
}

func TestMapLayerImmutableChanges(t *testing.T) {
	before := MapLayer{MapLayerFields: rasterFields()}
	after := before
	after.Name, after.URLTemplate, after.RequiresCapability = "Renamed", new("https://other.example.org/{z}/{x}/{y}.png"), new("x")
	if got := after.ImmutableChanges(&before); !slices.Equal(got, []string{"url_template", "requires_capability"}) {
		t.Errorf("got %v", got)
	}
	after = before
	after.TileSize, after.MaxZoom = 512, nil
	setBounds(&after.MapLayerFields, 10, 47, 12, 48)
	if got := after.ImmutableChanges(&before); !slices.Equal(got, append([]string{"tile_size"}, mapLayerBoundsFields...)) {
		t.Errorf("got %v", got)
	}
}

// The lookups of all servers of one address share one limit.
func TestValidateNewURLTemplate_LimitsTheTimeOfAllLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		servers := make([]string, 0, 12)
		for i := range 12 {
			servers = append(servers, fmt.Sprintf("t%d", i))
		}
		started := time.Now()
		err := validateNewURLTemplate(t.Context(), "https://{switch:"+strings.Join(servers, ",")+"}.example.org/{z}/{x}/{y}.png",
			func(ctx context.Context, _ string) ([]net.IPAddr, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(900 * time.Millisecond):
					return []net.IPAddr{{IP: net.ParseIP("203.0.113.8")}}, nil
				}
			})
		if took := time.Since(started); !errors.Is(err, ErrHostResolutionFailed) || took != addressLookupTimeout {
			t.Errorf("got %v after %s", err, took)
		}
	})
}

func TestMapLayerFields_QuadkeyZoomRange(t *testing.T) {
	for _, scope := range []MapLayerScope{OwnMapLayer, InstanceMapLayer} {
		for _, min := range []*int16{nil, new(int16(0))} {
			f := rasterFields()
			f.URLTemplate = new("https://tiles.example.org/{quadkey}.png")
			f.MinZoom, f.MaxZoom = min, new(int16(0))
			if got := fieldErrorCode(f.checkRules(scope, nil)); got != "invalid_zoom_range" {
				t.Errorf("scope %v min %v: got %q", scope, min, got)
			}
			for _, field := range []string{"source_kind", "url_template", "min_zoom", "max_zoom"} {
				if got := fieldErrorCode(f.checkRules(scope, []string{field})); got != "invalid_zoom_range" {
					t.Errorf("changed %s: got %q", field, got)
				}
			}
			if err := f.checkRules(scope, []string{"name", "enabled", "sort_order"}); err != nil {
				t.Errorf("unrelated legacy edit: %v", err)
			}
			f.MaxZoom = new(int16(1))
			if err := f.checkRules(scope, nil); err != nil {
				t.Errorf("quadkey range including zoom 1: %v", err)
			}
			f.URLTemplate, f.MaxZoom = new(testTemplate), new(int16(0))
			if err := f.checkRules(scope, nil); err != nil {
				t.Errorf("ordinary zoom zero: %v", err)
			}
		}
	}
}

func TestMapLayerPatch_QuadkeyRangeAfterAddressChange(t *testing.T) {
	stored := rasterFields()
	stored.MinZoom, stored.MaxZoom = new(int16(0)), new(int16(0))
	read := func() (MapLayerFields, error) { return stored, nil }
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{
		"url_template": "https://tiles.example.org/{quadkey}.png",
	}, read, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	locked := stored
	if got := fieldErrorCode(patch.Apply(&locked)); got != "invalid_zoom_range" {
		t.Errorf("address-only change: got %q", got)
	}
}

func TestMapLayerPatch_UnchangedReversedRangeWithXYZAddressChange(t *testing.T) {
	stored := rasterFields()
	stored.MinZoom, stored.MaxZoom = new(int16(12)), new(int16(5))
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{
		"url_template": "https://other.example.org/{z}/{x}/{y}.png",
	}, func() (MapLayerFields, error) { return stored, nil }, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	locked := stored
	if err := patch.Apply(&locked); err != nil {
		t.Errorf("unchanged old range during XYZ address edit: %v", err)
	}
	if *locked.MinZoom != 12 || *locked.MaxZoom != 5 {
		t.Errorf("stored range changed: %v", locked)
	}
}

func TestMapLayerPatch_UnchangedHistoricalZoomWithXYZAddressChange(t *testing.T) {
	stored := rasterFields()
	stored.MinZoom, stored.MaxZoom = new(int16(0)), new(int16(-1))
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{
		"url_template": "https://other.example.org/{z}/{x}/{y}.png",
	}, func() (MapLayerFields, error) { return stored, nil }, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	locked := stored
	if err := patch.Apply(&locked); err != nil {
		t.Errorf("unchanged historical range during XYZ address edit: %v", err)
	}
	if *locked.MinZoom != 0 || *locked.MaxZoom != -1 {
		t.Errorf("stored range changed: %v", locked)
	}
}

func TestMapLayerFieldsHasTile(t *testing.T) {
	regional := rasterFields()
	regional.MinZoom, regional.MaxZoom = new(int16(5)), new(int16(12))
	setBounds(&regional, 0, 0, 45, 40.97989806962013) // columns 4 to 4, row 3 at zoom 3
	quadkey := MapLayerFields{URLTemplate: new("https://tiles.example.org/{quadkey}.png")}
	for name, tc := range map[string]struct {
		layer MapLayerFields
		tile  TileCoordinate
		want  bool
	}{
		"world":                       {MapLayerFields{}, TileCoordinate{0, 0, 0}, true},
		"last tile":                   {MapLayerFields{}, TileCoordinate{3, 7, 7}, true},
		"column behind the last":      {MapLayerFields{}, TileCoordinate{3, 8, 0}, false},
		"row behind the last":         {MapLayerFields{}, TileCoordinate{3, 0, 8}, false},
		"negative column":             {MapLayerFields{}, TileCoordinate{3, -1, 0}, false},
		"zoom above every layer":      {MapLayerFields{}, TileCoordinate{25, 0, 0}, false},
		"zoom below the layer":        {regional, TileCoordinate{4, 8, 7}, false},
		"zoom above the layer":        {regional, TileCoordinate{13, 4096, 4000}, false},
		"inside the area":             {regional, TileCoordinate{5, 17, 13}, true},
		"touches the area":            {regional, TileCoordinate{5, 20, 13}, true},
		"east of the area":            {regional, TileCoordinate{5, 21, 13}, false},
		"west of the area":            {regional, TileCoordinate{5, 14, 13}, false},
		"north of the area":           {regional, TileCoordinate{5, 17, 10}, false},
		"south of the area":           {regional, TileCoordinate{5, 17, 17}, false},
		"zoom 0 has no quadkey":       {quadkey, TileCoordinate{0, 0, 0}, false},
		"zoom 1 of a quadkey address": {quadkey, TileCoordinate{1, 0, 0}, true},
	} {
		if got := tc.layer.HasTile(tc.tile); got != tc.want {
			t.Errorf("%s: %+v: got %t", name, tc.tile, got)
		}
	}
}

// The rules about the time hold for the whole layer, whichever field a PATCH
// names.
func TestMapLayerPatch_Time(t *testing.T) {
	timed := rasterFields()
	setTime(&timed)
	proxied := rasterFields()
	proxied.ProxyThroughBackend = true
	for name, tc := range map[string]struct {
		stored MapLayerFields
		values map[string]any
		code   string
	}{
		"added":                     {rasterFields(), map[string]any{"url_template": testTimeTemplate, "time_mode": "wms"}, ""},
		"added without the mode":    {rasterFields(), map[string]any{"url_template": testTimeTemplate}, "time_mode_mismatch"},
		"added to a proxied layer":  {proxied, map[string]any{"url_template": testTimeTemplate, "time_mode": "wms"}, "time_requires_direct_overlay"},
		"loaded through the server": {timed, map[string]any{"proxy_through_backend": true}, "time_requires_direct_overlay"},
		"made a base map":           {timed, map[string]any{"role": "base"}, "time_requires_direct_overlay"},
		"mode dropped alone":        {timed, map[string]any{"time_mode": "none"}, "time_mode_mismatch"},
		"dropped":                   {timed, map[string]any{"url_template": testTemplate, "time_mode": "none"}, ""},
		"renamed":                   {timed, map[string]any{"name": "Rain"}, ""},
	} {
		patch, err := PrepareMapLayerPatch(OwnMapLayer, tc.values, func() (MapLayerFields, error) { return tc.stored, nil }, &addressRecorder{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		layer := tc.stored
		if got := fieldErrorCode(patch.Apply(&layer)); got != tc.code {
			t.Errorf("%s: code %q, want %q", name, got, tc.code)
		}
	}
}

// A layer that names no category belongs to the others, and each kind of layer
// keeps the one it has.
func TestMapLayerFields_Category(t *testing.T) {
	values := map[string]any{"name": "Contours", "role": "overlay", "source_kind": "raster_tiles", "url_template": testTemplate}
	for _, scope := range []MapLayerScope{InstanceMapLayer, OwnMapLayer} {
		if f, err := NewMapLayerFields(scope, values, &addressRecorder{}); err != nil || f.Category != "other" {
			t.Errorf("new %s layer: category %q (%v)", scope, f.Category, err)
		}
	}
	stored := rasterFields()
	patch, err := PrepareMapLayerPatch(OwnMapLayer, map[string]any{"source_kind": "vector_style", "style_url": "https://tiles.example.org/style.json"},
		func() (MapLayerFields, error) { return stored, nil }, &addressRecorder{})
	if err != nil {
		t.Fatal(err)
	}
	if err := patch.Apply(&stored); err != nil || stored.Category != "relief" {
		t.Errorf("another kind of source: category %q (%v)", stored.Category, err)
	}
}

func TestMapLayerFields_RadarComposite(t *testing.T) {
	for _, scope := range []MapLayerScope{InstanceMapLayer, OwnMapLayer} {
		_, err := NewMapLayerFields(scope, map[string]any{"role": "overlay", "name": "Radar", "source_kind": "radar_composite"}, &addressRecorder{})
		if fieldErrorCode(err) != "invalid_source_kind" {
			t.Errorf("%v: %v", scope, err)
		}
	}
	layer := newMapLayerDefaults[InstanceMapLayer]
	layer.Role, layer.SourceKind, layer.Name, layer.Enabled = "overlay", "radar_composite", "Radar", true
	patch, err := PrepareMapLayerPatch(InstanceMapLayer, map[string]any{"name": "Clouds", "enabled": false, "time_mode": "wms", "max_zoom": float64(2)}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := patch.Apply(&layer); err != nil {
		t.Fatal(err)
	}
	if layer.Name != "Clouds" || layer.Enabled || layer.TimeMode != "none" || layer.MaxZoom == nil || *layer.MaxZoom != 2 {
		t.Errorf("unexpected update: %+v", layer)
	}
}
