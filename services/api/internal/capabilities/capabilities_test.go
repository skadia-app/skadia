package capabilities

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

func TestFeatureStateLegacyBooleansRequireConfiguredAndAvailable(t *testing.T) {
	caps := Capabilities{
		Features: map[string]FeatureState{
			KeyBadRouter:       {Configured: true, Available: false, Reason: ReasonMissingProfiles},
			KeyBRouter:         {Configured: true, Available: true},
			KeyRouteSuggestion: {Configured: false, Available: false, Reason: ReasonCoreProfile},
		},
	}
	caps.ApplyLegacyBooleans()

	if caps.BadRouter {
		t.Fatal("BadRouter legacy bool true for configured-but-unavailable feature")
	}
	if !caps.BRouter {
		t.Fatal("BRouter legacy bool false for configured and available feature")
	}
	if caps.RouteSuggestion {
		t.Fatal("RouteSuggestion legacy bool true for unconfigured feature")
	}
}

func TestCapabilityCacheKeySeparatesProfileAndStorageMode(t *testing.T) {
	a := DetectInput{
		DeploymentProfile: "core",
		StorageMode:       "s3-local-garage",
		StorageBackend:    "s3",
		BRouterURL:        "http://brouter:17777",
		TileDir:           "/data/routing/tiles",
		PMTilesDir:        "/data/tiles",
		ImportAllowedDirs: []string{"/srv/imports"},
		MLProbeVersion:    3,
	}
	b := a
	b.DeploymentProfile = "full"
	if a.CacheKey() == b.CacheKey() {
		t.Fatal("cache key did not separate core and full profiles")
	}
	b = a
	b.StorageMode = "s3-external"
	if a.CacheKey() == b.CacheKey() {
		t.Fatal("cache key did not separate local Garage and external S3")
	}
	b = a
	b.StorageBackend = "local"
	if a.CacheKey() == b.CacheKey() {
		t.Fatal("cache key did not separate storage backend")
	}
}

func TestBuildFeatureStatesCoreBlocksFullOnlyCapabilities(t *testing.T) {
	runtime := RuntimeProbeState{
		BRouter:       true,
		BadRouter:     true,
		OfflineMap:    true,
		DEMCorrection: true,
		MLService:     true,
	}
	caps := BuildFromRuntime(DetectInput{
		DeploymentProfile:     "core",
		DeploymentProfileSrc:  "env",
		StorageMode:           "local",
		StorageBackend:        "local",
		ImportPathEnabledHint: true,
	}, runtime)

	assertFeature(t, caps, KeyBRouter, true, true, "")
	assertFeature(t, caps, KeyBRouterSegmentDownload, true, true, "")
	assertFeature(t, caps, KeyBadRouter, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeyOSMImport, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeyCoverageTiles, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeySegmentRecompute, true, true, "")
	assertFeature(t, caps, KeySegmentPublish, true, true, "")
	assertFeature(t, caps, KeySegmentOSMLiftImport, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeyMLService, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeyAIAgent, true, true, "")
	if caps.BadRouter || caps.RouteSuggestion || caps.MLService {
		t.Fatalf("legacy full-only booleans leaked in core: %#v", caps)
	}
}

func TestBuildFeatureStatesFullReportsMissingArtifacts(t *testing.T) {
	caps := BuildFromRuntime(DetectInput{
		DeploymentProfile:    "full",
		DeploymentProfileSrc: "implicit_legacy",
		StorageMode:          "s3-external",
		StorageBackend:       "s3",
	}, RuntimeProbeState{})

	assertFeature(t, caps, KeyLibraryPaths, false, false, ReasonS3Storage)
	assertFeature(t, caps, KeyImportPathEnabled, false, false, ReasonS3Storage)
	assertFeature(t, caps, KeyBadRouter, true, false, ReasonMissingProfiles)
	assertFeature(t, caps, KeyCoverage, true, false, ReasonMissingArtifacts)
	assertFeature(t, caps, KeyMLService, true, false, ReasonMissingService)
	if caps.BadRouter || caps.Coverage || caps.MLService {
		t.Fatalf("legacy booleans should be false for missing full artifacts: %#v", caps)
	}
}

