package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

func TestSearchAddressReturnsExternalStatusWithoutConfiguredForwardProvider(t *testing.T) {
	h := &Handler{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/geo/search?q=Example&type=all&limit=5&external=1", nil)
	rec := httptest.NewRecorder()

	h.SearchAddress(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Results        []map[string]any `json:"results"`
		Count          int              `json:"count"`
		LocalStatus    string           `json:"local_status"`
		ExternalStatus string           `json:"external_status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Results == nil {
		t.Fatal("results is nil, want empty array")
	}
	if body.LocalStatus != "unavailable" {
		t.Fatalf("local_status = %q, want unavailable", body.LocalStatus)
	}
	if body.ExternalStatus != "disabled" {
		t.Fatalf("external_status = %q, want disabled", body.ExternalStatus)
	}
}

func TestSearchAddressCountsQueryCharactersNotBytes(t *testing.T) {
	h := &Handler{}
	for query, want := range map[string]int{
		"%C3%96":    http.StatusBadRequest, // one character, two bytes
		"%C3%96d":   http.StatusOK,
		"Ex":        http.StatusOK,
		"E":         http.StatusBadRequest,
		"+%C3%96++": http.StatusBadRequest, // trimmed to one character
	} {
		rec := httptest.NewRecorder()
		h.SearchAddress(rec, httptest.NewRequest(http.MethodGet, "/api/v1/geo/search?q="+query, nil))
		if rec.Code != want {
			t.Errorf("q=%s: status = %d, want %d", query, rec.Code, want)
		}
	}
}

func TestGeoSearchLang(t *testing.T) {
	for _, tc := range []struct{ query, header, want string }{
		{"lang=fr", "de-DE,de;q=0.9", "fr"},
		{"lang=xx", "it-IT,it;q=0.9", "it"},
		{"", "es", "es"},
		{"", "pt-BR", ""},
		{"", "", ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/geo/search?q=Ex&"+tc.query, nil)
		r.Header.Set("Accept-Language", tc.header)
		if got := geoSearchLang(r); got != tc.want {
			t.Errorf("%s / %s: lang %q, want %q", tc.query, tc.header, got, tc.want)
		}
	}
}

// O1: online search runs only when the instance allows it and the user
// turned it on; otherwise the search text never reaches the online searcher.
func TestSearchAddressOnlineNeedsInstanceAndUserSetting(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	userID := uuid.NewString()
	name := "geosearch_online_" + userID[:8]
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`, userID, name, name+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID) })

	// A local online service that counts the requests it receives.
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"features":[{"geometry":{"coordinates":[2,1]},"properties":{"name":"Wzonline","type":"city","osm_value":"town"}}]}`))
	}))
	defer srv.Close()
	onlineURL := srv.URL + "/api"
	for _, tc := range []struct {
		name         string
		instance     string
		userOn       bool
		wantStatus   string
		wantOn       bool
		wantRequests int32
	}{
		{"user off", onlineURL, false, "disabled", false, 0},
		{"instance off", "", true, "disabled", false, 0},
		{"both on", onlineURL, true, "available", true, 1},
	} {
		requests.Store(0)
		if _, err := pool.Exec(ctx, `INSERT INTO user_enrichment_settings (user_id, geosearch_online_enabled) VALUES ($1, $2)
			ON CONFLICT (user_id) DO UPDATE SET geosearch_online_enabled = $2`, userID, tc.userOn); err != nil {
			t.Fatal(err)
		}
		h := &Handler{DB: db, Config: &HandlerConfig{GeosearchOnlineURL: tc.instance}}
		get := func(query string) map[string]any {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/geo/search?"+query, nil)
			req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
			rec := httptest.NewRecorder()
			h.SearchAddress(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status %d: %s", tc.name, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			return body
		}
		// A text of its own per case, so no case reads another's cached answer.
		if got := get("q=Wzonline+" + strconv.Itoa(len(tc.name)) + "&type=external&sources=external")["external_status"]; got != tc.wantStatus {
			t.Errorf("%s: external_status %v, want %s", tc.name, got, tc.wantStatus)
		}
		if got := requests.Load(); got != tc.wantRequests {
			t.Errorf("%s: %d requests to the online service, want %d", tc.name, got, tc.wantRequests)
		}
		online, _ := get("q=Wzonline+4&type=all")["online"].(map[string]any)
		if online == nil || online["enabled"] != tc.wantOn || online["suggested"] != tc.wantOn {
			t.Errorf("%s: online %v, want enabled and suggested %v", tc.name, online, tc.wantOn)
		}
	}
}
