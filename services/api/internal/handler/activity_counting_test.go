package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestCountingActivityPatch(t *testing.T) {
	h, user, ids := multisportGroupTestHandler(t)
	w := requestMultisportGroup(t, h, user, ids)
	var parent model.Activity
	if err := json.Unmarshal(w.Body.Bytes(), &parent); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("group: %d %v", w.Code, err)
	}
	request := func(id, body string, status int) model.Activity {
		t.Helper()
		method, handle := http.MethodPatch, h.UpdateActivity
		if body == "" {
			method, handle = http.MethodGet, h.GetActivity
		}
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", id)
		ctx := context.WithValue(withUserAndAdmin(t.Context(), user, false), chi.RouteCtxKey, rctx)
		req := httptest.NewRequestWithContext(ctx, method, "/api/v1/activities/"+id, strings.NewReader(body))
		res := httptest.NewRecorder()
		handle(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: %d, want %d: %s", method, body, res.Code, status, res.Body)
		}
		var a model.Activity
		if status == http.StatusOK {
			if err := json.Unmarshal(res.Body.Bytes(), &a); err != nil || len(a.Counting) != 7 {
				t.Fatalf("read choices: %v, %s", err, res.Body)
			}
		}
		return a
	}
	request(parent.ID, `{"counting":{"records":false,"gear":false}}`, http.StatusOK)
	leg := request(ids[0], `{"counting":{"places":false}}`, http.StatusOK)
	if leg.Counting["places"] || !leg.Counting["gear"] || !leg.Counting["records"] ||
		!slices.Equal(leg.CountingInherited["gear"], []string{parent.ID}) ||
		!slices.Equal(leg.CountingInherited["records"], []string{parent.ID}) {
		t.Fatalf("own and inherited: %v %v", leg.Counting, leg.CountingInherited)
	}
	request(parent.ID, `{"counting":{"records":true}}`, http.StatusOK)
	got := request(ids[0], "", http.StatusOK)
	if !maps.Equal(got.Counting, leg.Counting) || len(got.CountingInherited) != 1 ||
		!slices.Equal(got.CountingInherited["gear"], []string{parent.ID}) {
		t.Fatalf("after lifting one exclusion: %v %v", got.Counting, got.CountingInherited)
	}
	for _, body := range []string{
		`{"counting":{"gear":true,"typo":false}}`, `{"counting":{"gear":null}}`,
		`{"counting":{"gear":"yes"}}`, `{"counting":null}`,
		`{"counting":{"totals":true},"exclude_from_stats":true}`,
		`{"is_virtual":true,"counting":{"heatmap":true}}`,
	} {
		request(parent.ID, body, http.StatusBadRequest)
	}
	got = request(parent.ID, "", http.StatusOK)
	if got.Counting["gear"] || !got.Counting["totals"] || got.IsVirtual {
		t.Fatalf("invalid update changed settings: %+v", got.Counting)
	}
}
