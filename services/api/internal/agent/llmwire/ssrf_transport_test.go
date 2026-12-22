package llmwire

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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

// The client connects only where the configured policy allows it.
func TestSSRFProtectedHTTPClientAppliesThePolicy(t *testing.T) {
	// A benchmark address is restricted by default, and hardly any server has one.
	for _, tc := range []struct {
		allowed string
		blocked bool
	}{
		{"", true},
		{"llm.example:8000", false},
	} {
		policy, err := model.ParseLLMEndpointAllowlist(tc.allowed)
		if err != nil {
			t.Fatal(err)
		}
		client := NewSSRFProtectedHTTPClientWithPolicy(20*time.Millisecond, policy.WithLookupHost(
			func(context.Context, string) ([]string, error) { return []string{"198.18.0.1"}, nil }))
		resp, err := client.Get("http://llm.example:8000/v1/models")
		if err == nil {
			resp.Body.Close()
		}
		if errors.Is(err, model.ErrLLMEndpointBlocked) != tc.blocked {
			t.Errorf("allowed %q: err = %v, want blocked = %v", tc.allowed, err, tc.blocked)
		}
	}
}
