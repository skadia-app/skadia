package geosearch

import (
	"context"
	"fmt"
	"testing"
	"time"
)

type fixedLocalSearcher struct{ res LocalResult }

func (f fixedLocalSearcher) SearchLocal(context.Context, SearchOptions) (LocalResult, error) {
	return f.res, nil
}

func TestSearchServiceReportsOnlineSuggestion(t *testing.T) {
	strong := []Result{{Name: "Example", Type: "street", match: matchExact}}
	for _, tc := range []struct {
		name          string
		enabled       bool
		local         LocalResult
		wantSuggested bool
	}{
		{"strong match", true, LocalResult{Results: strong, HasStrongMatch: true}, false},
		{"no strong match", true, LocalResult{}, true},
		{"address", true, LocalResult{Results: strong, HasStrongMatch: true, AddressDetected: true}, true},
		{"unresolved locality", true, LocalResult{Results: strong, HasStrongMatch: true, LocalityUnresolved: true}, true},
		{"online off", false, LocalResult{AddressDetected: true}, false},
	} {
		provider := &recordingForwardProvider{}
		svc := NewService(ServiceConfig{Local: fixedLocalSearcher{tc.local}, External: provider, OnlineEnabled: tc.enabled})
		res, err := svc.Search(context.Background(), SearchOptions{Query: "Example 4", Type: "all"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Online == nil || res.Online.Enabled != tc.enabled || res.Online.Suggested != tc.wantSuggested {
			t.Errorf("%s: online = %+v, want enabled %v suggested %v", tc.name, res.Online, tc.enabled, tc.wantSuggested)
		}
		if res.AddressDetected != tc.local.AddressDetected {
			t.Errorf("%s: address_detected = %v", tc.name, res.AddressDetected)
		}
		// The local search never asks the online service by itself.
		if provider.calls != 0 {
			t.Errorf("%s: %d online calls", tc.name, provider.calls)
		}
	}
}

// O4: nearby reference points and the same language share a cache entry;
// another language does not, and only an outgoing request uses quota.
func TestSearchServiceOnlineCacheKey(t *testing.T) {
	provider := &recordingForwardProvider{}
	quota := NewLimiter(10, time.Hour, fixedClock())
	svc := NewService(ServiceConfig{External: provider, Policy: ExternalPolicyAllowed, Cache: NewCache(time.Minute), Quota: quota})
	search := func(lat, lng float64, lang string) SearchResult {
		res, err := svc.Search(context.Background(), SearchOptions{
			Query: "Example 4", Type: "external", IncludeExternal: true, UserID: "u",
			Near: &Point{Lat: lat, Lng: lng}, Lang: lang, Limit: 5,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := search(48.137, 11.575, "de"); res.ExternalStatus != ExternalStatusAvailable {
		t.Fatalf("first = %s", res.ExternalStatus)
	}
	if res := search(48.12, 11.58, "de"); res.ExternalStatus != ExternalStatusCached {
		t.Fatalf("same rounded point = %s, want cached", res.ExternalStatus)
	}
	if res := search(48.137, 11.575, "en"); res.ExternalStatus != ExternalStatusAvailable {
		t.Fatalf("other language = %s, want a request", res.ExternalStatus)
	}
	if provider.calls != 2 {
		t.Fatalf("calls = %d, want 2", provider.calls)
	}
	if got := quota.Check("u").Remaining; got != 8 {
		t.Fatalf("remaining quota = %d, want 8 (cache hits are free)", got)
	}
}

func TestRoundOnlinePoint(t *testing.T) {
	if p := RoundOnlinePoint(Point{Lat: 48.137, Lng: -11.549}); p.Lat != 48.1 || p.Lng != -11.5 {
		t.Fatalf("rounded = %+v", p)
	}
}

// O7: the cache drops expired entries and keeps its bound.
func TestCacheBoundsEntries(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := NewCache(time.Minute)
	c.now = func() time.Time { return now }
	c.maxEntries = 3
	for i := range 3 {
		c.set(fmt.Sprint(i), []Result{{Name: fmt.Sprint(i)}})
		now = now.Add(time.Second)
	}
	c.set("3", nil)
	if len(c.entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(c.entries))
	}
	if _, ok := c.get("0"); ok {
		t.Fatal("oldest entry kept beyond the bound")
	}
	now = now.Add(2 * time.Minute)
	c.set("4", nil)
	if len(c.entries) != 1 {
		t.Fatalf("entries = %d, want only the new one after expiry", len(c.entries))
	}

	// Results are copied deeply, so a caller cannot change a cached area.
	c.set("area", []Result{{Name: "x", Area: &Area{Municipality: "Exampletown"}}})
	got, _ := c.get("area")
	got[0].Area.Municipality = "changed"
	again, _ := c.get("area")
	if again[0].Area.Municipality != "Exampletown" {
		t.Fatal("cached area changed through a returned result")
	}
}
