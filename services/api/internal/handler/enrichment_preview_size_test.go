package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

func TestUpdateEnrichmentSettingsValidatesPhotoPreviewSize(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertTestUser(t, pool)
	app, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: app, Accounts: accounts}}

	put := func(body string) *httptest.ResponseRecorder {
		ctx := withUserAndAdmin(dbaccount.As(t.Context(), userID), userID, false)
		rr := httptest.NewRecorder()
		h.UpdateEnrichmentSettings(rr, httptest.NewRequestWithContext(ctx, http.MethodPut, "/api/v1/settings/enrichment", strings.NewReader(body)))
		return rr
	}
	stored := func() string {
		t.Helper()
		var size string
		if err := pool.QueryRow(context.Background(),
			`SELECT photo_preview_size FROM user_enrichment_settings WHERE user_id = $1`, userID,
		).Scan(&size); err != nil {
			t.Fatal(err)
		}
		return size
	}

	for _, size := range []string{"1080p", "wqhd", "4k", "original"} {
		rr := put(`{"photo_preview_size":"` + size + `"}`)
		if rr.Code != http.StatusOK {
			t.Fatalf("size %q: status = %d; body=%s", size, rr.Code, rr.Body.String())
		}
		if got := stored(); got != size {
			t.Fatalf("size %q: stored %q", size, got)
		}
	}

	for _, size := range []string{"8k", "2048", "1920", "WQHD", "full"} {
		rr := put(`{"photo_preview_size":"` + size + `"}`)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("size %q: status = %d, want 400; body=%s", size, rr.Code, rr.Body.String())
		}
		if got := stored(); got != "original" {
			t.Fatalf("size %q: rejected request changed stored value to %q", size, got)
		}
	}

	if rr := put(`{"photo_preview_size":""}`); rr.Code != http.StatusOK {
		t.Fatalf("empty size: status = %d; body=%s", rr.Code, rr.Body.String())
	}
	if got := stored(); got != "wqhd" {
		t.Fatalf("empty size stored %q, want wqhd", got)
	}

	// A stored size this version does not know (e.g. a legacy one) counts as
	// the default and does not block saving other settings.
	if _, err := pool.Exec(context.Background(),
		`UPDATE user_enrichment_settings SET photo_preview_size = '2048' WHERE user_id = $1`, userID,
	); err != nil {
		t.Fatal(err)
	}
	if rr := put(`{"video_clip_frames":4}`); rr.Code != http.StatusOK {
		t.Fatalf("update with an unknown stored size: status = %d; body=%s", rr.Code, rr.Body.String())
	}
	if got := stored(); got != "wqhd" {
		t.Fatalf("unknown stored size saved as %q, want wqhd", got)
	}
}
