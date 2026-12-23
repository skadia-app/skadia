package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func gearPairRequest(t *testing.T, h http.HandlerFunc, userID, primary string, body map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/gear/"+primary+"/merge", bytes.NewReader(data))
	req = injectChiURLParam(req, "id", primary)
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, userID))
	rr := httptest.NewRecorder()
	h(rr, req)
	return rr
}

func doMergeGear(t *testing.T, h *Handler, userID, primary, mergeFrom string) *httptest.ResponseRecorder {
	t.Helper()
	return gearPairRequest(t, h.MergeGear, userID, primary, map[string]string{"merge_from_id": mergeFrom})
}

func TestMergeGearResponses(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	ctx := t.Context()
	create := func(name string) string {
		g, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatalf("CreateGear: %v", err)
		}
		return g.ID
	}
	primary, secondary, shoes, merged := create("City bike"), create("City bike (copy)"), create("Shoes"), create("Cargo bike")
	spelled := create("Touring bike")
	if _, err := pool.Exec(ctx, `UPDATE gear SET type = 'shoes' WHERE id = $1`, shoes); err != nil {
		t.Fatalf("set type: %v", err)
	}

	for _, c := range []struct {
		name               string
		primary, mergeFrom string
		status             int
		code               string
	}{
		{"invalid gear id", "not-a-uuid", secondary, http.StatusBadRequest, ""},
		{"invalid merge_from_id", primary, "not-a-uuid", http.StatusBadRequest, ""},
		{"same item in another spelling", primary, uuid.MustParse(primary).URN(), http.StatusBadRequest, ""},
		{"brackets instead of braces", "(" + primary + ")", secondary, http.StatusBadRequest, ""},
		{"unknown item", primary, uuid.NewString(), http.StatusNotFound, ""},
		{"conflict", primary, shoes, http.StatusConflict, "gear_merge_type"},
		{"merged", primary, merged, http.StatusOK, ""},
		{"merged in other spellings", strings.ToUpper(primary), "{" + spelled + "}", http.StatusOK, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			rr := doMergeGear(t, h, userID, c.primary, c.mergeFrom)
			if rr.Code != c.status {
				t.Fatalf("status = %d, want %d: %s", rr.Code, c.status, rr.Body.String())
			}
			if c.code == "" {
				return
			}
			var problem model.ProblemDetail
			if err := json.NewDecoder(rr.Body).Decode(&problem); err != nil {
				t.Fatalf("decode problem: %v", err)
			}
			if problem.Code != c.code {
				t.Errorf("problem code = %q, want %q", problem.Code, c.code)
			}
		})
	}
}
