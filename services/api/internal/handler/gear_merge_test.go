package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMergeGearStatus(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	var ids []string
	for _, name := range []string{"First", "Second"} {
		item, err := h.DB.CreateGear(t.Context(), user, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	for _, tc := range []struct {
		name, source string
		want         int
	}{
		{"invalid ID", "abc", http.StatusBadRequest},
		{"unknown item", uuid.NewString(), http.StatusNotFound},
		{"two items", ids[1], http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/gear/"+ids[0]+"/merge", strings.NewReader(`{"merge_from_id":"`+tc.source+`"}`))
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", ids[0])
		req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, rctx))
		w := httptest.NewRecorder()
		h.MergeGear(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: status %d, want %d: %s", tc.name, w.Code, tc.want, w.Body)
		}
	}
}

func TestMergeGearCanonicalUUIDs(t *testing.T) {
	pool := fusionTestPool(t)
	h := newTestHandler(t, pool)
	user := insertTestUser(t, pool)
	for _, tc := range []struct {
		name   string
		format func(string) string
	}{
		{"canonical", func(id string) string { return id }},
		{"uppercase", strings.ToUpper},
		{"URN", func(id string) string { return "urn:uuid:" + id }},
		{"braced", func(id string) string { return "{" + id + "}" }},
		{"compact", func(id string) string { return strings.ReplaceAll(id, "-", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ids []string
			for _, name := range []string{"Target", "Source"} {
				item, err := h.DB.CreateGear(t.Context(), user, &model.GearCreate{Name: tc.name + " " + name, Type: "bike"})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, item.ID)
			}
			w := requestGearMerge(t, h, user, tc.format(ids[0]), tc.format(ids[1]))
			if w.Code != http.StatusOK {
				t.Fatalf("status %d, want 200: %s", w.Code, w.Body)
			}
			var body struct {
				PrimaryID string `json:"primary_id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.PrimaryID != ids[0] {
				t.Errorf("primary_id = %q, want canonical %q", body.PrimaryID, ids[0])
			}
			var count int
			if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM gear WHERE id=$1`, ids[1]).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Error("source gear still exists after merge")
			}
		})
	}
}

func TestMergeGearRejectsEquivalentIDsBeforeDatabaseAccess(t *testing.T) {
	id := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, source := range []string{id, strings.ToUpper(id), "urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", "")} {
		t.Run(source, func(t *testing.T) {
			w := requestGearMerge(t, &Handler{}, uuid.NewString(), id, source)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status %d, want 404: %s", w.Code, w.Body)
			}
		})
	}
}

func TestMergeGearRejectsInvalidIDsBeforeDatabaseAccess(t *testing.T) {
	id := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	for _, tc := range []struct{ name, target, source string }{
		{"target", "not-an-id", id},
		{"source", id, "not-an-id"},
		{"target brackets", "(" + id + ")", id},
		{"source brackets", id, "(" + id + ")"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := requestGearMerge(t, &Handler{}, uuid.NewString(), tc.target, tc.source)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", w.Code, w.Body)
			}
		})
	}
}

func requestGearMerge(t *testing.T, h *Handler, user, target, source string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gear/"+target+"/merge", strings.NewReader(`{"merge_from_id":"`+source+`"}`))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", target)
	req = req.WithContext(context.WithValue(withUserAndAdmin(req.Context(), user, false), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.MergeGear(w, req)
	return w
}
