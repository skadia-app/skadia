package enrichment

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The tests below exercise the TTL-retry cache that replaces the previous
// sync.Once implementation (findings #2, #3, #5). The probe function is
// injected so the tests don't need a live pgxpool.

func TestCheckOsmBoundariesExists_FirstProbeErrorAllowsRetry(t *testing.T) {
	// Regression for #3 / #5:
	// Previously: first caller saw err -> sync.Once ran, flag stayed false,
	// every subsequent call returned false for the rest of the process.
	// Now: error must not pin the cache — the next caller must re-probe.
	resetOsmBoundariesCache()
	t.Cleanup(resetOsmBoundariesCache)

	var probeCalls atomic.Int32

	// First call: probe fails (simulating context cancellation mid-startup).
	got := checkOsmBoundariesExists(context.Background(), func(ctx context.Context) (bool, error) {
		probeCalls.Add(1)
		return false, errors.New("simulated cancel")
	})
	if got {
		t.Fatalf("first call on error: got %v, want false", got)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("first call: probeCalls = %d, want 1", probeCalls.Load())
	}

	// Second call: probe succeeds (the simulated outage is over).
	got = checkOsmBoundariesExists(context.Background(), func(ctx context.Context) (bool, error) {
		probeCalls.Add(1)
		return true, nil
	})
	if !got {
		t.Fatalf("second call after recovery: got false, want true")
	}
	if probeCalls.Load() != 2 {
		t.Fatalf("second call: probeCalls = %d, want 2 (retry expected after error)", probeCalls.Load())
	}
}

func TestCheckOsmBoundariesExists_PositiveResultCached(t *testing.T) {
	// A successful probe caches the answer; subsequent calls within the TTL
	// must NOT invoke the probe (expensive information_schema query).
	resetOsmBoundariesCache()
	t.Cleanup(resetOsmBoundariesCache)

	var probeCalls atomic.Int32
	probe := func(ctx context.Context) (bool, error) {
		probeCalls.Add(1)
		return true, nil
	}

	for i := range 5 {
		if !checkOsmBoundariesExists(context.Background(), probe) {
			t.Fatalf("iteration %d: got false, want true", i)
		}
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("probeCalls = %d, want 1 (TTL cache should suppress re-probes)", probeCalls.Load())
	}
}

func TestCheckOsmBoundariesExists_TTLExpiryForcesReprobe(t *testing.T) {
	// Regression for #2:
	// After a fresh OSM import, a previously-false answer must turn true
	// without restarting the process. We simulate TTL expiry by resetting
	// lastChecked to a time older than osmBoundariesTTL.
	resetOsmBoundariesCache()
	t.Cleanup(resetOsmBoundariesCache)

	var probeCalls atomic.Int32
	var exists atomic.Bool // controls what the probe returns

	probe := func(ctx context.Context) (bool, error) {
		probeCalls.Add(1)
		return exists.Load(), nil
	}

	// First probe: table not yet imported.
	if checkOsmBoundariesExists(context.Background(), probe) {
		t.Fatalf("pre-import probe: got true, want false")
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("first probe: calls=%d want 1", probeCalls.Load())
	}

	// OSM import runs in the background; table now exists.
	exists.Store(true)

	// Within TTL, the cached answer (false) is still returned.
	if checkOsmBoundariesExists(context.Background(), probe) {
		t.Fatalf("within TTL: got true, want cached false")
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("within TTL: calls=%d want 1", probeCalls.Load())
	}

	// Force TTL expiry.
	osmBoundariesCheck.mu.Lock()
	osmBoundariesCheck.lastChecked = time.Now().Add(-2 * osmBoundariesTTL)
	osmBoundariesCheck.mu.Unlock()

	// Next call must re-probe and learn that the table now exists.
	if !checkOsmBoundariesExists(context.Background(), probe) {
		t.Fatalf("after TTL expiry: got false, want true")
	}
	if probeCalls.Load() != 2 {
		t.Fatalf("after TTL expiry: calls=%d want 2", probeCalls.Load())
	}
}

func TestCheckOsmBoundariesExists_ConcurrentCallersDoNotStampede(t *testing.T) {
	// Under concurrency, only one probe should fire per TTL window.
	// sync.Once had this property too; the replacement must preserve it.
	resetOsmBoundariesCache()
	t.Cleanup(resetOsmBoundariesCache)

	var probeCalls atomic.Int32
	probe := func(ctx context.Context) (bool, error) {
		probeCalls.Add(1)
		// Simulate a slow information_schema query.
		time.Sleep(5 * time.Millisecond)
		return true, nil
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if !checkOsmBoundariesExists(context.Background(), probe) {
				t.Errorf("concurrent call: got false, want true")
			}
		})
	}
	wg.Wait()

	if probeCalls.Load() != 1 {
		t.Fatalf("concurrent probeCalls = %d, want 1 (stampede guard failed)", probeCalls.Load())
	}
}

