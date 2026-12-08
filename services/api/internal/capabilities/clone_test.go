package capabilities

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"sync"
	"testing"
)

// TestDetectReturnsIndependentCopies guards the package-level Detect cache:
// a caller that mutates its result must neither affect other callers nor the
// cached entry served to later callers.
func TestDetectReturnsIndependentCopies(t *testing.T) {
	InvalidateCache()
	t.Cleanup(InvalidateCache)
	input := DetectInput{DeploymentProfile: "full"}
	ctx := context.Background()

	first := Detect(ctx, nil, input)
	original, ok := first.Features[KeyBadRouter]
	if !ok {
		t.Fatalf("feature %q missing from detected capabilities", KeyBadRouter)
	}
	first.Features[KeyBadRouter] = FeatureState{Configured: true, Available: !original.Available, Reason: "mutated by caller"}
	delete(first.Features, KeyRouting)

	second := Detect(ctx, nil, input)
	if got := second.Features[KeyBadRouter]; got != original {
		t.Fatalf("cached %q = %+v after caller mutation, want %+v", KeyBadRouter, got, original)
	}
	if _, ok := second.Features[KeyRouting]; !ok {
		t.Fatalf("cached %q was deleted by a caller mutation", KeyRouting)
	}
}

// TestDetectConcurrentCallersMayMutateResult reproduces the shape of the
// capability gate: many goroutines detect, override feature states, and
// re-derive the legacy booleans, while others read and serialize their copy.
// Run with -race.
func TestDetectConcurrentCallersMayMutateResult(t *testing.T) {
	InvalidateCache()
	t.Cleanup(InvalidateCache)
	input := DetectInput{DeploymentProfile: "full"}
	ctx := context.Background()
	// Prime the cache so every goroutine below hits the cached entry.
	_ = Detect(ctx, nil, input)

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 200 {
				caps := Detect(ctx, nil, input)
				for _, key := range []string{KeyBadRouter, KeyRouting, KeyIsochrone} {
					state := caps.Features[key]
					state.Available = true
					state.Reason = ""
					caps.Features[key] = state
				}
				caps.ApplyLegacyBooleans()
			}
		})
		wg.Go(func() {
			for range 200 {
				caps := Detect(ctx, nil, input)
				_ = caps.FeatureEnabled(KeyRouting)
				if _, err := json.Marshal(caps); err != nil {
					t.Errorf("marshal capabilities: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestCloneCopiesFeatureMap(t *testing.T) {
	src := BuildFromRuntime(DetectInput{DeploymentProfile: "full"}, RuntimeProbeState{})
	want := maps.Clone(src.Features)
	dst := src.Clone()
	if !maps.Equal(dst.Features, src.Features) {
		t.Fatalf("clone features = %v, want %v", dst.Features, src.Features)
	}

	dst.Features[KeyRouting] = FeatureState{Configured: true, Available: true, Reason: "clone-only"}
	dst.Features["clone-only"] = FeatureState{}
	delete(dst.Features, KeyBadRouter)

	if !maps.Equal(src.Features, want) {
		t.Fatalf("mutating the clone changed the source: got %v, want %v", src.Features, want)
	}

	var empty Capabilities
	if got := empty.Clone(); got.Features != nil {
		t.Fatalf("clone of nil feature map = %v, want nil", got.Features)
	}
}

// TestCloneCoversAllReferenceFields fails when Capabilities or FeatureState
// gains a field that would be shared between a clone and its source. Extend
// Clone (and the allow-list below) before adding such a field.
func TestCloneCoversAllReferenceFields(t *testing.T) {
	handledByClone := map[string]bool{
		"Capabilities.Features":       true, // maps.Clone; FeatureState values are copied
		"Capabilities.GeodataVersion": true, // the value is copied
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[Capabilities](), reflect.TypeFor[FeatureState]()} {
		for i := range typ.NumField() {
			field := typ.Field(i)
			name := typ.Name() + "." + field.Name
			// Nested structs and arrays are flagged conservatively: they may
			// carry references and need an explicit review.
			switch field.Type.Kind() {
			case reflect.Map, reflect.Slice, reflect.Pointer, reflect.Interface,
				reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Array, reflect.Struct:
				if !handledByClone[name] {
					t.Errorf("%s has reference-like kind %s that Clone does not deep-copy", name, field.Type.Kind())
				}
			}
		}
	}
	features, ok := reflect.TypeFor[Capabilities]().FieldByName("Features")
	if !ok || features.Type.Elem() != reflect.TypeFor[FeatureState]() {
		t.Fatal("Capabilities.Features must stay a map of FeatureState values for maps.Clone to be a deep copy")
	}
}

// TestDetectCachesPoolAndNoPoolResultsSeparately guards against a detection
// without database probes (which reports DEM and surface data as missing)
// being served to callers that do probe the database.
func TestDetectCachesPoolAndNoPoolResultsSeparately(t *testing.T) {
	InvalidateCache()
	t.Cleanup(InvalidateCache)
	input := DetectInput{DeploymentProfile: "full"}.normalized()
	if detectCacheKey(input, true) == detectCacheKey(input, false) {
		t.Fatal("cache key does not distinguish detection with and without database probes")
	}

	_ = Detect(context.Background(), nil, input)

	cacheMu.Lock()
	_, noPool := cache[detectCacheKey(input, false)]
	_, withPool := cache[detectCacheKey(input, true)]
	cacheMu.Unlock()
	if !noPool {
		t.Fatal("detection without a pool was not cached under its own key")
	}
	if withPool {
		t.Fatal("detection without a pool populated the cache entry used by pool-backed callers")
	}
}

func TestApplyLoadedRouterMarksConfiguredRoutingFeaturesAvailable(t *testing.T) {
	full := BuildFromRuntime(DetectInput{DeploymentProfile: "full"}, RuntimeProbeState{})
	if full.FeatureEnabled(KeyBadRouter) || full.BadRouter {
		t.Fatalf("fixture: %q unexpectedly available before override", KeyBadRouter)
	}
	full.ApplyLoadedRouter()
	for _, key := range loadedRouterFeatureKeys {
		state := full.Features[key]
		if !state.Configured {
			continue
		}
		if !state.Available || state.Reason != "" {
			t.Fatalf("%q = %+v after override, want available without reason", key, state)
		}
	}
	if !full.BadRouter || !full.Routing {
		t.Fatalf("legacy booleans not re-derived: badrouter=%v routing=%v", full.BadRouter, full.Routing)
	}

	core := BuildFromRuntime(DetectInput{DeploymentProfile: "core"}, RuntimeProbeState{})
	before := maps.Clone(core.Features)
	core.ApplyLoadedRouter()
	for _, key := range loadedRouterFeatureKeys {
		if before[key].Configured {
			continue
		}
		if core.Features[key] != before[key] {
			t.Fatalf("unconfigured %q changed by override: %+v -> %+v", key, before[key], core.Features[key])
		}
	}
}
