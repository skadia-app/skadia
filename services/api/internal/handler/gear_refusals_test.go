package handler

import (
	"errors"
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

// gearHandlerWithoutDatabase serves requests while the database fails.
func gearHandlerWithoutDatabase(t *testing.T, pool *pgxpool.Pool) *Handler {
	t.Helper()
	closed, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	return &Handler{DB: &database.DB{Pool: closed}}
}

// A part is only missing if the account does not have it, not if the
// database fails.
func TestMissingPartIsNoDatabaseFailure(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	for name, id := range map[string]string{"unknown": uuid.NewString(), "malformed": "not-a-uuid"} {
		if w := gearCall(t, h.ListServiceIntervals, userID, id, ""); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404: %s", name, w.Code, w.Body)
		}
	}
	broken := gearHandlerWithoutDatabase(t, pool)
	for name, handle := range map[string]http.HandlerFunc{"list": broken.ListServiceIntervals, "create": broken.CreateServiceInterval, "upload": broken.UploadComponentDocument} {
		if w := gearCall(t, handle, userID, uuid.NewString(), `{}`); w.Code != http.StatusInternalServerError {
			t.Errorf("%s without a database: status %d, want 500: %s", name, w.Code, w.Body)
		}
	}
}

// Creating and renaming a rotation follow the same rule for its name.
func TestChainRotationName(t *testing.T) {
	gearAccounts(t, func(t *testing.T, h *Handler, userID, gearID string, _ *pgxpool.Pool) {
		var ids []string
		for _, name := range []string{"Chain A", "Chain B"} {
			c, err := h.DB.CreateComponent(t.Context(), gearID, &model.GearComponentCreate{Name: name, Type: "bike.chain"})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, c.ID)
		}
		create := func(name string) *httptest.ResponseRecorder {
			return gearCall(t, h.CreateChainRotation, userID, gearID, `{"name":"`+name+`","component_ids":["`+strings.Join(ids, `","`)+`"]}`)
		}
		rename := func(name string) *httptest.ResponseRecorder {
			return gearCall(t, h.UpdateChainRotation, userID, uuid.NewString(), `{"name":"`+name+`"}`)
		}
		for label, name := range map[string]string{"empty": "", "blank": "  ", "too long": strings.Repeat("a", 101)} {
			for action, w := range map[string]*httptest.ResponseRecorder{"create": create(name), "rename": rename(name)} {
				if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "name") {
					t.Errorf("%s with %s name: status %d, want 400: %s", action, label, w.Code, w.Body)
				}
			}
		}
		// The limit counts characters. The rotation to rename does not exist.
		longest := strings.Repeat("ü", 100)
		if w := rename(longest); w.Code != http.StatusNotFound {
			t.Errorf("rename to 100 characters: status %d, want 404: %s", w.Code, w.Body)
		}
	})
}

// A stored rotation carries the trimmed name.
func TestCreateChainRotationTrimsName(t *testing.T) {
	h, userID, pool := gearCRUDTestHandler(t)
	gearID := insertTestGear(t, pool, userID, "Example bike", "bike", "bike")
	var ids []string
	for _, name := range []string{"Chain A", "Chain B"} {
		c, err := h.DB.CreateComponent(t.Context(), gearID, &model.GearComponentCreate{Name: name, Type: "bike.chain"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	name := strings.Repeat("ü", 100)
	w := gearCall(t, h.CreateChainRotation, userID, gearID, `{"name":" `+name+` ","component_ids":["`+strings.Join(ids, `","`)+`"]}`)
	group, err := h.DB.GetChainRotation(t.Context(), gearID)
	if w.Code != http.StatusCreated || err != nil || group == nil || group.Name != name {
		t.Fatalf("status %d, group %+v, %v: %s", w.Code, group, err, w.Body)
	}
}

// Values the caller can correct are refused with 400, a failing database is
// a server error.
func TestServiceIntervalErrors(t *testing.T) {
	gearAccounts(t, func(t *testing.T, h *Handler, userID, gearID string, pool *pgxpool.Pool) {
		part, err := h.DB.CreateComponent(t.Context(), gearID, &model.GearComponentCreate{Name: "Fork", Type: "bike.fork"})
		if err != nil {
			t.Fatal(err)
		}
		interval, err := h.DB.CreateServiceInterval(t.Context(), part.ID, &model.GearServiceIntervalCreate{Name: "Clean", MetricKey: "distance_m", IntervalValue: 1000})
		if err != nil {
			t.Fatal(err)
		}
		for label, body := range map[string]string{
			"unsupported metric": `{"name":"Clean","metric_key":"net_ascent_m","interval_value":100}`,
			"zero value":         `{"name":"Clean","metric_key":"distance_m","interval_value":0}`,
			"unreadable name":    `{"name":"Cl\u0000ean","metric_key":"distance_m","interval_value":100}`,
		} {
			if w := gearCall(t, h.CreateServiceInterval, userID, part.ID, body); w.Code != http.StatusBadRequest {
				t.Errorf("create with %s: status %d, want 400: %s", label, w.Code, w.Body)
			}
			if w := gearCall(t, h.UpdateServiceInterval, userID, interval.ID, body); w.Code != http.StatusBadRequest {
				t.Errorf("update with %s: status %d, want 400: %s", label, w.Code, w.Body)
			}
		}
		// The workshop names an unreadable date as an invalid change.
		for action, w := range map[string]*httptest.ResponseRecorder{
			"create": gearCall(t, h.CreateServiceInterval, userID, part.ID, `{"name":"Clean","metric_key":"distance_m","interval_value":100,"last_service_at":"soon"}`),
			"update": gearCall(t, h.UpdateServiceInterval, userID, interval.ID, `{"last_service_at":"soon"}`),
		} {
			if w.Code != http.StatusBadRequest && w.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s with an unreadable date: status %d, want 400 or 422: %s", action, w.Code, w.Body)
			}
		}
		if _, err := h.DB.CreateServiceInterval(t.Context(), uuid.NewString(), &model.GearServiceIntervalCreate{Name: "Clean", MetricKey: "distance_m", IntervalValue: 1}); !errors.Is(err, database.ErrComponentNotFound) {
			t.Errorf("create on a part that is gone: %v", err)
		}
		if w := gearCall(t, h.UpdateServiceInterval, userID, uuid.NewString(), `{"name":"Clean"}`); w.Code != http.StatusNotFound {
			t.Errorf("unknown interval: status %d, want 404: %s", w.Code, w.Body)
		}

		broken := gearHandlerWithoutDatabase(t, pool)
		if w := gearCall(t, broken.UpdateServiceInterval, userID, interval.ID, `{"name":"Wash"}`); w.Code != http.StatusInternalServerError {
			t.Errorf("update without a database: status %d, want 500: %s", w.Code, w.Body)
		}
		w := httptest.NewRecorder()
		writeServiceIntervalError(w, httptest.NewRequest(http.MethodPost, "/", nil), "create", broken.DB.Pool.Ping(t.Context()))
		if w.Code != http.StatusInternalServerError {
			t.Errorf("create without a database: status %d, want 500: %s", w.Code, w.Body)
		}
	})
}
