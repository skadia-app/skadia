package komoot

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
)

type stubTransport func(*http.Request) (*http.Response, error)

func (f stubTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Callers log these errors, so they must not contain the email address.
func TestLoginErrorsDoNotNameTheAccount(t *testing.T) {
	refused := errors.New("connection refused")
	tests := []struct {
		name, email, want string
		transport         stubTransport
	}{
		{"no connection", "rider@example.org", "connection refused", func(*http.Request) (*http.Response, error) {
			return nil, refused
		}},
		{"answer repeats the path", "rider@example.org", "HTTP 500", func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(r.URL.Path))}, nil
		}},
		{"address cannot be read", "rider%@example.org", "invalid", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previous := defaultHTTPClient
			defaultHTTPClient = &http.Client{Transport: tt.transport}
			t.Cleanup(func() { defaultHTTPClient = previous })

			_, err := Login(t.Context(), tt.email, "secret")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "rider") {
				t.Errorf("error names the account: %v", err)
			}
		})
	}
}

func TestDownloadErrorsDoNotNameTheAddress(t *testing.T) {
	transport := stubTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })
	previous := defaultHTTPClient
	defaultHTTPClient = &http.Client{Transport: transport}
	t.Cleanup(func() { defaultHTTPClient = previous })

	_, photo := DownloadPhoto(t.Context(), "https://images.komoot.de/photo-1234")
	_, tour := (&Client{http: defaultHTTPClient, auth: &basicAuth{}}).DownloadGPX(t.Context(), 1234)
	for name, err := range map[string]error{"photo": photo, "tour": tour} {
		if err == nil || !strings.Contains(err.Error(), "connection refused") {
			t.Fatalf("%s: error = %v, want the reason of the failure", name, err)
		}
		if got := importdiag.SafeErrorReason(err); got != "network request failed" {
			t.Errorf("%s: reason in the import list = %q", name, got)
		}
		if strings.Contains(err.Error(), "1234") {
			t.Errorf("%s: error names the address: %v", name, err)
		}
	}
}

func TestRequestErrorsDoNotNameTheAccount(t *testing.T) {
	tests := map[string]struct {
		want      string
		transport stubTransport
	}{
		"no connection": {"connection refused", func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}},
		"answer repeats the path": {"HTTP 500", func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(r.URL.Path))}, nil
		}},
		"too many requests": {"rate limited", func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusTooManyRequests, Body: http.NoBody}, nil
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			c := &Client{http: &http.Client{Transport: tt.transport}, auth: &basicAuth{}, userID: "rider"}
			_, err := c.ListTours(t.Context(), nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "rider") {
				t.Errorf("error names the account: %v", err)
			}
		})
	}
}
