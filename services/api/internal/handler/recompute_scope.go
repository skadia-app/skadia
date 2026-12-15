package handler

import (
	"context"
	"fmt"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
)

type recomputeScopeFlags struct {
	allScope bool

	doStreams     bool
	doSensors     bool
	doDevices     bool
	doMetrics     bool
	doSportType   bool
	doTags        bool
	doDetails     bool
	doSegments    bool
	doBestEfforts bool
	doRunningForm bool
	doSpeedSmooth bool

	doSummits     bool
	doSettlements bool
	doForests     bool
	doWater       bool
	doBorders     bool
	doSurfaces    bool
	doLifts       bool
	doGeoData     bool
	doGeo         bool

	doStops            bool
	doAscents          bool
	doIntervals        bool
	doStreamEnrichment bool

	doStage1    bool
	doAutoTitle bool
}

var validRecomputeScopes = map[string]struct{}{
	"streams":      {},
	"sensors":      {},
	"devices":      {},
	"metrics":      {},
	"details":      {},
	"segments":     {},
	"sport_type":   {},
	"tags":         {},
	"best_efforts": {},
	"running_form": {},
	"speed_smooth": {},

	"geo":         {},
	"summits":     {},
	"settlements": {},
	"forests":     {},
	"water":       {},
	"borders":     {},
	"surfaces":    {},
	"lifts":       {},

	"stops":      {},
	"ascents":    {},
	"intervals":  {},
	"auto_title": {},
}

func isValidRecomputeScope(scope string) bool {
	_, ok := validRecomputeScopes[scope]
	return ok
}

func parseRecomputeScopeValues(values []string) (map[string]bool, error) {
	if len(values) == 0 {
		return nil, nil
	}

	scope := make(map[string]bool, len(values))
	for _, value := range values {
		if !isValidRecomputeScope(value) {
			return nil, fmt.Errorf("invalid scope: %s", value)
		}
		scope[value] = true
	}
	return scope, nil
}

// geoLeafRecomputeScopes are the leaf scopes that read map data: the members
// of the "geo" group (buildRecomputeScopeFlags), stops included. Only they
// can change when the map data of an area changes.
var geoLeafRecomputeScopes = []string{"summits", "settlements", "forests", "water", "borders", "surfaces", "lifts", "stops"}

// expandRecomputeScopeLeaves returns the leaf scopes a scope set selects: an
// empty set selects every leaf of a full recompute (speed_smooth is never
// part of it), the "geo" group stands for its members.
func expandRecomputeScopeLeaves(scope map[string]bool) map[string]bool {
	out := map[string]bool{}
	if len(scope) == 0 {
		for s := range validRecomputeScopes {
			if s != "geo" && s != "speed_smooth" {
				out[s] = true
			}
		}
		return out
	}
	for s, on := range scope {
		if !on {
			continue
		}
		if s == "geo" {
			for _, leaf := range geoLeafRecomputeScopes {
				out[leaf] = true
			}
			continue
		}
		out[s] = true
	}
	return out
}

// geoRecomputeScope returns the leaf scopes of scope that read map data
// (expandRecomputeScopeLeaves intersected with geoLeafRecomputeScopes). The
// result is never empty-as-all: an empty map means that no scope of the set
// reads map data.
func geoRecomputeScope(scope map[string]bool) map[string]bool {
	leaves := expandRecomputeScopeLeaves(scope)
	out := map[string]bool{}
	for _, leaf := range geoLeafRecomputeScopes {
		if leaves[leaf] {
			out[leaf] = true
		}
	}
	return out
}

