package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func TestGetTrainingZonesAll(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := uuid.NewString()
	exec := func(ctx context.Context, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(t.Context(), `INSERT INTO users (id, username, email, ftp_w) VALUES ($1, $2, $3, 340)`, user, "zones_"+user[:8], user+"@example.test")
	t.Cleanup(func() { exec(context.Background(), `DELETE FROM users WHERE id = $1`, user) })
	// Cycling with a sub-sport, running with thresholds only, swimming with
	// zones of a sub-sport only, walking and e-biking without zones.
	exec(t.Context(), `
		INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, source_type, functional_threshold_power, zone_names, zone_highs) VALUES
			($1, 2, 0, 'hr', 'garmin_fit', 330, '{Low,High}', '{140,9999}'),
			($1, 2, 8, 'power', 'garmin_fit', 350, '{Low,High}', '{200,9999}'),
			($1, 1, 255, 'thresholds', 'garmin_fit', 390, NULL, NULL),
			($1, 5, 17, 'hr', 'garmin_fit', NULL, '{Low,High}', '{140,9999}')`, user)
	exec(t.Context(), `INSERT INTO activities (user_id, sport_type, started_at, fit_sport_id) VALUES ($1, 'walking', now(), 11), ($1, 'cycling', now(), 2), ($1, 'cycling', now(), 21)`, user)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/training-zones", nil)
	rec := httptest.NewRecorder()
	(&Handler{DB: db}).GetTrainingZonesAll(rec, withUserCtx(req, user))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		Sports []struct {
			Sport    int16  `json:"sport"`
			SubSport int16  `json:"sub_sport"`
			Label    string `json:"sport_label"`
			Zones    map[string]struct {
				Names json.RawMessage `json:"zone_names"`
				Highs json.RawMessage `json:"zone_highs"`
			} `json:"zones"`
			FTP *pmc.FTP `json:"effective_ftp"`
		} `json:"sports"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	want := []struct {
		sport, subSport int16
		label, zoneType string
		ftp             int
	}{
		{1, 0, "Laufen", "thresholds", 390},
		{2, 0, "Radfahren", "hr", 330},
		{2, 8, "Radfahren (MTB)", "power", 350},
		{5, 0, "Schwimmen", "", 0},
		{5, 17, "Schwimmen (Bahnschwimmen)", "hr", 0},
		{11, 0, "Gehen", "", 0},
		{21, 0, "", "", 340},
	}
	if len(resp.Sports) != len(want) {
		t.Fatalf("got %d sports, want %d: %s", len(resp.Sports), len(want), rec.Body)
	}
	for i, w := range want {
		got := resp.Sports[i]
		if got.Sport != w.sport || got.SubSport != w.subSport {
			t.Errorf("sport %d: got %d/%d, want %d/%d", i, got.Sport, got.SubSport, w.sport, w.subSport)
		}
		if w.label != "" && got.Label != w.label {
			t.Errorf("sport %d: label %q, want %q", i, got.Label, w.label)
		}
		if w.zoneType == "" {
			if len(got.Zones) != 0 {
				t.Errorf("sport %d: got zones %v, want none", i, got.Zones)
			}
		} else if zone, ok := got.Zones[w.zoneType]; !ok || len(got.Zones) != 1 || zone.Names[0] != '[' || zone.Highs[0] != '[' {
			t.Errorf("sport %d: zones %v, want lists for %s", i, got.Zones, w.zoneType)
		}
		if w.ftp == 0 {
			if got.FTP != nil {
				t.Errorf("sport %d: got FTP %+v, want none", i, got.FTP)
			}
			continue
		}
		// The displayed value is the one the training load uses.
		used, err := pmc.EffectiveThresholds(t.Context(), db, user, w.sport, w.subSport, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got.FTP == nil || got.FTP.Watts != w.ftp || used.FTP != w.ftp {
			t.Errorf("sport %d: shown %+v, used %d, want %d", i, got.FTP, used.FTP, w.ftp)
		}
	}
}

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

// New training zones change the load of every activity. Open pages must learn
// about the new curve once it is stored, also when single activities failed.
func TestUpdateTrainingZonesPublishesNewCurve(t *testing.T) {
	for name, c := range map[string]struct{ failing, status string }{
		"all calculated": {"no such statement", "completed"},
		"one failed":     {"avg_power_w, avg_heart_rate, distance_m, started_at", "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			db := &database.DB{Pool: testdb.Open(t)}
			t.Cleanup(shutdown.Reset)
			user := insertTestUser(t, db.Pool)
			if _, err := db.Pool.Exec(t.Context(), `
				INSERT INTO activities (user_id, sport_type, started_at) VALUES ($1, 'cycling', now() - interval '2 days')`, user); err != nil {
				t.Fatal(err)
			}
			invalidator := &event.FakeInvalidator{}
			load := &pmc.Service{DB: &database.DB{Pool: testdb.OpenFailing(t, c.failing)}}
			h := &Handler{DB: db, PMC: load, AnalyticsInvalidator: invalidator}

			req := httptest.NewRequest(http.MethodPut, "/api/v1/training-zones", strings.NewReader(`{
				"sport": 2, "sub_sport": 0, "zone_type": "power", "functional_threshold_power": 300,
				"zone_names": ["easy", "hard"], "zone_highs": [200, 400]}`))
			rec := httptest.NewRecorder()
			h.UpdateTrainingZones(rec, req.WithContext(withUserAndAdmin(req.Context(), user, false)))
			if rec.Code != http.StatusOK {
				t.Fatalf("code = %d, body = %s; want 200", rec.Code, rec.Body)
			}
			var status string
			for deadline := time.Now().Add(30 * time.Second); status != c.status && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if err := db.Pool.QueryRow(t.Context(), `
					SELECT status FROM background_jobs WHERE user_id = $1 AND job_type = 'recompute_all_tss'`, user).Scan(&status); err != nil {
					t.Fatal(err)
				}
			}
			if got := invalidator.CallsCopy(); status != c.status || !slices.Equal(got, []string{user}) {
				t.Errorf("job %s, published for %v; want it %s and one call for the user", status, got, c.status)
			}
		})
	}
}
