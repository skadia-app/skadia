package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestTokenStore(limits expiringTokenStoreLimits[string]) (*expiringTokenStore[string], *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	store := newExpiringTokenStore(limits)
	store.now = clock.Now
	return store, clock
}

func TestExpiringTokenStorePrunesExpiredEntriesOnWrite(t *testing.T) {
	store, clock := newTestTokenStore(expiringTokenStoreLimits[string]{TTL: time.Minute, MaxEntries: 100})
	store.Store("old-1", "u1", "a")
	store.Store("old-2", "u2", "b")
	clock.Advance(30 * time.Second)
	store.Store("fresh", "u1", "c")
	clock.Advance(31 * time.Second)

	// Nothing is pruned without a write.
	if got := store.Len(); got != 3 {
		t.Fatalf("Len before write = %d, want 3", got)
	}
	store.Store("new", "u3", "d")
	if got := store.Len(); got != 2 {
		t.Fatalf("Len after write = %d, want 2", got)
	}
	for _, key := range []string{"old-1", "old-2"} {
		if _, ok := store.Load(key); ok {
			t.Fatalf("%s still stored after its lifetime", key)
		}
	}
	for _, key := range []string{"fresh", "new"} {
		if _, ok := store.Load(key); !ok {
			t.Fatalf("%s pruned before its lifetime", key)
		}
	}
	if got := store.OwnerLen("u2"); got != 0 {
		t.Fatalf("OwnerLen(u2) = %d after its only entry expired, want 0", got)
	}
}

func TestExpiringTokenStoreEvictsOldestAtCapacity(t *testing.T) {
	store, clock := newTestTokenStore(expiringTokenStoreLimits[string]{TTL: time.Hour, MaxEntries: 3})
	for i := range 5 {
		store.Store("k"+strconv.Itoa(i), "u"+strconv.Itoa(i), "v")
		clock.Advance(time.Second)
	}
	if got := store.Len(); got != 3 {
		t.Fatalf("Len = %d, want 3", got)
	}
	for i, want := range []bool{false, false, true, true, true} {
		if _, ok := store.Load("k" + strconv.Itoa(i)); ok != want {
			t.Fatalf("k%d stored = %v, want %v", i, ok, want)
		}
	}
}

func TestExpiringTokenStorePerOwnerCapEvictsThatOwnersOldest(t *testing.T) {
	store, clock := newTestTokenStore(expiringTokenStoreLimits[string]{TTL: time.Hour, MaxEntries: 100, MaxPerOwner: 2})
	store.Store("other-1", "other", "x")
	clock.Advance(time.Second)
	for i := range 5 {
		store.Store("busy-"+strconv.Itoa(i), "busy", "v")
		clock.Advance(time.Second)
	}
	if got := store.OwnerLen("busy"); got != 2 {
		t.Fatalf("OwnerLen(busy) = %d, want 2", got)
	}
	for i, want := range []bool{false, false, false, true, true} {
		if _, ok := store.Load("busy-" + strconv.Itoa(i)); ok != want {
			t.Fatalf("busy-%d stored = %v, want %v", i, ok, want)
		}
	}
	// The other owner's older entry is untouched by the busy owner.
	if _, ok := store.Load("other-1"); !ok {
		t.Fatal("another owner's entry was evicted by the per-owner cap")
	}
}

func TestExpiringTokenStoreByteBudget(t *testing.T) {
	store, clock := newTestTokenStore(expiringTokenStoreLimits[string]{
		TTL: time.Hour, MaxEntries: 100, MaxBytes: 10,
		SizeOf: func(v string) int64 { return int64(len(v)) },
	})
	store.Store("a", "u1", "1234")
	clock.Advance(time.Second)
	store.Store("b", "u2", "1234")
	clock.Advance(time.Second)
	if got := store.Bytes(); got != 8 {
		t.Fatalf("Bytes = %d, want 8", got)
	}
	store.Store("c", "u3", "12345")
	if _, ok := store.Load("a"); ok {
		t.Fatal("oldest entry kept although the byte budget was exceeded")
	}
	if got := store.Bytes(); got != 9 {
		t.Fatalf("Bytes = %d, want 9", got)
	}
	// Replacing a key releases the old value's bytes first.
	store.Store("c", "u3", "1")
	if got := store.Bytes(); got != 5 {
		t.Fatalf("Bytes after replace = %d, want 5", got)
	}
	// A single value above the budget is still stored, alone.
	store.Store("huge", "u4", strings.Repeat("x", 20))
	if got, n := store.Bytes(), store.Len(); got != 20 || n != 1 {
		t.Fatalf("after oversized value Bytes/Len = %d/%d, want 20/1", got, n)
	}
	store.Delete("huge")
	if got := store.Bytes(); got != 0 {
		t.Fatalf("Bytes after delete = %d, want 0", got)
	}
}

