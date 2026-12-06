package capabilities

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
	assertFeature(t, caps, KeySegmentRecompute, false, false, ReasonCoreProfile)
	assertFeature(t, caps, KeySegmentPublish, false, false, ReasonCoreProfile)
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

func TestDetectRuntimeOfflineMapRequiresBasemapFileAndMartinCatalog(t *testing.T) {
	newMartinServer := func(t *testing.T, status int, body string) *httptest.Server {
		t.Helper()
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/catalog" {
				t.Errorf("probe path = %q, want /catalog", r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}

	t.Run("false when only another pmtiles file exists", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "other.pmtiles"), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := newMartinServer(t, http.StatusOK, `{"tiles":{"basemap":{"content_type":"application/x-protobuf"}}}`)
		defer srv.Close()

		runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir, MartinURL: srv.URL})
		if runtime.OfflineMap {
			t.Fatal("runtime.OfflineMap = true without basemap.pmtiles")
		}
	})

	t.Run("false when basemap.pmtiles is empty", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		srv := newMartinServer(t, http.StatusOK, `{"tiles":{"basemap":{"content_type":"application/x-protobuf"}}}`)
		defer srv.Close()

		runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir, MartinURL: srv.URL})
		if runtime.OfflineMap {
			t.Fatal("runtime.OfflineMap = true for empty basemap.pmtiles")
		}
	})

	t.Run("false when Martin is unreachable", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), []byte("pmtiles"), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := newMartinServer(t, http.StatusOK, `{"tiles":{"basemap":{}}}`)
		closedURL := srv.URL
		srv.Close()

		runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir, MartinURL: closedURL})
		if runtime.OfflineMap {
			t.Fatal("runtime.OfflineMap = true when Martin is stopped")
		}
	})

	t.Run("false when Martin catalog does not list basemap", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), []byte("truncated"), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := newMartinServer(t, http.StatusOK, `{"tiles":{"heatmap_lines":{}}}`)
		defer srv.Close()

		runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir, MartinURL: srv.URL})
		if runtime.OfflineMap {
			t.Fatal("runtime.OfflineMap = true when catalog omits basemap")
		}
	})

	t.Run("true when basemap.pmtiles exists and Martin catalog lists basemap", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "basemap.pmtiles"), []byte("pmtiles"), 0o644); err != nil {
			t.Fatal(err)
		}
		srv := newMartinServer(t, http.StatusOK, `{"tiles":{"basemap":{"content_type":"application/x-protobuf"}}}`)
		defer srv.Close()

		runtime := probeRuntime(t.Context(), nil, DetectInput{PMTilesDir: dir, MartinURL: srv.URL})
		if !runtime.OfflineMap {
			t.Fatal("runtime.OfflineMap = false despite basemap.pmtiles and Martin catalog listing basemap")
		}
	})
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
