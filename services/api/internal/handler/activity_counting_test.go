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
	checkResponse := func(res *httptest.ResponseRecorder) {
		t.Helper()
		for _, field := range []string{`"exclude_from_stats"`, `"exclude_from_heatmap"`} {
			if strings.Contains(res.Body.String(), field) {
				t.Fatalf("response contains retired switch %s: %s", field, res.Body)
			}
		}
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
			checkResponse(res)
			if err := json.Unmarshal(res.Body.Bytes(), &a); err != nil || len(a.Counting) != len(model.CountingAreas) {
				t.Fatalf("read choices: %v, %s", err, res.Body)
			}
		} else if strings.Contains(body, "exclude_from_") && !strings.Contains(res.Body.String(), "counting") {
			t.Fatalf("missing guidance for retired switches: %s", res.Body)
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
	updated := request(parent.ID, `{"counting":{"records":true}}`, http.StatusOK)
	got := request(ids[0], "", http.StatusOK)
	if !maps.Equal(got.Counting, leg.Counting) || len(got.CountingInherited) != 1 ||
		!slices.Equal(got.CountingInherited["gear"], []string{parent.ID}) {
		t.Fatalf("after lifting one exclusion: %v %v", got.Counting, got.CountingInherited)
	}
	for _, body := range []string{
		`{"counting":{"gear":true,"typo":false}}`, `{"counting":{"gear":null}}`,
		`{"counting":{"gear":"yes"}}`, `{"counting":null}`,
		`{"exclude_from_stats":true}`, `{"exclude_from_heatmap":false}`,
		`{"counting":{"gear":true},"exclude_from_stats":null}`,
		`{"exclude_from_heatmap":true,"counting":{"totals":false}}`,
		`{"is_virtual":true,"counting":{"heatmap":true}}`,
	} {
		request(parent.ID, body, http.StatusBadRequest)
	}
	got = request(parent.ID, "", http.StatusOK)
	if !maps.Equal(got.Counting, updated.Counting) || got.IsVirtual {
		t.Fatalf("invalid update changed settings: %+v", got.Counting)
	}

	ctx := withUserAndAdmin(t.Context(), user, false)
	res := httptest.NewRecorder()
	h.ListActivities(res, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/activities", nil))
	checkResponse(res)
	var list model.ActivityList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || res.Code != http.StatusOK ||
		len(list.Activities) != 1 || list.Activities[0].ID != parent.ID || !maps.Equal(list.Activities[0].Counting, got.Counting) {
		t.Fatalf("list choices: %d %v, %s", res.Code, err, res.Body)
	}
}
