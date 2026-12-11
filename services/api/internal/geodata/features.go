package geodata

import (
	"fmt"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// Feature is something an area installs (geo_areas.features).
type Feature string

const (
	FeatureOSMData          Feature = "osm_data"          // OSM tables for the area
	FeatureElevation        Feature = "elevation"         // elevation cells of the bbox, downloaded
	FeatureRoutingBRouter   Feature = "routing_brouter"   // 5° routing segments, downloaded
	FeatureRoutingBadRouter Feature = "routing_badrouter" // 1° routing tiles: route suggestions, isochrones
	FeatureCoverage         Feature = "coverage"          // coverage grids: landscape layers and preferences
	FeatureOfflineMap       Feature = "offline_map"       // the area's tiles in the offline basemap (cells of geodata.offline_map)
)

// AllFeatures lists every feature in the canonical order (the order of the
// dialog and of stored feature lists).
var AllFeatures = []Feature{
	FeatureOSMData, FeatureElevation, FeatureRoutingBRouter, FeatureRoutingBadRouter, FeatureCoverage, FeatureOfflineMap,
}

type featureInfo struct {
	requires   []Feature
	capability string     // offered when this capability is Configured
	volume     string     // tasks volume geodata.reconcile writes the feature to; "" when no step of it has work
	cellKind   CellKind   // grid whose cells the feature installs; "" for osm_data
	extraKinds []CellKind // further kinds the feature maintains
}

var featureTable = map[Feature]featureInfo{
	FeatureOSMData:   {capability: capabilities.KeyOSMImport, volume: tasks.VolumeOSM},
	FeatureElevation: {capability: capabilities.KeyDEMCorrection, volume: tasks.VolumeDEM, cellKind: KindDEMCell},
	FeatureRoutingBRouter: {
		capability: capabilities.KeyBRouterSegmentDownload, volume: tasks.VolumeBRouter, cellKind: KindBRouterSegment,
	},
	FeatureRoutingBadRouter: {
		requires:   []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage},
		capability: capabilities.KeyRoutingTiles, volume: tasks.VolumeRouting, cellKind: KindRoutingTile,
		extraKinds: []CellKind{KindRoutingLandmarks},
	},
	FeatureCoverage: {
		requires:   []Feature{FeatureOSMData},
		capability: capabilities.KeyCoverage, volume: tasks.VolumeCoverage, cellKind: KindCoverageTile,
	},
	// Built by its own task (geodata.offline_map), not by geodata.reconcile:
	// no volume of the reconcile run, no grid of geo_artifacts.
	FeatureOfflineMap: {capability: capabilities.KeyOfflineMap},
}

// Valid reports whether f is a known feature.
func (f Feature) Valid() bool {
	_, ok := featureTable[f]
	return ok
}

// Requires returns the features f directly requires.
func (f Feature) Requires() []Feature { return slices.Clone(featureTable[f].requires) }

// Capability returns the capability key that must be Configured for the
// feature to be offered.
func (f Feature) Capability() string { return featureTable[f].capability }

// Volume returns the tasks volume (tasks.VolumeOSM, …) geodata.reconcile
// writes the feature to; "" for a feature no step of it builds
// (offline_map, built by geodata.offline_map).
func (f Feature) Volume() string { return featureTable[f].volume }

// CellKind returns the grid whose cells the feature installs; false for
// osm_data and offline_map.
func (f Feature) CellKind() (CellKind, bool) {
	k := featureTable[f].cellKind
	return k, k != ""
}

// CellKinds returns every grid kind the feature maintains (routing tiles
// also own the landmark data).
func (f Feature) CellKinds() []CellKind {
	info := featureTable[f]
	if info.cellKind == "" {
		return nil
	}
	return append([]CellKind{info.cellKind}, info.extraKinds...)
}

// ParseFeatures converts stored or requested feature keys, rejecting
// unknown and repeated keys, and returns them in canonical order.
func ParseFeatures(keys []string) ([]Feature, error) {
	fs := make([]Feature, 0, len(keys))
	for _, k := range keys {
		f := Feature(k)
		if !f.Valid() {
			return nil, &FeatureError{Code: CodeUnknownFeature, Feature: f}
		}
		if slices.Contains(fs, f) {
			return nil, &FeatureError{Code: CodeDuplicateFeature, Feature: f}
		}
		fs = append(fs, f)
	}
	return SortFeatures(fs), nil
}

