package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/osm/coverage"
)

func TestMapProxyWiring(t *testing.T) {
	h := &handler.Handler{}
	if err := wireMapProxy(h, &config.Config{MapProxyAllowedEndpoints: "localhost:80"}); err == nil || h.MapProxy != nil {
		t.Errorf("invalid allowlist: got %v", err)
	}
	if err := wireMapProxy(h, &config.Config{MapProxyAllowedEndpoints: "192.168.1.50:8080"}); err != nil {
		t.Fatal(err)
	}
	for port, want := range map[uint16]bool{8080: true, 8081: false} {
		err := h.MapProxy.CheckTarget(t.Context(), model.InstanceMapLayer, model.TileServer{Scheme: "http", Host: "192.168.1.50", Port: port})
		if (err == nil) != want {
			t.Errorf("port %d: got %v, allowed %t", port, err, want)
		}
	}
}

// An import may keep only the servers that own layers may use.
func TestAuthWiring_MapLayerProxyTarget(t *testing.T) {
	h := &handler.Handler{DB: &database.DB{}}
	cfg := &config.Config{MapProxyAllowedEndpoints: "192.168.1.50:8080"}
	if err := wireMapProxy(h, cfg); err != nil {
		t.Fatal(err)
	}
	allowed := wireAuth(t.Context(), h, cfg, nil, nil).MapLayerProxyTarget
	for server, want := range map[model.TileServer]bool{
		{Scheme: "http", Host: "192.168.1.50", Port: 8080}: true,
		{Scheme: "https", Host: "8.8.4.4", Port: 443}:      false,
	} {
		if err := allowed(t.Context(), server); (err == nil) != want {
			t.Errorf("%s: got %v, allowed %t", server, err, want)
		}
	}
}

func TestOptionalPublisherWiring(t *testing.T) {
	h := &handler.Handler{DB: &database.DB{}}
	wireImporter(h, &config.Config{}, nil)
	wirePublishers(h, nil)
	imp := h.ImportService
	if h.DB.PublishHealthAnalytics != nil || h.AnalyticsInvalidator != nil || h.ActivityUploadedPublisher != nil || h.DocumentUploadedPublisher != nil ||
		h.PhotoEmbedPublisher != nil || h.EventConn != nil || imp.AnalyticsInvalidator != nil ||
		imp.ActivityUploadedPublisher != nil || imp.PhotoEmbedPublisher != nil {
		t.Fatal("missing publisher must leave all interfaces nil")
	}
	pub := &event.Publisher{AnalyticsThrottle: event.NewThrottler(time.Minute, 10)}
	wirePublishers(h, pub)
	if h.DB.PublishHealthAnalytics == nil || h.AnalyticsInvalidator != pub || h.ActivityUploadedPublisher != pub || h.DocumentUploadedPublisher != pub ||
		h.PhotoEmbedPublisher != pub || h.EventConn != pub || imp.AnalyticsInvalidator != pub ||
		imp.ActivityUploadedPublisher != pub || imp.PhotoEmbedPublisher != pub {
		t.Fatal("handler and importer must use the same publisher")
	}
	// The account is already throttled, so no event connection is needed.
	if !pub.AnalyticsThrottle.Allow("account") {
		t.Fatal("first publication throttled")
	}
	if err := h.DB.PublishHealthAnalytics("account"); err != nil {
		t.Fatal(err)
	}
}

// The import service asks for the readers of the process at every import: it
// is wired before the routing tiles and the coverage handle exist, and must
// use them once they do.
func TestImporterWiring_TrackSourcesOfTheProcess(t *testing.T) {
	h := &handler.Handler{DB: &database.DB{}}
	wireImporter(h, &config.Config{}, nil)
	sources := h.ImportService.TrackSources
	if sources == nil {
		t.Fatal("the import service was given no track sources")
	}
	if got := sources(); got.Graph != nil || got.Landscape != nil {
		t.Fatalf("sources before the process has readers = %+v, want none", got)
	}

	handle := coverage.NewReloadable(filepath.Join(t.TempDir(), "coverage"), 16)
	defer handle.Close()
	h.CoverageReader = handle
	if got := sources(); got.Landscape != enrichment.LandscapeReader(handle) {
		t.Fatalf("landscape reader of an import = %v, want the coverage handle of the process", got.Landscape)
	}
}