func TestExpiringTokenStoreReplaceAndConditionalDelete(t *testing.T) {
	store, clock := newTestTokenStore(expiringTokenStoreLimits[string]{TTL: time.Minute, MaxEntries: 10, MaxPerOwner: 10})
	store.Store("a", "u1", "first")
	clock.Advance(50 * time.Second)
	store.Store("a", "u1", "second")
	clock.Advance(50 * time.Second)
	store.Store("b", "u1", "x")
	// "a" was re-stored 50s ago, so it outlives its first insertion time.
	if v, ok := store.Load("a"); !ok || v != "second" {
		t.Fatalf("Load(a) = %q, %v; want second, true", v, ok)
	}
	if got := store.OwnerLen("u1"); got != 2 {
		t.Fatalf("OwnerLen(u1) = %d, want 2", got)
	}
	if _, ok := store.LoadAndDeleteIf("a", func(string) bool { return false }); ok {
		t.Fatal("LoadAndDeleteIf returned a value it was not allowed to take")
	}
	if _, ok := store.Load("a"); !ok {
		t.Fatal("refused LoadAndDeleteIf removed the entry")
	}
	if v, ok := store.LoadAndDeleteIf("a", func(string) bool { return true }); !ok || v != "second" {
		t.Fatalf("LoadAndDeleteIf(a) = %q, %v; want second, true", v, ok)
	}
	if _, ok := store.LoadAndDeleteIf("a", func(string) bool { return true }); ok {
		t.Fatal("LoadAndDeleteIf succeeded twice")
	}
	store.Delete("b")
	store.Delete("missing")
	if got, owners := store.Len(), store.OwnerLen("u1"); got != 0 || owners != 0 {
		t.Fatalf("Len/OwnerLen = %d/%d, want 0/0", got, owners)
	}
}

func TestExpiringTokenStoreConcurrentAccess(t *testing.T) {
	store := newExpiringTokenStore(expiringTokenStoreLimits[int]{
		TTL: time.Minute, MaxEntries: 64, MaxPerOwner: 16, MaxBytes: 4096,
		SizeOf: func(int) int64 { return 100 },
	})
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			owner := "owner-" + strconv.Itoa(w)
			for i := range 500 {
				key := owner + ":" + strconv.Itoa(i)
				store.Store(key, owner, i)
				if v, ok := store.Load(key); ok && v != i {
					t.Errorf("Load(%s) = %d, want %d", key, v, i)
				}
				if i%3 == 0 {
					store.LoadAndDeleteIf(key, func(int) bool { return true })
				}
				if got := store.OwnerLen(owner); got > 16 {
					t.Errorf("OwnerLen(%s) = %d, want <= 16", owner, got)
				}
			}
		})
	}
	wg.Wait()
	if got := store.Len(); got > 40 {
		t.Fatalf("Len = %d, want <= 40 (byte budget)", got)
	}
	if got := store.Bytes(); got > 4096 {
		t.Fatalf("Bytes = %d, want <= 4096", got)
	}
}

func TestRoutePreviewTokenStaysUserScoped(t *testing.T) {
	ownerID := "00000000-0000-0000-0000-000000000123"
	otherID := "00000000-0000-0000-0000-000000000456"
	result := map[string]any{
		"geometry": map[string]any{
			"type":        "LineString",
			"coordinates": []any{[]any{7.0, 47.0}, []any{7.1, 47.1}},
		},
	}
	attachRoutePreviewToken(ownerID, result, "bike", "bike", "test:1")
	token := result["route_preview_token"].(string)
	t.Cleanup(func() { routePreviewCache.Delete(token) })
	geometry := result["geometry_geojson"].(string)

	if _, err := verifyRoutePreviewToken(otherID, token, geometry, "bike"); err == nil {
		t.Fatal("foreign user verified another user's preview token")
	}
	if _, err := consumeRoutePreviewToken(otherID, token, geometry, "bike"); err == nil {
		t.Fatal("foreign user consumed another user's preview token")
	}
	// A foreign consume attempt must not remove the owner's token.
	if _, err := verifyRoutePreviewToken(ownerID, token, geometry, "bike"); err != nil {
		t.Fatalf("owner's token unusable after a foreign consume attempt: %v", err)
	}
	if _, err := consumeRoutePreviewToken(ownerID, token, geometry, "bike"); err != nil {
		t.Fatalf("owner consume: %v", err)
	}
	if _, err := verifyRoutePreviewToken(ownerID, token, geometry, "bike"); err == nil {
		t.Fatal("token still usable after the owner consumed it")
	}
}

