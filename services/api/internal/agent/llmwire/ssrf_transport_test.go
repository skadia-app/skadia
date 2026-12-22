package llmwire

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestIsBlockedLLMIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"100.127.255.254",
		"0.0.0.0",
		"::ffff:127.0.0.1",
		"::ffff:a9fe:a9fe",
		"::ffff:7f00:1",
		"::ffff:a00:1",
		"64:ff9b::a9fe:a9fe",
		"2002:a9fe:a9fe::1",
		"2001:0000:4136:e378:8000:63bf:3fff:fdd2",
		"198.18.0.1",
		"192.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"fec0::1",
		"224.0.0.1",
		"not-an-ip",
	}
	for _, ip := range blocked {
		if !isBlockedLLMIP(ip) {
			t.Errorf("isBlockedLLMIP(%q) = false, want true", ip)
		}
	}

	allowed := []string{
		"8.8.8.8",
		"1.1.1.1",
		"2606:4700:4700::1111",
	}
	for _, ip := range allowed {
		if isBlockedLLMIP(ip) {
			t.Errorf("isBlockedLLMIP(%q) = true, want false", ip)
		}
	}
}

func TestSSRFProtectedHTTPClientDoesNotFollowRedirects(t *testing.T) {
	targetCalled := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	allowHost := strings.TrimPrefix(redirector.URL, "http://")
	targetHost := strings.TrimPrefix(target.URL, "http://")
	client := NewSSRFProtectedHTTPClient(5*time.Second, []string{allowHost, targetHost})
	defer client.CloseIdleConnections()

	resp, err := client.Get(redirector.URL)
	if err != nil {
		t.Fatalf("client.Get returned error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want %d (redirect must not be followed)", resp.StatusCode, http.StatusFound)
	}
	if targetCalled {
		t.Fatal("redirect target was called despite CheckRedirect guard")
	}
}

// The public client constructor applies the policy before resolving a host.
func TestSSRFProtectedHTTPClientAppliesThePolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed string
		blocked bool
	}{
		{"default policy", "", true},
		{"explicit endpoint", "ollama:12345", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, err := model.ParseLLMEndpointAllowlist(tc.allowed)
			if err != nil {
				t.Fatal(err)
			}
			var lookups atomic.Int32
			stop := errors.New("test resolver reached")
			policy = policy.WithLookupHost(func(_ context.Context, host string) ([]string, error) {
				lookups.Add(1)
				if host != "ollama" {
					t.Errorf("lookup host = %q, want ollama", host)
				}
				return nil, stop
			})
			client := NewSSRFProtectedHTTPClientWithPolicy(0, policy)
			defer client.CloseIdleConnections()
			resp, err := client.Get("http://ollama:12345/v1/models")
			if resp != nil {
				resp.Body.Close()
			}
			if tc.blocked {
				if !errors.Is(err, model.ErrLLMEndpointBlocked) || lookups.Load() != 0 {
					t.Fatalf("err = %v, lookups = %d; want blocked without lookup", err, lookups.Load())
				}
			} else if !errors.Is(err, stop) || lookups.Load() != 1 {
				t.Fatalf("err = %v, lookups = %d; want the single fake resolver error", err, lookups.Load())
			}
		})
	}
}