func buildRecomputeScopeFlags(scope map[string]bool) recomputeScopeFlags {
	allScope := len(scope) == 0
	geoAll := scope["geo"]

	flags := recomputeScopeFlags{
		allScope: allScope,

		doStreams:     allScope || scope["streams"],
		doSensors:     allScope || scope["sensors"],
		doDevices:     allScope || scope["devices"],
		doMetrics:     allScope || scope["metrics"],
		doSportType:   allScope || scope["sport_type"],
		doTags:        allScope || scope["tags"],
		doDetails:     allScope || scope["details"],
		doSegments:    allScope || scope["segments"],
		doBestEfforts: allScope || scope["best_efforts"],
		doRunningForm: allScope || scope["running_form"],
		doSpeedSmooth: scope["speed_smooth"],

		doSummits:     allScope || geoAll || scope["summits"],
		doSettlements: allScope || geoAll || scope["settlements"],
		doForests:     allScope || geoAll || scope["forests"],
		doWater:       allScope || geoAll || scope["water"],
		doBorders:     allScope || geoAll || scope["borders"],
		doSurfaces:    allScope || geoAll || scope["surfaces"],
		doLifts:       allScope || geoAll || scope["lifts"],

		doStops:     allScope || geoAll || scope["stops"],
		doAscents:   allScope || scope["ascents"],
		doIntervals: allScope || scope["intervals"],
		doAutoTitle: allScope || scope["auto_title"],
	}

	// Lifts need geo cleanup but are rebuilt by stream enrichment.
	flags.doGeoData = flags.doSummits || flags.doSettlements || flags.doForests ||
		flags.doWater || flags.doBorders || flags.doSurfaces
	flags.doGeo = flags.doGeoData || flags.doLifts
	flags.doStreamEnrichment = flags.doStops || flags.doAscents || flags.doIntervals || flags.doLifts
	// Tags consume the stored rule inputs unless another scope refreshes them.
	flags.doStage1 = flags.writesMetrics() || flags.replacesChildRows() || flags.doGeo

	return flags
}

func recomputeDevicesOnly(scope map[string]bool) bool {
	return len(scope) == 1 && scope["devices"]
}

// A sidecar can still refresh scalar fields for the requested scope. It has
// no recording device or child rows to replace, so leave those inputs alone.
func (f recomputeScopeFlags) forSidecar() recomputeScopeFlags {
	f.doDevices, f.doStreams, f.doSensors, f.doDetails = false, false, false, false
	return f
}

func (f recomputeScopeFlags) writesMetrics() bool {
	return f.doMetrics || f.doSportType
}

func (f recomputeScopeFlags) replacesChildRows() bool {
	return f.doStreams || f.doSensors || f.doDetails
}

func (f recomputeScopeFlags) rechecksTotals() bool {
	return f.writesMetrics() || f.replacesChildRows() || f.doSpeedSmooth
}

// Each stage publishes its own sources on success. Recorder availability
// depends on the parsed device and is handled when assigning it.
func (f recomputeScopeFlags) pendingRuleSources() []string {
	var pending []string
	add := func(selected bool, sources ...string) {
		if selected {
			pending = append(pending, sources...)
		}
	}
	add(f.doStage1, "stage1", "light")
	add(f.rechecksTotals(), "totals")
	add(f.doSensors, "sensors")
	add(f.doStops, "stops")
	add(f.doAscents, "ascents")
	add(f.doIntervals, "intervals")
	add(f.doSummits, "summits")
	add(f.doBorders, "borders")
	add(f.doSurfaces, "surfaces")
	add(f.doLifts, "lift")
	add(f.doGeoData, "geo")
	add(f.doSegments, "segments", "laps")
	add(f.allScope, "load", "weather")
	return pending
}

func (h *Handler) recomputeScopeUnavailableReason(ctx context.Context, scope map[string]bool) (string, string) {
	for _, key := range recomputeScopeRequiredCapabilities(scope) {
		if reason := h.featureNotAvailableReasonWithContext(ctx, key); reason != "" {
			return key, reason
		}
	}
	return "", ""
}

func recomputeScopeRequiredCapabilities(scope map[string]bool) []string {
	flags := buildRecomputeScopeFlags(scope)
	keys := make([]string, 0, 2)
	add := func(key string) {
		if slices.Contains(keys, key) {
			return
		}
		keys = append(keys, key)
	}
	if flags.doSummits || flags.doSettlements || flags.doForests || flags.doWater || flags.doBorders || flags.doStops {
		add(capabilities.KeyGeoPOIEnrichment)
	}
	if flags.doSurfaces {
		add(capabilities.KeySurfaceEnrichment)
	}
	return keys
}

func (f recomputeScopeFlags) autoTitleOnly() bool {
	return f.doAutoTitle && !f.doStage1 && !f.doStreamEnrichment && !f.doDevices &&
		!f.doTags && !f.doSegments && !f.doBestEfforts && !f.doRunningForm && !f.doSpeedSmooth
}
