package auth

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/settings"
)

func TestLinkMailPreflightRejectsUnavailableDestination(t *testing.T) {
	for _, mailer := range []*Mailer{
		nil,
		NewMailer(nil),
		NewMailer(settings.NewStoreForTest(map[string]string{"app.url": ""})),
		NewMailer(settings.NewStoreForTest(map[string]string{"app.url": "not-a-url"})),
	} {
		if snapshot, err := mailer.prepareLinkEmail(); err == nil || snapshot != nil {
			t.Fatalf("unusable destination yielded a prepared sender: %v", err)
		}
	}
}

// Only prepare and render data in memory. Do not send mail or contact a service.
func TestLinkMailPreflightKeepsValidatedSnapshot(t *testing.T) {
	for _, url := range []string{"http://localhost:5173", "http://app.example.test", "https://app.example.test"} {
		t.Run(url, func(t *testing.T) {
			mailer := NewMailer(settings.NewStoreForTest(map[string]string{"app.url": url, "app.name": "Example"}))
			snapshot, err := mailer.prepareLinkEmail()
			if err != nil {
				t.Fatal(err)
			}
			// Simulate a later settings replacement without touching real configuration.
			mailer.settings = settings.NewStoreForTest(map[string]string{"app.url": "https://changed.example.test", "app.name": "Changed"})
			for _, path := range []string{"/verify-email", "/reset-password", "/confirm-email-change", "/cancel-deletion"} {
				payload := snapshot.payload("sample-user", "synthetic-token", path)
				if payload["AppURL"] != url || payload["AppName"] != "Example" || payload["Username"] != "sample-user" || payload["ActionURL"] != url+path+"?token=synthetic-token" {
					t.Fatalf("payload did not retain the preflight snapshot: %v", payload)
				}
			}
		})
	}
}
