package main

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/handler"
	"github.com/skadia-app/skadia/services/api/internal/model"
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

func TestOptionalPublisherWiring(t *testing.T) {
	h := &handler.Handler{}
	wireImporter(h, &config.Config{}, nil)
	wirePublishers(h, nil)
	imp := h.ImportService
	if h.AnalyticsInvalidator != nil || h.ActivityUploadedPublisher != nil || h.DocumentUploadedPublisher != nil ||
		h.PhotoEmbedPublisher != nil || h.EventConn != nil || imp.AnalyticsInvalidator != nil ||
		imp.ActivityUploadedPublisher != nil || imp.PhotoEmbedPublisher != nil {
		t.Fatal("missing publisher must leave all interfaces nil")
	}
	pub := &event.Publisher{}
	wirePublishers(h, pub)
	if h.AnalyticsInvalidator != pub || h.ActivityUploadedPublisher != pub || h.DocumentUploadedPublisher != pub ||
		h.PhotoEmbedPublisher != pub || h.EventConn != pub || imp.AnalyticsInvalidator != pub ||
		imp.ActivityUploadedPublisher != pub || imp.PhotoEmbedPublisher != pub {
		t.Fatal("handler and importer must use the same publisher")
	}
}