// FeatureStrings converts features to their keys.
func FeatureStrings(fs []Feature) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = string(f)
	}
	return out
}

// SortFeatures returns the distinct known features of fs in canonical order.
func SortFeatures(fs []Feature) []Feature {
	out := make([]Feature, 0, len(fs))
	for _, f := range AllFeatures {
		if slices.Contains(fs, f) {
			out = append(out, f)
		}
	}
	return out
}

// SameFeatures reports whether a and b hold the same set of features.
func SameFeatures(a, b []Feature) bool {
	return slices.Equal(SortFeatures(a), SortFeatures(b))
}

// WithRequirements returns fs plus every feature they require, directly or
// indirectly, in canonical order. Selecting a feature adds its requirements.
func WithRequirements(fs []Feature) []Feature {
	set := map[Feature]bool{}
	var add func(Feature)
	add = func(f Feature) {
		if set[f] || !f.Valid() {
			return
		}
		set[f] = true
		for _, r := range featureTable[f].requires {
			add(r)
		}
	}
	for _, f := range fs {
		add(f)
	}
	out := make([]Feature, 0, len(set))
	for _, f := range AllFeatures {
		if set[f] {
			out = append(out, f)
		}
	}
	return out
}

// CheckRequirements returns a *FeatureError (CodeRequirementMissing) when a
// feature of fs requires one that fs lacks: a required feature cannot be
// removed while a dependent one is selected.
func CheckRequirements(fs []Feature) error {
	for _, f := range SortFeatures(fs) {
		for _, r := range featureTable[f].requires {
			if !slices.Contains(fs, r) {
				return &FeatureError{Code: CodeRequirementMissing, Feature: f, Requires: r}
			}
		}
	}
	return nil
}

// OfferedFeatures returns the features whose capability is Configured,
// in canonical order. configured is capabilities' Configured lookup.
func OfferedFeatures(configured func(capability string) bool) []Feature {
	var out []Feature
	for _, f := range AllFeatures {
		if configured != nil && configured(f.Capability()) {
			out = append(out, f)
		}
	}
	return out
}

// CheckOffered returns a *FeatureError (CodeFeatureNotOffered) for the first
// feature of fs that this server does not offer.
func CheckOffered(fs []Feature, configured func(capability string) bool) error {
	offered := OfferedFeatures(configured)
	for _, f := range SortFeatures(fs) {
		if !slices.Contains(offered, f) {
			return &FeatureError{Code: CodeFeatureNotOffered, Feature: f}
		}
	}
	return nil
}

// ValidateFeatures parses keys and checks them for an area: at least one
// feature, requirements complete, every feature offered (skipped when
// configured is nil).
func ValidateFeatures(keys []string, configured func(capability string) bool) ([]Feature, error) {
	fs, err := ParseFeatures(keys)
	if err != nil {
		return nil, err
	}
	if len(fs) == 0 {
		return nil, &FeatureError{Code: CodeNoFeature}
	}
	if err := CheckRequirements(fs); err != nil {
		return nil, err
	}
	if configured != nil {
		if err := CheckOffered(fs, configured); err != nil {
			return nil, err
		}
	}
	return fs, nil
}

