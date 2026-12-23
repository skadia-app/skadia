package handler

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database"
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

// doMergeGear confirms the preview. A blocked merge has no digest to confirm,
// so any other one stands in for it.
func doMergeGear(t *testing.T, h *Handler, userID, primary, mergeFrom string) *httptest.ResponseRecorder {
	t.Helper()
	var preview struct {
		Digest string `json:"digest"`
	}
	rr := gearPairRequest(t, h.PreviewGearMerge, userID, primary, map[string]string{"merge_from_id": mergeFrom})
	if rr.Code == http.StatusOK {
		if err := json.NewDecoder(rr.Body).Decode(&preview); err != nil {
			t.Fatalf("decode preview: %v", err)
		}
	}
	return gearPairRequest(t, h.MergeGear, userID, primary, map[string]string{"merge_from_id": mergeFrom, "digest": cmp.Or(preview.Digest, "none")})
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

func TestMergeGearNeedsConfirmedPreview(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	var ids [2]string
	for i := range ids {
		g, err := h.DB.CreateGear(t.Context(), userID, &model.GearCreate{Name: "City bike", Type: "bike"})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = g.ID
	}
	if rr := gearPairRequest(t, h.MergeGear, userID, ids[0], map[string]string{"merge_from_id": ids[1]}); rr.Code != http.StatusBadRequest {
		t.Errorf("without a digest: %d %s", rr.Code, rr.Body.String())
	}
	rr := gearPairRequest(t, h.MergeGear, userID, ids[0], map[string]string{"merge_from_id": ids[1], "digest": "outdated"})
	var problem model.ProblemDetail
	if err := json.NewDecoder(rr.Body).Decode(&problem); err != nil || rr.Code != http.StatusConflict || problem.Code != "gear_merge_changed" {
		t.Errorf("with an outdated digest: %d %+v %v", rr.Code, problem, err)
	}
}

func TestMergeGearRuleResponses(t *testing.T) {
	h, userID, _ := gearCRUDTestHandler(t)
	ctx := t.Context()
	create := func(name string) string {
		g, err := h.DB.CreateGear(ctx, userID, &model.GearCreate{Name: name, Type: "bike"})
		if err != nil {
			t.Fatalf("CreateGear: %v", err)
		}
		return g.ID
	}
	rule := func(name, trigger, conditions string) *model.AutomationRule {
		r, err := h.DB.CreateRule(ctx, userID, &model.AutomationRuleCreate{
			Name: name, TriggerEvent: trigger, Conditions: json.RawMessage(conditions),
			Actions: json.RawMessage(`[{"action":"notify","params":{"template":"Hello"}}]`),
		})
		if err != nil {
			t.Fatalf("CreateRule: %v", err)
		}
		return r
	}

	t.Run("rule conflict", func(t *testing.T) {
		primary, secondary := create("Gravel bike"), create("Gravel bike (copy)")
		blocking := rule("Both bikes", "on_import", `[{"field":"gear_id","op":"in","value":["`+primary+`","`+secondary+`"]}]`)
		rr := doMergeGear(t, h, userID, primary, secondary)
		if rr.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409: %s", rr.Code, rr.Body.String())
		}
		var problem struct {
			Code             string `json:"code"`
			ConflictingRules []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"conflicting_rules"`
		}
		if err := json.NewDecoder(rr.Body).Decode(&problem); err != nil {
			t.Fatalf("decode problem: %v", err)
		}
		if problem.Code != "gear_merge_rules" || len(problem.ConflictingRules) != 1 ||
			problem.ConflictingRules[0].ID != blocking.ID || problem.ConflictingRules[0].Name != blocking.Name {
			t.Errorf("problem = %+v, want gear_merge_rules naming %s", problem, blocking.ID)
		}
	})

	t.Run("revoked delivery", func(t *testing.T) {
		primary, secondary := create("Touring bike"), create("Touring bike (copy)")
		usage := rule("Tyre check", "on_gear_usage_update", `[{"field":"gear_id","op":"eq","value":"`+secondary+`"}]`)
		if err := h.DB.SetGearDelivery(ctx, userID, usage.ID, true, database.GearDefinitionDigest(*usage)); err != nil {
			t.Fatalf("confirm delivery: %v", err)
		}
		rr := doMergeGear(t, h, userID, primary, secondary)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
		}
		var body struct {
			Status  string `json:"status"`
			Revoked []struct {
				ID string `json:"id"`
			} `json:"revoked_delivery_rules"`
		}
		if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body.Status != "merged" || len(body.Revoked) != 1 || body.Revoked[0].ID != usage.ID {
			t.Errorf("response = %+v, want the usage rule as revoked", body)
		}
	})
}
