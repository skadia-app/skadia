package handler

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
)

func TestBuildRecomputeScopeFlagsStreamModulesAreStandalone(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"ascents", "stops", "intervals"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}

	flags := buildRecomputeScopeFlags(scope)
	if !flags.doAscents || !flags.doStops || !flags.doIntervals {
		t.Fatalf("stream flags not enabled: %+v", flags)
	}
	if !flags.doStreamEnrichment {
		t.Fatalf("doStreamEnrichment = false, want true")
	}
	if flags.doGeo {
		t.Fatalf("stream-only scopes must not enable geo: %+v", flags)
	}
	if flags.doStage1 {
		t.Fatalf("stream-only scopes must not trigger Stage1: %+v", flags)
	}
}

func TestBuildRecomputeScopeFlagsTagsUseStoredInputs(t *testing.T) {
	for _, tc := range []struct {
		scopes []string
		stage1 bool
	}{
		{[]string{"tags"}, false},
		{[]string{"tags", "ascents"}, false},
		{[]string{"tags", "metrics"}, true},
		{[]string{"tags", "lifts"}, true},
	} {
		scope, err := parseRecomputeScopeValues(tc.scopes)
		if err != nil {
			t.Fatal(err)
		}
		flags := buildRecomputeScopeFlags(scope)
		if !flags.doTags || flags.doStage1 != tc.stage1 {
			t.Errorf("scopes %v: tags = %t, stage 1 = %t, want true, %t", tc.scopes, flags.doTags, flags.doStage1, tc.stage1)
		}
	}
}