func TestRoutePreviewCachePerUserCap(t *testing.T) {
	userID := uuid.NewString()
	result := func() map[string]any {
		return map[string]any{"geometry": map[string]any{
			"type":        "LineString",
			"coordinates": []any{[]any{7.0, 47.0}, []any{7.1, 47.1}},
		}}
	}
	var tokens []string
	for range routePreviewMaxPerUser + 3 {
		r := result()
		attachRoutePreviewToken(userID, r, "bike", "bike", "test:1")
		tokens = append(tokens, r["route_preview_token"].(string))
	}
	t.Cleanup(func() {
		for _, tok := range tokens {
			routePreviewCache.Delete(tok)
		}
	})
	if got := routePreviewCache.OwnerLen(userID); got != routePreviewMaxPerUser {
		t.Fatalf("previews held for user = %d, want %d", got, routePreviewMaxPerUser)
	}
	for i, tok := range tokens {
		_, ok := routePreviewCache.Load(tok)
		if want := i >= 3; ok != want {
			t.Fatalf("preview %d stored = %v, want %v", i, ok, want)
		}
	}
}

func TestRouteResolverRefPerUserCap(t *testing.T) {
	userID := uuid.NewString()
	var refs []string
	for range routeResolverRefMaxPerUser + 2 {
		refs = append(refs, encodeRouteResolverRef(userID, routeResolverRef{Kind: "settlement", Source: "osm_pois", Name: "Synthetic", Lat: 48.0, Lng: 11.0}))
	}
	t.Cleanup(func() {
		for _, ref := range refs {
			routeResolverRefCache.Delete(strings.TrimPrefix(ref, "route-ref:"))
		}
	})
	if got := routeResolverRefCache.OwnerLen(userID); got != routeResolverRefMaxPerUser {
		t.Fatalf("refs held for user = %d, want %d", got, routeResolverRefMaxPerUser)
	}
	for i, ref := range refs {
		_, err := decodeRouteResolverRef(ref)
		if want := i >= 2; (err == nil) != want {
			t.Fatalf("ref %d decodable = %v, want %v (err %v)", i, err == nil, want, err)
		}
	}
}

// syntheticRoutePreviewResult builds a routing result shaped like the router
// output: a LineString with elevation, one segment per segEvery vertices with
// every optional tag set when tagged, a per-vertex elevation profile and,
// when withEnrichment, range lists for each enrichment key.
func syntheticRoutePreviewResult(vertices, segEvery int, tagged, withEnrichment bool) map[string]any {
	coords := make([]any, vertices)
	profile := make([]any, vertices)
	for i := range vertices {
		lng := 11.123456789012 + float64(i)*0.000731234567
		lat := 47.123456789012 + float64(i)*0.000412345678
		coords[i] = []any{lng, lat, 1234.5 + float64(i%300)}
		profile[i] = map[string]any{"dist_m": float64(i) * 61.234567891, "ele_m": 1234.5 + float64(i%300)}
	}
	var segments []any
	for from := 0; from < vertices-1; from += segEvery {
		to := min(from+segEvery, vertices-1)
		seg := map[string]any{
			"from_idx": from, "to_idx": to,
			"from_dist_m": float64(from) * 61.234567891, "to_dist_m": float64(to) * 61.234567891,
			"highway": "track", "surface": "gravel", "osm_way_id": int64(123456789 + from),
		}
		if tagged {
			for k, v := range map[string]string{
				"sac_scale": "mountain_hiking", "mtb_scale": "2", "tracktype": "grade3",
				"mtb_scale_uphill": "3", "via_ferrata_scale": "2", "trail_visibility": "good",
			} {
				seg[k] = v
			}
		}
		segments = append(segments, seg)
	}
	props := map[string]any{"segments": segments, "elevation_profile": profile}
	if withEnrichment {
		ranges := make([]any, 0, vertices/20)
		for i := 0; i+10 < vertices; i += 20 {
			ranges = append(ranges, []any{i, i + 10})
		}
		props["forest_pct"] = 42.5
		props["protected_pct"] = 12.25
		for _, key := range []string{"forest_ranges", "protected_ranges", "sac_ranges", "mtb_ranges", "vf_ranges", "vf_unknown_ranges"} {
			props[key] = ranges
		}
	}
	return map[string]any{
		"type":           "FeatureCollection",
		"routing_engine": "synthetic",
		"features": []any{map[string]any{
			"type":       "Feature",
			"geometry":   map[string]any{"type": "LineString", "coordinates": coords},
			"properties": props,
		}},
	}
}