func TestBorderAdminLevels_IncludeCountryAndRegionalBoundaries(t *testing.T) {
	got := borderCrossingAdminLevels()
	want := []int32{2, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("borderCrossingAdminLevels = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("borderCrossingAdminLevels = %v, want %v", got, want)
		}
	}
}

func TestNeedsExternalGeocode(t *testing.T) {
	tests := []struct {
		name  string
		local *GeoResult
		want  bool
	}{
		{"no local result", nil, true},
		{"country only", &GeoResult{Country: "Testland", CountryCode: "TL"}, true},
		{"city without country code", &GeoResult{City: "Town", Country: "Testland"}, true},
		{"city and country code", &GeoResult{City: "Town", Country: "Testland", CountryCode: "TL"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := needsExternalGeocode(tc.local); got != tc.want {
				t.Fatalf("needsExternalGeocode() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMergeGeoResults(t *testing.T) {
	tests := []struct {
		name            string
		local, fallback *GeoResult
		want            GeoResult
	}{
		{
			name:     "no local result takes the fallback",
			fallback: &GeoResult{City: "Town", Country: "Italien", CountryCode: "IT"},
			want:     GeoResult{City: "Town", Country: "Italien", CountryCode: "IT"},
		},
		{
			name:     "local values win, gaps are filled",
			local:    &GeoResult{Country: "Italia", CountryCode: "IT"},
			fallback: &GeoResult{City: "Town", State: "Region", Country: "Italien", CountryCode: "IT"},
			want:     GeoResult{City: "Town", State: "Region", Country: "Italia", CountryCode: "IT"},
		},
		{
			name:     "code for a matching local country name",
			local:    &GeoResult{City: "Città", Country: "San Marino"},
			fallback: &GeoResult{City: "Città", Country: "San Marino", CountryCode: "sm"},
			want:     GeoResult{City: "Città", Country: "San Marino", CountryCode: "SM"},
		},
		{
			name:     "code matching the local name in another language",
			local:    &GeoResult{City: "Ort", Country: "Schweiz/Suisse/Svizzera/Svizra"},
			fallback: &GeoResult{City: "Ort", Country: "Switzerland", CountryCode: "CH"},
			want:     GeoResult{City: "Ort", Country: "Schweiz/Suisse/Svizzera/Svizra", CountryCode: "CH"},
		},
		{
			name:     "code of another country is not mixed in",
			local:    &GeoResult{City: "Ort", Country: "Deutschland"},
			fallback: &GeoResult{City: "Ort", Country: "Österreich", CountryCode: "AT"},
			want:     GeoResult{City: "Ort", Country: "Deutschland"},
		},
		{
			name:     "places of another country are not mixed in",
			local:    &GeoResult{Country: "Deutschland", CountryCode: "DE"},
			fallback: &GeoResult{City: "Ort", State: "Land", Country: "Österreich", CountryCode: "AT"},
			want:     GeoResult{Country: "Deutschland", CountryCode: "DE"},
		},
		{
			name:     "places of another country are not mixed in without a local code",
			local:    &GeoResult{Country: "Deutschland"},
			fallback: &GeoResult{City: "Ort", State: "Land", Country: "Österreich", CountryCode: "AT"},
			want:     GeoResult{Country: "Deutschland"},
		},
		{
			name:     "fallback without a country fills the gaps",
			local:    &GeoResult{Country: "Deutschland", CountryCode: "DE"},
			fallback: &GeoResult{City: "Ort", State: "Land"},
			want:     GeoResult{City: "Ort", State: "Land", Country: "Deutschland", CountryCode: "DE"},
		},
		{
			name:     "no local country takes a fallback with a city as a whole",
			local:    &GeoResult{City: "Ort", State: "Land"},
			fallback: &GeoResult{City: "Town", State: "Region", Country: "Österreich", CountryCode: "AT"},
			want:     GeoResult{City: "Town", State: "Region", Country: "Österreich", CountryCode: "AT"},
		},
		{
			name:     "no local country takes name and code together",
			local:    &GeoResult{City: "Ort"},
			fallback: &GeoResult{Country: "Österreich", CountryCode: "AT"},
			want:     GeoResult{City: "Ort", Country: "Österreich", CountryCode: "AT"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeGeoResults(tc.local, tc.fallback); *got != tc.want {
				t.Fatalf("mergeGeoResults() = %+v, want %+v", *got, tc.want)
			}
		})
	}
}