func TestBuildFeatureStatesFullRequiresBadRouterTilesAndProfiles(t *testing.T) {
	caps := BuildFromRuntime(DetectInput{
		DeploymentProfile:    "full",
		DeploymentProfileSrc: "env",
		StorageMode:          "local",
		StorageBackend:       "local",
	}, RuntimeProbeState{
		BadRouterTiles: true,
	})

	assertFeature(t, caps, KeyRoutingTiles, true, true, "")
	assertFeature(t, caps, KeyBadRouter, true, false, ReasonMissingProfiles)
	assertFeature(t, caps, KeyRouting, true, false, ReasonMissingProfiles)
	if caps.BadRouter || caps.Routing {
		t.Fatalf("legacy booleans should not treat tiles-only BadRouter as available: %#v", caps)
	}
}

func TestBuildFeatureStatesFullKeepsBootstrapCapabilitiesAvailableWithoutArtifacts(t *testing.T) {
	caps := BuildFromRuntime(DetectInput{
		DeploymentProfile:    "full",
		DeploymentProfileSrc: "env",
		StorageMode:          "local",
		StorageBackend:       "local",
	}, RuntimeProbeState{})

	assertFeature(t, caps, KeyOSMImport, true, true, "")
	assertFeature(t, caps, KeySegmentRecompute, true, true, "")
	assertFeature(t, caps, KeySegmentPublish, true, true, "")
	assertFeature(t, caps, KeySegmentOSMLiftImport, true, false, ReasonMissingArtifacts)
	assertFeature(t, caps, KeyBRouterSegmentBuild, true, true, "")
	assertFeature(t, caps, KeyCoverage, true, false, ReasonMissingArtifacts)
	assertFeature(t, caps, KeyRoutingTiles, true, false, ReasonMissingArtifacts)
}

func TestBuildFeatureStatesMLRequiresStorageReadAccess(t *testing.T) {
	caps := BuildFromRuntime(DetectInput{
		DeploymentProfile:    "full",
		DeploymentProfileSrc: "env",
		StorageMode:          "local",
		StorageBackend:       "local",
	}, RuntimeProbeState{
		MLService:          true,
		MLLocalStorageRead: false,
	})

	assertFeature(t, caps, KeyMLService, true, true, "")
	assertFeature(t, caps, KeyPhotoEmbeddingStorageAccess, true, false, ReasonStorageUnavailable)
	assertFeature(t, caps, KeyDocumentML, true, false, ReasonStorageUnavailable)
	assertFeature(t, caps, KeyPhotoEmbeddings, true, false, ReasonStorageUnavailable)

	caps = BuildFromRuntime(DetectInput{
		DeploymentProfile:    "full",
		DeploymentProfileSrc: "env",
		StorageMode:          "s3-external",
		StorageBackend:       "s3",
	}, RuntimeProbeState{
		MLService:       true,
		MLS3StorageRead: true,
	})

	assertFeature(t, caps, KeyPhotoEmbeddingStorageAccess, true, true, "")
	assertFeature(t, caps, KeyDocumentML, true, true, "")
	assertFeature(t, caps, KeyPhotoEmbeddings, true, true, "")
}

func TestDetectRuntimeBadRouterIgnoresNonTileBinArtifacts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "landmark_checkpoint_S0_L00.bin"), []byte("fixture"), 0o644); err != nil {
		t.Fatalf("write landmark checkpoint fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "random.bin"), []byte("fixture"), 0o644); err != nil {
		t.Fatalf("write random bin fixture: %v", err)
	}

	runtime := probeRuntime(t.Context(), nil, DetectInput{TileDir: dir})
	if runtime.BadRouterTiles {
		t.Fatalf("runtime.BadRouterTiles = true for non-tile .bin artifacts: %#v", runtime)
	}

	if err := os.WriteFile(filepath.Join(dir, "tile_48_11.bin"), []byte("fixture"), 0o644); err != nil {
		t.Fatalf("write tile fixture: %v", err)
	}
	runtime = probeRuntime(t.Context(), nil, DetectInput{TileDir: dir})
	if !runtime.BadRouterTiles {
		t.Fatalf("runtime.BadRouterTiles = false with tile_*.bin fixture: %#v", runtime)
	}
}

