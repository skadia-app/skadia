package handler

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/systemstatus"
)

// TestDetectCapabilitiesForGateConcurrent exercises the capability gate from
// many goroutines, as background jobs (for example bulk recompute workers) and
// concurrent requests do. The gate overrides routing feature states on its
// result; that must never touch state shared with other callers. Run with -race.
func TestDetectCapabilitiesForGateConcurrent(t *testing.T) {
	setup := newTestRoutingHandler(t)
	h := setup.Handler
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	ctx := context.Background()

	// The fixture's tile directory is not where runtime detection looks, so
	// raw detection reports BadRouter unavailable while the loaded router lets
	// the gate override it. This also primes the cache for the goroutines.
	gate := h.detectCapabilitiesForGate(ctx)
	if !gate.Features[capabilities.KeyBadRouter].Available {
		t.Fatalf("gate %q = %+v, want available via loaded router", capabilities.KeyBadRouter, gate.Features[capabilities.KeyBadRouter])
	}
	raw := capabilities.Detect(ctx, nil, h.detectInputForGate())
	if raw.Features[capabilities.KeyBadRouter].Available {
		t.Fatalf("cached detection %q = %+v after gate call, want the gate override kept out of the cache", capabilities.KeyBadRouter, raw.Features[capabilities.KeyBadRouter])
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				caps := h.detectCapabilitiesForGate(ctx)
				_ = caps.FeatureEnabled(capabilities.KeyRouting)
			}
		})
		wg.Go(func() {
			for range 100 {
				_ = h.featureNotAvailableReasonWithContext(ctx, capabilities.KeyBadRouter)
			}
		})
		wg.Go(func() {
			for range 100 {
				caps := capabilities.Detect(ctx, nil, h.detectInputForGate())
				if _, err := json.Marshal(caps); err != nil {
					t.Errorf("marshal capabilities: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestRuntimeCapabilitiesAgreeAcrossGateAndStatus checks that the capability
// gate, system status and the exported runtime view report the same routing
// availability when a unified router is loaded.
func TestRuntimeCapabilitiesAgreeAcrossGateAndStatus(t *testing.T) {
	setup := newTestRoutingHandler(t)
	h := setup.Handler
	capabilities.InvalidateCache()
	t.Cleanup(capabilities.InvalidateCache)
	ctx := context.Background()

	gate := h.detectCapabilitiesForGate(ctx)
	status := h.capabilitiesForStatus(ctx)
	runtime := h.RuntimeCapabilities(ctx)
	for _, key := range []string{
		capabilities.KeyBadRouter,
		capabilities.KeyRouting,
		capabilities.KeyRoutingTiles,
		capabilities.KeyIsochrone,
		capabilities.KeyRouteSuggestion,
	} {
		if status.Features[key] != gate.Features[key] || runtime.Features[key] != gate.Features[key] {
			t.Fatalf("%q disagrees: gate=%+v status=%+v runtime=%+v", key, gate.Features[key], status.Features[key], runtime.Features[key])
		}
	}
	if !status.Features[capabilities.KeyBadRouter].Available {
		t.Fatalf("status %q = %+v, want available via loaded router", capabilities.KeyBadRouter, status.Features[capabilities.KeyBadRouter])
	}
	matrix := systemstatus.FeatureMatrixFromCapabilities(status)
	if got := matrix[capabilities.KeyBadRouter].State; got != systemstatus.StatusOK {
		t.Fatalf("feature matrix %q state = %q, want %q", capabilities.KeyBadRouter, got, systemstatus.StatusOK)
	}
}
