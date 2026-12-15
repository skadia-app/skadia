package main

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/handler"
)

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
