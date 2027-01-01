package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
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

// The names of the start and the end can come from an online service, so a
// full recompute looks them up without map data too.
func (f recomputeScopeFlags) refreshesPlaceNames() bool {
	return f.doGeoData || f.allScope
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
	add(f.refreshesPlaceNames(), "geo")
	add(f.doSegments, "segments", "laps")
	add(f.allScope, "load", "weather")
	return pending
}

// recomputePlan is the work a recompute does on this server. A request or run
// decides it once (planRecompute) and passes it on, so what it does and what it
// reports as left out cannot differ.
type recomputePlan struct {
	// scope as requested; empty means everything.
	scope map[string]bool
	flags recomputeScopeFlags
	// noMapData: the server has no map data. No result that needs it is
	// calculated then, whatever the scope, and results of an earlier course of
	// the track are removed (recompute_map_data.go). It stays false if the check
	// failed, so that nothing is removed on a guess.
	noMapData bool
	// leftOut names the leaf scopes, sorted, that a recompute of everything
	// leaves out because the server cannot serve their feature.
	leftOut []string
}

// leftOutFor returns what the plan leaves out for a recording: without
// positions there is nothing to look up on a map.
func (p recomputePlan) leftOutFor(hasGPS bool) []string {
	if !hasGPS {
		return nil
	}
	return p.leftOut
}

// planRecompute is the one place that says what a scope means on this server.
// Without a named scope it is everything the server can serve: a missing
// feature leaves out its parts and never refuses the recompute. A named scope
// is taken as named and refused (*featureUnavailableError) when it needs a
// feature the server cannot serve. A failed check of the map data refuses every
// recompute that would calculate something from the answer; any other one leaves
// the stored map results alone.
func (h *Handler) planRecompute(ctx context.Context, scope map[string]bool) (recomputePlan, error) {
	caps := h.detectCapabilitiesForGate(ctx)
	flags := buildRecomputeScopeFlags(scope)
	mapData, err := mapDataIn(caps)
	if err != nil && (flags.allScope || flags.doLifts) { // named map results are refused below
		return recomputePlan{}, err
	}
	plan := recomputePlan{scope: scope, flags: flags, noMapData: err == nil && !mapData}
	if len(scope) > 0 {
		if key, reason := scopeUnavailableReason(caps, scope); key != "" {
			return recomputePlan{}, &featureUnavailableError{key, reason}
		}
		return plan, nil
	}
	leaves := expandRecomputeScopeLeaves(nil)
	for leaf := range leaves {
		if key, _ := scopeUnavailableReason(caps, map[string]bool{leaf: true}); key != "" {
			plan.leftOut = append(plan.leftOut, leaf)
		}
	}
	slices.Sort(plan.leftOut)
	for _, leaf := range plan.leftOut {
		delete(leaves, leaf)
	}
	plan.flags = buildRecomputeScopeFlags(leaves)
	plan.flags.allScope = true
	return plan, nil
}

// featureUnavailableError refuses work that needs a feature the server cannot
// serve. reason is one of the capabilities.Reason constants.
type featureUnavailableError struct{ key, reason string }

func (e *featureUnavailableError) Error() string {
	return fmt.Sprintf("feature %s unavailable: %s", e.key, e.reason)
}

// writeRecomputePlanError answers an error of planRecompute.
func writeRecomputePlanError(w http.ResponseWriter, r *http.Request, err error) {
	if e, ok := errors.AsType[*featureUnavailableError](err); ok {
		writeFeatureUnavailable(w, r, e.key, e.reason)
		return
	}
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", publicerr.Text(err), r.URL.Path)
}

// scopeUnavailableReason returns the feature a named scope needs and caps lack,
// with the reason.
func scopeUnavailableReason(caps capabilities.Capabilities, scope map[string]bool) (key, reason string) {
	for _, key := range recomputeScopeRequiredCapabilities(scope) {
		if reason := notAvailableReason(caps, key); reason != "" {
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
