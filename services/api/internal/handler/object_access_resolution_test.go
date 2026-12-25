package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestObjectAccessLinkTokenFromRequest(t *testing.T) {
	tests := []struct {
		name   string
		target string
		header string
		want   string
	}{
		{name: "none", target: "/api/v1/route-publications", want: ""},
		{name: "query parameter", target: "/api/v1/route-publications?link_token=query-token", want: "query-token"},
		{name: "header", target: "/api/v1/route-publications", header: "header-token", want: "header-token"},
		{name: "query parameter wins over header", target: "/api/v1/route-publications?link_token=query-token", header: "header-token", want: "query-token"},
		{name: "surrounding blanks are trimmed", target: "/api/v1/route-publications?link_token=%20query-token%20", want: "query-token"},
		{name: "blank query parameter falls back to header", target: "/api/v1/route-publications?link_token=%20%20", header: " header-token ", want: "header-token"},
		{name: "blank everywhere", target: "/api/v1/route-publications?link_token=%20", header: "  ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			if tt.header != "" {
				req.Header.Set("X-Skadia-Link-Token", tt.header)
			}
			if got := objectAccessLinkTokenFromRequest(req); got != tt.want {
				t.Fatalf("objectAccessLinkTokenFromRequest() = %q, want %q", got, tt.want)
			}
		})
	}
}
