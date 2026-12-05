package main

import (
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
)

func TestResolveBootstrapAdmin(t *testing.T) {
	const goodPassword = "correct-horse-battery"
	cases := []struct {
		name         string
		cfg          config.Config
		wantNil      bool
		wantErr      string
		wantEmail    string
		wantUsername string
	}{
		{name: "not configured", cfg: config.Config{}, wantNil: true},
		{name: "plain username without email", cfg: config.Config{BootstrapAdminUser: "admin", BootstrapAdminPassword: goodPassword}, wantErr: "BOOTSTRAP_ADMIN_EMAIL is required"},
		{name: "invalid email", cfg: config.Config{BootstrapAdminUser: "admin", BootstrapAdminEmail: "nope", BootstrapAdminPassword: goodPassword}, wantErr: "not a valid email"},
		{name: "invalid username", cfg: config.Config{BootstrapAdminUser: "a.b", BootstrapAdminEmail: "owner@example.org", BootstrapAdminPassword: goodPassword}, wantErr: "BOOTSTRAP_ADMIN_USER"},
		{name: "empty password", cfg: config.Config{BootstrapAdminUser: "admin", BootstrapAdminEmail: "owner@example.org"}, wantErr: "BOOTSTRAP_ADMIN_PASSWORD is empty"},
		{name: "short password", cfg: config.Config{BootstrapAdminUser: "admin", BootstrapAdminEmail: "owner@example.org", BootstrapAdminPassword: "short"}, wantErr: "password_too_short"},
		{name: "valid", cfg: config.Config{BootstrapAdminUser: "admin", BootstrapAdminEmail: "Owner@example.org", BootstrapAdminPassword: goodPassword}, wantEmail: "owner@example.org", wantUsername: "admin"},
		{name: "email only", cfg: config.Config{BootstrapAdminEmail: "jane.doe@example.org", BootstrapAdminPassword: goodPassword}, wantEmail: "jane.doe@example.org", wantUsername: "jane_doe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveBootstrapAdmin(&tc.cfg)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("resolveBootstrapAdmin() error = %v, want it to contain %q", err, tc.wantErr)
				}
				if tc.cfg.BootstrapAdminEmail != "" && strings.Contains(err.Error(), tc.cfg.BootstrapAdminEmail) {
					t.Errorf("error %q echoes the configured email", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBootstrapAdmin() unexpected error: %v", err)
			}
			if tc.wantNil {
				if got != nil {
					t.Fatalf("resolveBootstrapAdmin() = %+v, want nil", got)
				}
				return
			}
			if got == nil || got.email != tc.wantEmail || got.username != tc.wantUsername {
				t.Fatalf("resolveBootstrapAdmin() = %+v, want email %q username %q", got, tc.wantEmail, tc.wantUsername)
			}
		})
	}
}
