package dataimport

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Test 1: TestProfileAllowList
// ---------------------------------------------------------------------------

func TestDecodeProfileAcceptsObjectAndExportRows(t *testing.T) {
	t.Run("object", func(t *testing.T) {
		profile, err := decodeProfile([]byte(`{"display_name":"Imported Name","timezone":"Europe/Berlin"}`))
		if err != nil {
			t.Fatalf("decodeProfile: %v", err)
		}
		if profile["display_name"] != "Imported Name" {
			t.Fatalf("display_name: got %v", profile["display_name"])
		}
	})

	t.Run("export_rows", func(t *testing.T) {
		profile, err := decodeProfile([]byte(`[{"display_name":"Imported Name","timezone":"Europe/Berlin"}]`))
		if err != nil {
			t.Fatalf("decodeProfile: %v", err)
		}
		if profile["timezone"] != "Europe/Berlin" {
			t.Fatalf("timezone: got %v", profile["timezone"])
		}
	})

	t.Run("too_many_rows", func(t *testing.T) {
		_, err := decodeProfile([]byte(`[{"display_name":"One"},{"display_name":"Two"}]`))
		if err == nil {
			t.Fatal("decodeProfile should reject multiple profile rows")
		}
		if !strings.Contains(err.Error(), "expected one user row") {
			t.Fatalf("decodeProfile error: %v", err)
		}
	})
}

// TestProfileAllowList verifies that profile import overwrites only allow-listed
// fields and leaves protected fields (email, username) unchanged.
func TestProfileAllowList(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	// Capture original email + username before import.
	var origEmail, origUsername string
	if err := pool.QueryRow(context.Background(),
		"SELECT COALESCE(email,''), username FROM users WHERE id = $1", userID,
	).Scan(&origEmail, &origUsername); err != nil {
		t.Fatalf("select original user: %v", err)
	}

	zipPath := buildExportZip(t, zipBuildOpts{
		profile: map[string]any{
			"email":        "synthetic-ignored@example.com",
			"username":     "hacked",
			"timezone":     "Europe/Berlin",
			"display_name": "Imported Name",
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	var gotEmail, gotUsername, gotTimezone, gotDisplayName string
	if err := pool.QueryRow(context.Background(),
		"SELECT COALESCE(email,''), username, COALESCE(timezone,''), COALESCE(display_name,'') FROM users WHERE id = $1",
		userID,
	).Scan(&gotEmail, &gotUsername, &gotTimezone, &gotDisplayName); err != nil {
		t.Fatalf("select updated user: %v", err)
	}

	if gotEmail != origEmail {
		t.Errorf("email should be unchanged: want %q, got %q", origEmail, gotEmail)
	}
	if gotUsername != origUsername {
		t.Errorf("username should be unchanged: want %q, got %q", origUsername, gotUsername)
	}
	if gotTimezone != "Europe/Berlin" {
		t.Errorf("timezone should be imported: want %q, got %q", "Europe/Berlin", gotTimezone)
	}
	if gotDisplayName != "Imported Name" {
		t.Errorf("display_name should be imported: want %q, got %q", "Imported Name", gotDisplayName)
	}
}

func TestProfileImportLeavesOutUnknownTimeZone(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)
	zipPath := buildExportZip(t, zipBuildOpts{
		profile: map[string]any{"timezone": "Mars/Base", "display_name": "Imported Name"},
	})
	result, err := newEngine(pool).RunImport(t.Context(), ImportInput{
		Source: openZipSource(t, zipPath), TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if !slices.ContainsFunc(result.Warnings, func(w string) bool { return strings.Contains(w, "time zone") }) {
		t.Errorf("no warning about the time zone: %q", result.Warnings)
	}
	var zone, name string
	if err := pool.QueryRow(t.Context(),
		"SELECT timezone, display_name FROM users WHERE id = $1", userID).Scan(&zone, &name); err != nil {
		t.Fatal(err)
	}
	if zone != "UTC" || name != "Imported Name" {
		t.Fatalf("zone %q, name %q; want the zone kept and the name imported", zone, name)
	}
}

func TestImportChatUserPreferences(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"chat_user_preferences": {
				"user_id",
				"chat_expose_document_extracted_data",
				"chat_write_tools_enabled",
				"chat_allowed_write_tools",
			},
		},
		chatUserPreferences: []map[string]any{
			{
				"user_id":                             uuid.NewString(),
				"chat_expose_document_extracted_data": true,
				"chat_write_tools_enabled":            true,
				"chat_allowed_write_tools":            []any{"update_activity_title", "create_automation_rule"},
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	result, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, errors=%v", result.EntitiesFailed, result.Errors)
	}

	var exposeDocs, writeTools bool
	var allowedTools []byte
	if err := pool.QueryRow(context.Background(), `
		SELECT chat_expose_document_extracted_data, chat_write_tools_enabled, chat_allowed_write_tools
		FROM chat_user_preferences
		WHERE user_id = $1
	`, userID).Scan(&exposeDocs, &writeTools, &allowedTools); err != nil {
		t.Fatalf("select chat_user_preferences: %v", err)
	}
	if !exposeDocs || !writeTools {
		t.Fatalf("chat preferences booleans not imported: exposeDocs=%v writeTools=%v", exposeDocs, writeTools)
	}
	if string(allowedTools) != `["update_activity_title", "create_automation_rule"]` {
		t.Fatalf("chat_allowed_write_tools = %s", allowedTools)
	}
}

// ---------------------------------------------------------------------------
// Test 6: TestOAuthReconnect
// ---------------------------------------------------------------------------

// TestOAuthReconnect verifies that imported oauth_connections have their
// access_token, refresh_token, and token_expiry nulled out.
func TestOAuthReconnect(t *testing.T) {
	pool := testDB(t)
	userID := createTestUser(t, pool)

	connOldID := uuid.New().String()

	zipPath := buildExportZip(t, zipBuildOpts{
		columns: map[string][]string{
			"oauth_connections": {
				"id", "user_id", "provider", "provider_id",
				"access_token", "refresh_token", "token_expiry",
			},
		},
		oauthConnections: []map[string]any{
			{
				"id":            connOldID,
				"user_id":       uuid.New().String(),
				"provider":      "strava",
				"provider_id":   "strava-123",
				"access_token":  "super_secret_token",
				"refresh_token": "super_secret_refresh",
				"token_expiry":  time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			},
		},
	})
	src := openZipSource(t, zipPath)

	eng := newEngine(pool)
	_, err := eng.RunImport(context.Background(), ImportInput{
		Source:       src,
		TargetUserID: userID,
	})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}

	// access_token and refresh_token must be NULL.
	var accessToken, refreshToken *string
	var tokenExpiry *time.Time
	if err := pool.QueryRow(context.Background(),
		"SELECT access_token, refresh_token, token_expiry FROM oauth_connections WHERE user_id = $1",
		userID,
	).Scan(&accessToken, &refreshToken, &tokenExpiry); err != nil {
		t.Fatalf("select oauth_connection: %v", err)
	}

	if accessToken != nil {
		t.Errorf("access_token should be NULL, got %q", *accessToken)
	}
	if refreshToken != nil {
		t.Errorf("refresh_token should be NULL, got %q", *refreshToken)
	}
	if tokenExpiry != nil {
		t.Errorf("token_expiry should be NULL, got %v", *tokenExpiry)
	}
}
