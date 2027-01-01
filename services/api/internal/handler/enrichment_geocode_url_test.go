package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// An own server address belongs to the geocoding service it was entered for.
func TestUpdateEnrichmentSettings_LeavingAGeocodingServiceDropsItsAddress(t *testing.T) {
	owner := testdb.Open(t)
	userID := backfillTestUser(t, owner)
	pool, accounts := strict.Open(t)
	h := &Handler{DB: &database.DB{Pool: pool, Accounts: accounts}}

	put := func(body, wantURL string) {
		t.Helper()
		ctx := context.WithValue(dbaccount.As(t.Context(), userID), middleware.UserIDKey, userID)
		rr := httptest.NewRecorder()
		h.UpdateEnrichmentSettings(rr, httptest.NewRequestWithContext(ctx, http.MethodPut,
			"/api/v1/settings/enrichment", strings.NewReader(body)))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", body, rr.Code, rr.Body)
		}
		var got model.EnrichmentSettings
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		stored, err := h.DB.GetEnrichmentSettings(ctx, userID)
		if err != nil {
			t.Fatal(err)
		}
		for where, s := range map[string]*model.EnrichmentSettings{"response": &got, "stored": stored} {
			url := ""
			if s.GeocodeFallbackURL != nil {
				url = *s.GeocodeFallbackURL
			}
			if url != wantURL {
				t.Errorf("%s: %s address = %q, want %q", body, where, url, wantURL)
			}
		}
	}

	const first, second = "https://first.example.org", "https://second.example.org"
	put(`{"geocode_fallback_provider":"photon"}`, "")
	put(`{"geocode_fallback_url":"`+first+`"}`, first)
	put(`{"geocode_fallback_timeout_s":7}`, first)
	put(`{"geocode_fallback_provider":"photon"}`, first)
	put(`{"geocode_fallback_provider":"nominatim"}`, "")
	put(`{"geocode_fallback_provider":"photon","geocode_fallback_url":"`+second+`"}`, second)
	put(`{"geocode_fallback_provider":"off"}`, "")

	// Kept from an older version that left the address in place when off.
	put(`{"geocode_fallback_url":"`+first+`"}`, first)
	put(`{"geocode_fallback_provider":"photon"}`, first)
}
