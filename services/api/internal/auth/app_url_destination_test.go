package auth

import (
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"testing"
)

func TestMailSampleRequiresValidatedDestination(t *testing.T) {
	for _, values := range []map[string]string{nil, {"app.url": "not-a-url"}} {
		m := NewMailer(settings.NewStoreForTest(values))
		if payload, err := m.samplePayload(EmailTemplateVerification); err == nil || payload != nil {
			t.Fatalf("untrusted sample destination: %v, %v", payload, err)
		}
		if m.SamplePayload(EmailTemplateVerification) != nil {
			t.Fatal("preview retained untrusted destination")
		}
	}
}

func TestAuthDestinationBuildersUseCapturedURL(t *testing.T) {
	for _, value := range []string{"http://localhost:5173", "http://app.example.test", "https://app.example.test"} {
		store := settings.NewStoreForTest(map[string]string{"app.url": value})
		frontendURL, err := store.AppURL()
		if err != nil {
			t.Fatal(err)
		}
		h := &Handler{Settings: settings.NewStoreForTest(nil)}
		if h.stravaOAuthConfig(frontendURL).RedirectURL != value+"/api/v1/auth/social/strava/callback" {
			t.Fatal("callback did not use captured destination")
		}
		if h.googleOAuthConfig(frontendURL).RedirectURL != value+"/api/v1/auth/social/google/callback" {
			t.Fatal("callback did not use captured destination")
		}
		payload, err := NewMailer(store).samplePayload(EmailTemplateVerification)
		if err != nil || payload["AppURL"] != value {
			t.Fatalf("healthy mail destination refused: %v, %v", payload, err)
		}
	}
}
