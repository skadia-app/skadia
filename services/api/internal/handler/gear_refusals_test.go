package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// gearAccounts runs a test on an account with the older equipment records and
// on one whose equipment the workshop keeps.
func gearAccounts(t *testing.T, test func(t *testing.T, h *Handler, userID, gearID string, pool *pgxpool.Pool)) {
	t.Helper()
	for _, switched := range []bool{false, true} {
		t.Run(map[bool]string{false: "older records", true: "workshop"}[switched], func(t *testing.T) {
			h, userID, pool := gearCRUDTestHandler(t)
			gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
			if switched {
				result, err := h.DB.RunWorkshopTakeover(t.Context(), userID, database.WorkshopTakeoverOptions{})
				if err != nil || result.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover %+v: %v", result, err)
				}
			}
			test(t, h, userID, gearID, pool)
		})
	}
}

func gearCall(t *testing.T, handle http.HandlerFunc, userID, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(withUserAndAdmin(t.Context(), userID, false), http.MethodPost, "/", strings.NewReader(body))
	w := httptest.NewRecorder()
	handle(w, injectChiURLParam(r, "id", id))
	return w
}

// A list that names a part of other equipment is the caller's mistake, and
// nothing of it is saved.
func TestUpdateGearRefusesPartOfOtherEquipment(t *testing.T) {
	gearAccounts(t, func(t *testing.T, h *Handler, userID, gearID string, pool *pgxpool.Pool) {
		own, err := h.DB.CreateComponent(t.Context(), gearID, &model.GearComponentCreate{Name: "Own fork", Type: "bike.fork"})
		if err != nil {
			t.Fatal(err)
		}
		elsewhere, err := h.DB.CreateComponent(t.Context(), insertTestGear(t, pool, insertTestUser(t, pool), "Their bike", "bike", "bike"),
			&model.GearComponentCreate{Name: "Their fork", Type: "bike.fork"})
		if err != nil {
			t.Fatal(err)
		}
		for name, id := range map[string]string{"other account": elsewhere.ID, "unknown": uuid.NewString(), "malformed": "not-a-uuid"} {
			w := gearCall(t, h.UpdateGear, userID, gearID, `{"name":"Renamed","components":[{"id":"`+id+`","name":"Fork","type":"bike.fork"}]}`)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: status %d, want 400: %s", name, w.Code, w.Body)
			}
		}
		var gear string
		var parts int
		if err := pool.QueryRow(t.Context(), `SELECT name, (SELECT count(*) FROM gear_components WHERE id=$2 AND gear_id=$1 AND NOT is_retired) FROM gear WHERE id=$1`,
			gearID, own.ID).Scan(&gear, &parts); err != nil {
			t.Fatal(err)
		}
		if gear != "Example bike" || parts != 1 {
			t.Errorf("a refused list changed the equipment: name %q, %d own parts", gear, parts)
		}
	})
}