// VolumesFor returns the tasks volumes geodata.reconcile writes the
// features to, in the order of AllFeatures, without repeats. Features
// without a volume (offline_map) add none: no worker lists "", so such an
// entry would keep geodata.reconcile from being claimed and every worker
// from adopting the installation.
func VolumesFor(fs []Feature) []string {
	var out []string
	for _, f := range SortFeatures(fs) {
		v := f.Volume()
		if v == "" {
			continue
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Error codes of feature validation (API 422 bodies).
const (
	CodeUnknownFeature     = "unknown_feature"
	CodeDuplicateFeature   = "duplicate_feature"
	CodeNoFeature          = "no_feature"
	CodeRequirementMissing = "requirement_missing"
	CodeFeatureNotOffered  = "feature_not_offered"
)

// FeatureError is a rejected feature selection.
type FeatureError struct {
	Code     string
	Feature  Feature
	Requires Feature // CodeRequirementMissing: the missing feature
}

func (e *FeatureError) Error() string {
	switch e.Code {
	case CodeRequirementMissing:
		return fmt.Sprintf("feature %s requires %s", e.Feature, e.Requires)
	case CodeNoFeature:
		return "an area needs at least one feature"
	}
	return fmt.Sprintf("%s: %s", strings.ReplaceAll(e.Code, "_", " "), e.Feature)
}

// Preset is a selection the area dialog offers; it only sets checkboxes.
type Preset struct {
	Key        string    `json:"key"`
	Features   []Feature `json:"features"`
	AutoUpdate *bool     `json:"auto_update,omitempty"` // nil = leave the switch alone
}

// Preset keys.
const (
	PresetAll      = "all"      // "Alles (Server-Standard)": geodata.defaults
	PresetAnalysis = "analysis" // "Nur Auswertung": osm_data, elevation; auto-update off
	PresetRouting  = "routing"  // "Nur Routing": routing_brouter
)

// Presets returns the dialog presets for this server: the server standard
// from defaults, and the two fixed selections, each restricted to the
// offered features.
func Presets(defaults Defaults, offered []Feature) []Preset {
	off := false
	restrict := func(fs []Feature) []Feature {
		var out []Feature
		for _, f := range SortFeatures(fs) {
			if slices.Contains(offered, f) {
				out = append(out, f)
			}
		}
		return out
	}
	auto := defaults.AutoUpdate
	return []Preset{
		{Key: PresetAll, Features: restrict(defaults.Features), AutoUpdate: &auto},
		{Key: PresetAnalysis, Features: restrict([]Feature{FeatureOSMData, FeatureElevation}), AutoUpdate: &off},
		{Key: PresetRouting, Features: restrict([]Feature{FeatureRoutingBRouter})},
	}
}

// Defaults is the effective value of the geodata.defaults setting.
type Defaults struct {
	Features   []Feature `json:"features"`
	AutoUpdate bool      `json:"auto_update"`
}

// DefaultsKey is the settings key of the server standard for new areas.
const DefaultsKey = "geodata.defaults"

// ParseDefaults parses a geodata.defaults value and makes it usable on this
// server: requirements are added, then features that are not offered are
// dropped together with the features that require them. offered nil keeps
// every feature.
func ParseDefaults(raw string, offered []Feature) (Defaults, error) {
	d, err := settings.ParseGeodataDefaults(raw)
	if err != nil {
		return Defaults{}, err
	}
	fs, err := ParseFeatures(d.Features)
	if err != nil {
		return Defaults{}, err
	}
	fs = WithRequirements(fs)
	if offered != nil {
		fs = restrictToOffered(fs, offered)
	}
	return Defaults{Features: fs, AutoUpdate: d.AutoUpdate}, nil
}

// restrictToOffered drops features that are not offered and, repeatedly,
// features whose requirements are no longer present.
func restrictToOffered(fs []Feature, offered []Feature) []Feature {
	out := make([]Feature, 0, len(fs))
	for _, f := range fs {
		if slices.Contains(offered, f) {
			out = append(out, f)
		}
	}
	for {
		kept := out[:0:0]
		for _, f := range out {
			ok := true
			for _, r := range featureTable[f].requires {
				if !slices.Contains(out, r) {
					ok = false
				}
			}
			if ok {
				kept = append(kept, f)
			}
		}
		if len(kept) == len(out) {
			return kept
		}
		out = kept
	}
}

// ReadDefaults returns the server standard for new areas from the settings
// store, restricted to the offered features. A stored value that no longer
// parses falls back to the built-in default.
func ReadDefaults(store *settings.SettingsStore, offered []Feature) Defaults {
	if store != nil {
		if d, err := ParseDefaults(store.Get(DefaultsKey).Value, offered); err == nil {
			return d
		}
	}
	d, _ := ParseDefaults(settings.DefaultGeodataDefaults, offered)
	return d
}