func TestBuildRecomputeScopeFlagsSettlementsAndBordersAreSeparate(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"settlements"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags := buildRecomputeScopeFlags(scope)
	if !flags.doSettlements {
		t.Fatalf("doSettlements = false, want true")
	}
	if flags.doBorders {
		t.Fatalf("doBorders = true, want false for settlements-only")
	}

	scope, err = parseRecomputeScopeValues([]string{"borders"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags = buildRecomputeScopeFlags(scope)
	if flags.doSettlements {
		t.Fatalf("doSettlements = true, want false for borders-only")
	}
	if !flags.doBorders {
		t.Fatalf("doBorders = false, want true")
	}
}

func TestBuildRecomputeScopeFlagsGeoKeepsLegacyCoverage(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"geo"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags := buildRecomputeScopeFlags(scope)

	if !flags.doGeo || !flags.doSummits || !flags.doSettlements || !flags.doForests ||
		!flags.doWater || !flags.doBorders || !flags.doSurfaces || !flags.doLifts {
		t.Fatalf("legacy geo did not enable every geo submodule: %+v", flags)
	}
	if !flags.doStops || !flags.doStreamEnrichment {
		t.Fatalf("legacy geo must still recompute stops: %+v", flags)
	}
}

// Lift cleanup retires active efforts. Stream enrichment must rebuild them
// even when lifts are the only requested scope.
func TestBuildRecomputeScopeFlagsLiftsOnlyTriggersStreamEnrichment(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"lifts"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags := buildRecomputeScopeFlags(scope)
	if !flags.doLifts {
		t.Fatalf("doLifts = false, want true")
	}
	if !flags.doStreamEnrichment {
		t.Fatalf("doStreamEnrichment = false, want true (lifts run via RunStreamEnrichment)")
	}
	if flags.doStops || flags.doAscents || flags.doIntervals {
		t.Fatalf("lifts-only must not enable other stream modules: %+v", flags)
	}
}

// scope=["lifts","stops"] must run stream enrichment exactly once (the gate
// is doStreamEnrichment, not the count). Both module flags must be set so
// RunStreamEnrichment processes both in the same pass.
func TestBuildRecomputeScopeFlagsLiftsAndStopsCombined(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"lifts", "stops"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags := buildRecomputeScopeFlags(scope)
	if !flags.doLifts || !flags.doStops {
		t.Fatalf("doLifts/doStops not both enabled: %+v", flags)
	}
	if !flags.doStreamEnrichment {
		t.Fatalf("doStreamEnrichment = false, want true")
	}
}

func TestBuildRecomputeScopeFlagsAutoTitleOnlyDoesNotRequestReparseWork(t *testing.T) {
	scope, err := parseRecomputeScopeValues([]string{"auto_title"})
	if err != nil {
		t.Fatalf("parseRecomputeScopeValues: %v", err)
	}
	flags := buildRecomputeScopeFlags(scope)
	if !flags.doAutoTitle {
		t.Fatalf("doAutoTitle = false, want true")
	}
	if flags.doStage1 || flags.doStreams || flags.doMetrics || flags.doGeo || flags.doTags {
		t.Fatalf("auto_title-only must not request file-backed recompute work: %+v", flags)
	}
	if !flags.autoTitleOnly() {
		t.Fatalf("autoTitleOnly = false, want true")
	}
}

func TestBuildRecomputeScopeFlagsAllScopeIncludesAutoTitle(t *testing.T) {
	flags := buildRecomputeScopeFlags(nil)
	if !flags.allScope || !flags.doAutoTitle {
		t.Fatalf("all-scope must include auto-title recompute: %+v", flags)
	}
	if flags.autoTitleOnly() {
		t.Fatalf("all-scope must not be treated as auto-title-only: %+v", flags)
	}
}

func TestParseRecomputeScopeValuesRejectsUnknownScopes(t *testing.T) {
	if _, err := parseRecomputeScopeValues([]string{"bogus"}); err == nil {
		t.Fatal("parseRecomputeScopeValues accepted unknown scope")
	}
}

func TestRecomputeScopeUnavailableReason_CoreBlocksFullOnlyScopes(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}

	for _, tc := range []struct {
		name  string
		scope []string
		want  string
	}{
		{name: "geo", scope: []string{"geo"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "summits", scope: []string{"summits"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "forests", scope: []string{"forests"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "water", scope: []string{"water"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "settlements", scope: []string{"settlements"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "borders", scope: []string{"borders"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "stops", scope: []string{"stops"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "surfaces", scope: []string{"surfaces"}, want: capabilities.KeySurfaceEnrichment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, err := parseRecomputeScopeValues(tc.scope)
			if err != nil {
				t.Fatalf("parseRecomputeScopeValues: %v", err)
			}
			key, reason := scopeUnavailableReason(h.RuntimeCapabilities(t.Context()), scope)
			if key != tc.want || reason != capabilities.ReasonCoreProfile {
				t.Fatalf("unavailable = (%q,%q), want (%q,%q)", key, reason, tc.want, capabilities.ReasonCoreProfile)
			}
		})
	}
}

func TestRecomputeScopeUnavailableReason_CoreAllowsSafeScopes(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "core"}}

	for _, scopeValues := range [][]string{
		{"auto_title"},
		{"ascents"},
		{"intervals"},
		{"lifts"},
		{"ascents", "intervals", "lifts"},
	} {
		scope, err := parseRecomputeScopeValues(scopeValues)
		if err != nil {
			t.Fatalf("parseRecomputeScopeValues(%v): %v", scopeValues, err)
		}
		if key, reason := scopeUnavailableReason(h.RuntimeCapabilities(t.Context()), scope); key != "" || reason != "" {
			t.Fatalf("scope %v unavailable = (%q,%q), want allowed", scopeValues, key, reason)
		}
	}
}

func TestRecomputeScopeUnavailableReason_FullBlocksUnavailableGeodataScopes(t *testing.T) {
	h := &Handler{Config: &HandlerConfig{DeploymentProfile: "full"}}

	for _, tc := range []struct {
		name  string
		scope []string
		want  string
	}{
		{name: "geo", scope: []string{"geo"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "stops", scope: []string{"stops"}, want: capabilities.KeyGeoPOIEnrichment},
		{name: "surfaces", scope: []string{"surfaces"}, want: capabilities.KeySurfaceEnrichment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, err := parseRecomputeScopeValues(tc.scope)
			if err != nil {
				t.Fatalf("parseRecomputeScopeValues: %v", err)
			}
			key, reason := scopeUnavailableReason(h.RuntimeCapabilities(t.Context()), scope)
			if key != tc.want || reason != capabilities.ReasonMissingArtifacts {
				t.Fatalf("unavailable = (%q,%q), want (%q,%q)", key, reason, tc.want, capabilities.ReasonMissingArtifacts)
			}
		})
	}
}

// Without a named scope a recompute does everything the server can serve: only
// the parts without their feature are left out, and what belongs to a full
// recompute alone (weather, load, place names) still runs. A named scope is
// refused instead.
func TestPlanRecompute(t *testing.T) {
	for _, profile := range []string{"core", "full"} {
		t.Run(profile, func(t *testing.T) {
			h := &Handler{Config: &HandlerConfig{DeploymentProfile: profile}}
			plan := planForTest(t, h, nil)
			want := buildRecomputeScopeFlags(nil)
			want.doSummits, want.doSettlements, want.doForests, want.doWater, want.doBorders = false, false, false, false, false
			want.doSurfaces, want.doStops, want.doGeoData = false, false, false
			if plan.flags != want || !plan.noMapData {
				t.Fatalf("plan = %+v, want the flags %+v without map data", plan, want)
			}
			if got := plan.leftOutFor(true); !slices.Equal(got, mapDataScopes) {
				t.Fatalf("left out = %v, want %v", got, mapDataScopes)
			}
			if got := plan.leftOutFor(false); got != nil {
				t.Fatalf("left out without GPS = %v, want nothing", got)
			}
			if pending := plan.flags.pendingRuleSources(); !slices.Contains(pending, "geo") || !slices.Contains(pending, "weather") ||
				slices.Contains(pending, "summits") || slices.Contains(pending, "stops") {
				t.Fatalf("pending rule sources = %v", pending)
			}

			if _, err := h.planRecompute(t.Context(), map[string]bool{"streams": true, "surfaces": true}); err == nil {
				t.Fatal("a named scope without its feature is accepted")
			}
			if got := planForTest(t, h, map[string]bool{"streams": true}).leftOutFor(true); got != nil {
				t.Fatalf("a named scope leaves out %v", got)
			}
		})
	}
}

// planForTest plans a recompute with the given scope on the server of h.
func planForTest(t *testing.T, h *Handler, scope map[string]bool) recomputePlan {
	t.Helper()
	plan, err := h.planRecompute(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestGoNativeModulesAreCoveredByRecomputeScopes(t *testing.T) {
	for module := range enrichment.GoNativeModules {
		if !isValidRecomputeScope(module) {
			t.Fatalf("Go-native module %q is missing from recompute scope validation", module)
		}
	}
}

func TestGeoRecomputeScopeIntersectsLeaves(t *testing.T) {
	allGeo := []string{"borders", "forests", "lifts", "settlements", "stops", "summits", "surfaces", "water"}
	for _, tc := range []struct {
		name  string
		scope []string
		want  []string
	}{
		{name: "empty selects every geo leaf", scope: nil, want: allGeo},
		{name: "geo group expands", scope: []string{"geo"}, want: allGeo},
		{name: "non-geo only", scope: []string{"streams"}, want: nil},
		{name: "speed_smooth only", scope: []string{"speed_smooth"}, want: nil},
		{name: "mixed keeps geo leaves", scope: []string{"summits", "streams", "stops"}, want: []string{"stops", "summits"}},
		{name: "group and leaf", scope: []string{"geo", "lifts", "metrics"}, want: allGeo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope, err := parseRecomputeScopeValues(tc.scope)
			if err != nil {
				t.Fatalf("parseRecomputeScopeValues: %v", err)
			}
			got := geoRecomputeScope(scope)
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if strings.Join(keys, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("geoRecomputeScope(%v) = %v, want %v", tc.scope, keys, tc.want)
			}
		})
	}
}

func TestExpandRecomputeScopeLeavesAll(t *testing.T) {
	leaves := expandRecomputeScopeLeaves(nil)
	if leaves["geo"] || leaves["speed_smooth"] {
		t.Fatalf("leaves of a full recompute contain a group or speed_smooth: %v", leaves)
	}
	if len(leaves) != len(validRecomputeScopes)-2 {
		t.Fatalf("leaves = %d, want %d", len(leaves), len(validRecomputeScopes)-2)
	}
	// The geo leaves select exactly the work of the geo group.
	geo := map[string]bool{}
	for _, leaf := range geoLeafRecomputeScopes {
		geo[leaf] = true
	}
	got, want := buildRecomputeScopeFlags(geo), buildRecomputeScopeFlags(map[string]bool{"geo": true})
	if got != want {
		t.Fatalf("geo leaves flags = %+v, want geo group flags %+v", got, want)
	}
}