func TestDetectRuntimeFindsCoverageBinArtifacts(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "forest"), 0o755); err != nil {
		t.Fatalf("mkdir coverage layer: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forest", "47_8.bin"), []byte("fixture"), 0o644); err != nil {
		t.Fatalf("write coverage fixture: %v", err)
	}

	runtime := probeRuntime(t.Context(), nil, DetectInput{CoverageDir: dir})
	if !runtime.Coverage || !runtime.CoverageTiles {
		t.Fatalf("coverage runtime = %#v, want coverage and coverage tiles from nested .bin artifacts", runtime)
	}
}

func TestDetectRuntimeBRouterProbeRequiresUsableStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		handler   http.HandlerFunc
		available bool
	}{
		{
			name: "route probe ok",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/brouter" {
					t.Fatalf("probe path = %q, want /brouter", r.URL.Path)
				}
				w.WriteHeader(http.StatusOK)
			},
			available: true,
		},
		{
			name: "brouter missing rd5 response still identifies service",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/brouter" {
					t.Fatalf("probe path = %q, want /brouter", r.URL.Path)
				}
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("datafile E0_N0.rd5 not found"))
			},
			available: true,
		},
		{
			name: "plain root not found is not a brouter service proof",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
			available: false,
		},
		{
			name: "server error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			available: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()

			runtime := probeRuntime(t.Context(), nil, DetectInput{BRouterURL: server.URL})
			if runtime.BRouter != tc.available {
				t.Fatalf("runtime.BRouter = %v, want %v", runtime.BRouter, tc.available)
			}
		})
	}
}

// testBasemapArchive returns a minimal valid archive with one vector tile.
func testBasemapArchive(t *testing.T) []byte {
	t.Helper()
	tile := []byte("tile")
	root, err := pmtiles.SerializeEntries([]pmtiles.EntryV3{{TileID: 0, Length: uint32(len(tile)), RunLength: 1}}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := pmtiles.SerializeMetadata(map[string]any{"name": "basemap"}, pmtiles.Gzip)
	if err != nil {
		t.Fatal(err)
	}
	h := pmtiles.HeaderV3{
		SpecVersion:         3,
		InternalCompression: pmtiles.Gzip,
		TileCompression:     pmtiles.Gzip,
		TileType:            pmtiles.Mvt,
		AddressedTilesCount: 1,
		TileEntriesCount:    1,
		TileContentsCount:   1,
	}
	off := uint64(pmtiles.HeaderV3LenBytes)
	h.RootOffset, h.RootLength = off, uint64(len(root))
	off += h.RootLength
	h.MetadataOffset, h.MetadataLength = off, uint64(len(meta))
	off += h.MetadataLength
	h.LeafDirectoryOffset = off
	h.TileDataOffset, h.TileDataLength = off, uint64(len(tile))
	out := append(pmtiles.SerializeHeader(h), root...)
	out = append(out, meta...)
	return append(out, tile...)
}

func TestDetectRuntimeOfflineMapLegacyArchive(t *testing.T) {
	// No tile server is configured or reachable in any case: the offline
	// map no longer depends on it.
	valid := testBasemapArchive(t)
	cases := []struct {
		name string
		data []byte // nil: no basemap.pmtiles
		want bool
	}{
		{"missing", nil, false},
		{"empty", []byte{}, false},
		{"not an archive", []byte("pmtiles"), false},
		{"truncated", valid[:len(valid)-2], false},
		{"valid", valid, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "other.pmtiles"), valid, 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.data != nil {
				if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), tc.data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir})
			if runtime.OfflineMap != tc.want {
				t.Fatalf("runtime.OfflineMap = %v, want %v", runtime.OfflineMap, tc.want)
			}
		})
	}
}

func TestDetectOfflineMapCoreProfileNotConfigured(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), testBasemapArchive(t), 0o644); err != nil {
		t.Fatal(err)
	}
	input := DetectInput{DeploymentProfile: "core", PMTilesDir: dir}
	if runtime := probeRuntime(t.Context(), nil, input); runtime.OfflineMap {
		t.Fatal("core profile probed the offline map")
	}
	caps := Detect(t.Context(), nil, input)
	assertFeature(t, caps, KeyOfflineMap, false, false, ReasonCoreProfile)

	full := Detect(t.Context(), nil, DetectInput{DeploymentProfile: "full", PMTilesDir: dir})
	assertFeature(t, full, KeyOfflineMap, true, true, "")
}

