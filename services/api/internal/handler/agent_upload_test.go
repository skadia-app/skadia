package handler

import (
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/settings"
	"net/http/httptest"
	"testing"
)

func TestAgentUploadAddress(t *testing.T) {
	h := &Handler{Settings: settings.NewStoreForTest(map[string]string{"app.url": "http://local.test"})}
	for _, tc := range []struct {
		trusted           bool
		host, proto, want string
	}{
		{false, "other.test", "https", ""}, {false, "", "", "http://local.test:3131"},
		{true, "other.test:443", "https", "https://other.test:443"},
		{true, "[::1]:3131", "http", "http://[::1]:3131"},
		{true, "a.test,b.test", "https", ""}, {true, "host", "https,http", ""}, {true, "bad.test/path", "http", ""}, {true, "host:99999", "http", ""},
	} {
		r := httptest.NewRequest("POST", "http://local.test:3131/", nil)
		r.Header.Set("X-Forwarded-Host", tc.host)
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		want := tc.want
		if want != "" {
			want += AgentUploadPath
		}
		if got := h.uploadURL(r.WithContext(middleware.WithTrustedProxyContext(r.Context(), tc.trusted))); got != want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

func TestAgentUploadThroughProxy(t *testing.T) {
	for _, tc := range []struct {
		configured, host, forwarded, proto string
		ok                                 bool
	}{
		{"https://local.test", "local.test", "local.test", "https", true},
		{"http://local.test:3131", "local.test:3131", "local.test:3131", "http", true},
		{"http://local.test", "local.test", "local.test", "https", false},
		{"https://local.test", "local.test", "other.test", "https", false},
		{"https://local.test", "internal.test", "local.test", "https", false},
		{"https://local.test", "local.test", "local.test:3131", "https", false},
	} {
		h := &Handler{Settings: settings.NewStoreForTest(map[string]string{"app.url": tc.configured})}
		r := httptest.NewRequest("POST", "http://"+tc.host+"/", nil)
		r.Header.Set("X-Forwarded-Host", tc.forwarded)
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		want := ""
		if tc.ok {
			want = tc.configured + AgentUploadPath
		}
		if got := h.uploadURL(r); got != want {
			t.Errorf("%+v: %q, want %q", tc, got, want)
		}
		r.Header.Add("X-Forwarded-Proto", "https")
		if got := h.uploadURL(r); got != "" {
			t.Errorf("multiple schemes: %q", got)
		}
	}
}

func TestAgentUploadPlaces(t *testing.T) {
	var p uploadPlaces
	a, b := p.take("a"), p.take("a")
	if p.take("a") != nil {
		t.Fatal("third simultaneous upload")
	}
	c, d := p.take("b"), p.take("c")
	if p.take("d") != nil {
		t.Fatal("fifth simultaneous upload")
	}
	a()
	b()
	c()
	d()
	if len(p.active) != 0 || p.total != 0 {
		t.Fatal("leaked place")
	}
}
