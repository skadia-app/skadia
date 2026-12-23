package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestUpdateTrainingZones_SubSport(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`, user, "zones_"+user[:8], user+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, user); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct{ subSport, status, stored int }{{-1, 422, 0}, {256, 422, 0}, {255, 200, 0}, {8, 200, 8}} {
		body := fmt.Sprintf(`{"sport":2,"sub_sport":%d,"zone_type":"power","functional_threshold_power":250,"zone_names":["Low","High"],"zone_highs":[250,9999]}`, tc.subSport)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/training-zones", strings.NewReader(body))
		rec := httptest.NewRecorder()
		(&Handler{DB: db}).UpdateTrainingZones(rec, withUserCtx(req, user))
		if rec.Code != tc.status {
			t.Fatalf("sub-sport %d: status %d: %s", tc.subSport, rec.Code, rec.Body)
		}
		if tc.status != http.StatusOK {
			continue
		}
		var stored int
		if err := pool.QueryRow(t.Context(), `SELECT sub_sport FROM training_zones WHERE user_id = $1 ORDER BY updated_at DESC LIMIT 1`, user).Scan(&stored); err != nil || stored != tc.stored {
			t.Errorf("sub-sport %d: stored as %d, error %v, want %d", tc.subSport, stored, err, tc.stored)
		}
	}
}