func TestDetectRuntimeOfflineMapManagedOverview_DB(t *testing.T) {
	pool := testdb.Open(t)
	ctx := t.Context()
	clearOverview := func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM geo_offline_cells WHERE cell = 'overview'`); err != nil {
			t.Fatalf("clear overview: %v", err)
		}
	}
	clearOverview()
	t.Cleanup(clearOverview)

	// No overview and no legacy archive.
	if runtime := probeRuntime(ctx, pool, DetectInput{PMTilesDir: t.TempDir()}); runtime.OfflineMap {
		t.Fatal("runtime.OfflineMap = true without overview or legacy archive")
	}
	// An overview row without a key is not published.
	if _, err := pool.Exec(ctx, `INSERT INTO geo_offline_cells (cell) VALUES ('overview')`); err != nil {
		t.Fatalf("insert overview: %v", err)
	}
	if runtime := probeRuntime(ctx, pool, DetectInput{PMTilesDir: t.TempDir()}); runtime.OfflineMap {
		t.Fatal("runtime.OfflineMap = true for an unpublished overview")
	}
	// A published overview makes the map available without a tile server
	// or a legacy archive.
	if _, err := pool.Exec(ctx, `
		UPDATE geo_offline_cells
		   SET key = 'overview/20261207-1.pmtiles', build = '20261207', min_zoom = 0, max_zoom = 6
		 WHERE cell = 'overview'`); err != nil {
		t.Fatalf("publish overview: %v", err)
	}
	if runtime := probeRuntime(ctx, pool, DetectInput{PMTilesDir: t.TempDir()}); !runtime.OfflineMap {
		t.Fatal("runtime.OfflineMap = false for a published overview")
	}

	// Work of the instance finds the same as an account, although
	// its own purpose may not read the map data.
	bound, _ := strict.Open(t)
	for name, ctx := range map[string]context.Context{
		"job": dbaccount.System(ctx, dbaccount.Jobs), "administration": dbaccount.System(ctx, dbaccount.Admin),
		"account": dbaccount.As(ctx, uuid.NewString()),
	} {
		if runtime := probeRuntime(ctx, bound, DetectInput{PMTilesDir: t.TempDir()}); !runtime.OfflineMap {
			t.Errorf("%s: runtime.OfflineMap = false for a published overview", name)
		}
	}
}

func assertFeature(t *testing.T, caps Capabilities, key string, configured, available bool, reason string) {
	t.Helper()
	got, ok := caps.Features[key]
	if !ok {
		t.Fatalf("feature %q missing", key)
	}
	if got.Configured != configured || got.Available != available || got.Reason != reason {
		t.Fatalf("feature %q = %#v, want configured=%v available=%v reason=%q", key, got, configured, available, reason)
	}
}

func TestDetectDoesNotCacheCanceledProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	t.Cleanup(InvalidateCache)
	input := DetectInput{BRouterURL: server.URL}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if Detect(ctx, nil, input).BRouter {
		t.Fatal("canceled probe succeeded")
	}
	if !Detect(t.Context(), nil, input).BRouter {
		t.Fatal("next request reused canceled probe")
	}
}

// A failed look for map data is not the answer "there is none": it has its own
// reason, and the next caller looks again.
func TestDetectSeparatesFailedCheckFromMissingMapData(t *testing.T) {
	InvalidateCache()
	t.Cleanup(InvalidateCache)
	owner := testdb.Open(t)
	mapFeatures := []string{KeyGeoPOIEnrichment, KeySurfaceEnrichment, KeyOSMLiftSnap}
	input := DetectInput{DeploymentProfile: "full"}
	const probe = "FROM osm_ways WHERE highway IS NOT NULL"

	failing, _ := strict.Open(t, testdb.FailQueries(probe))
	caps := Detect(t.Context(), failing, input)
	for _, key := range mapFeatures {
		assertFeature(t, caps, key, true, false, ReasonCheckFailed)
	}
	assertFeature(t, caps, KeyRoutingTiles, true, false, ReasonMissingArtifacts)

	var imported bool
	if err := owner.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM osm_ways WHERE highway IS NOT NULL)`).Scan(&imported); err != nil {
		t.Fatal(err)
	}
	working, _ := strict.Open(t)
	caps = Detect(t.Context(), working, input)
	for _, key := range mapFeatures {
		if imported {
			assertFeature(t, caps, key, true, true, "")
		} else {
			assertFeature(t, caps, key, true, false, ReasonMissingArtifacts)
		}
	}
}