// TestRoutePreviewSnapshotSizeEstimate measures snapshot sizes for a typical
// and a worst-case preview within the geometry limits and checks that the
// byte budget holds a useful number of them. The numbers back the estimate
// documented at routePreviewMaxBytes.
func TestRoutePreviewSnapshotSizeEstimate(t *testing.T) {
	userID := uuid.NewString()
	cases := []struct {
		name             string
		vertices, segs   int
		tagged, enriched bool
		maxBytes         int64
	}{
		{"typical", 500, 10, false, false, 100 << 10},
		{"worst case", maxRouteGeometryVertices, 1, true, true, 1 << 20},
	}
	for _, tc := range cases {
		result := syntheticRoutePreviewResult(tc.vertices, tc.segs, tc.tagged, tc.enriched)
		attachRoutePreviewToken(userID, result, "hiking-mountain", "hiking-mountain", "test:1")
		token, ok := result["route_preview_token"].(string)
		if !ok {
			t.Fatalf("%s: no preview token (geometry rejected?)", tc.name)
		}
		snapshot, ok := routePreviewCache.Load(token)
		routePreviewCache.Delete(token)
		if !ok {
			t.Fatalf("%s: snapshot not stored", tc.name)
		}
		size := routePreviewSnapshotBytes(snapshot)
		meta, _ := json.Marshal(snapshot.Metadata)
		t.Logf("%s: %d vertices -> %d bytes (geometry %d, segments %d, elevation %d, enrichment %d, metadata json %d); budget holds %d",
			tc.name, tc.vertices, size, len(snapshot.GeometryGeoJSON), len(snapshot.Metadata.SubSegments),
			len(snapshot.Metadata.ElevationProfile), len(snapshot.Metadata.Enrichment), len(meta),
			routePreviewMaxBytes/size)
		if size > tc.maxBytes {
			t.Errorf("%s snapshot = %s, above the documented %s", tc.name, fmtBytes(size), fmtBytes(tc.maxBytes))
		}
		if routePreviewMaxBytes/size < 100 {
			t.Errorf("%s: byte budget holds only %d snapshots", tc.name, routePreviewMaxBytes/size)
		}
	}
}

func fmtBytes(n int64) string { return fmt.Sprintf("%d KiB", n>>10) }

func TestLiveWeatherQuotaLimiterPrunesPastHours(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	for i := range 50 {
		if _, ok := limiter.take("user-"+strconv.Itoa(i), hour, 3); !ok {
			t.Fatalf("user-%d rate limited on first lookup", i)
		}
	}
	if got := limiter.len(); got != 50 {
		t.Fatalf("buckets = %d, want 50", got)
	}

	next := hour.Add(time.Hour)
	if count, ok := limiter.take("user-0", next, 3); !ok || count != 1 {
		t.Fatalf("next hour take = %d, %v; want 1, true", count, ok)
	}
	if got := limiter.len(); got != 1 {
		t.Fatalf("buckets after new hour = %d, want 1", got)
	}
}

func TestLiveWeatherQuotaLimiterRefusesPastHours(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	if _, ok := limiter.take("user-a", hour, 3); !ok {
		t.Fatal("first lookup refused")
	}
	if _, ok := limiter.take("user-b", hour.Add(time.Hour), 3); !ok {
		t.Fatal("next hour lookup refused")
	}
	// The 08:00 bucket is pruned now; a late 08:00 lookup must not start a
	// fresh quota for that hour.
	if count, ok := limiter.take("user-a", hour, 3); ok || count != 3 {
		t.Fatalf("past hour take = %d, %v; want 3, false", count, ok)
	}
	if got := limiter.len(); got != 1 {
		t.Fatalf("buckets = %d, want 1 (past hour not re-created)", got)
	}
}

func TestLiveWeatherQuotaLimiterKeepsUsersApart(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	for range 2 {
		if _, ok := limiter.take("user-a", hour, 2); !ok {
			t.Fatal("user-a limited before reaching the limit")
		}
	}
	if count, ok := limiter.take("user-a", hour, 2); ok || count != 2 {
		t.Fatalf("user-a third take = %d, %v; want 2, false", count, ok)
	}
	if count, ok := limiter.take("user-b", hour, 2); !ok || count != 1 {
		t.Fatalf("user-b take = %d, %v; want 1, true", count, ok)
	}
}

func TestLiveWeatherQuotaLimiterConcurrentTakesRespectLimit(t *testing.T) {
	limiter := newLiveWeatherQuotaLimiter()
	hour := time.Date(2026, 5, 12, 8, 0, 0, 0, time.UTC)
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		granted int
	)
	for range 16 {
		wg.Go(func() {
			for range 10 {
				if _, ok := limiter.take("user-a", hour, 25); ok {
					mu.Lock()
					granted++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if granted != 25 {
		t.Fatalf("granted = %d, want 25", granted)
	}
}
