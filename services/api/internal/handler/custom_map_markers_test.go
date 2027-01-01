package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// eachMarkerDB runs a test with and without account binding, on a map of its
// own for each run.
func eachMarkerDB(t *testing.T, test func(t *testing.T, fixture, db *database.DB, owner, mapID string)) {
	pool, accounts := strict.Open(t)
	fixture := &database.DB{Pool: testdb.Open(t)}
	for name, db := range map[string]*database.DB{"unbound": fixture, "bound": {Pool: pool, Accounts: accounts}} {
		t.Run(name, func(t *testing.T) {
			owner := insertTestUser(t, fixture.Pool)
			cm, err := fixture.CreateCustomMap(t.Context(), owner, "Synthetic Map", "#112233", nil)
			if err != nil {
				t.Fatal(err)
			}
			test(t, fixture, db, owner, cm.ID)
		})
	}
}

func TestCustomMapMarkersBelongToAMapOfTheAccount(t *testing.T) {
	eachMarkerDB(t, func(t *testing.T, fixture, db *database.DB, owner, mapID string) {
		other := insertTestUser(t, fixture.Pool)
		h := &Handler{DB: db}
		create := func(user, mapID string, want int) string {
			t.Helper()
			w := callColorHandler(t, func(w http.ResponseWriter, r *http.Request) {
				h.CreateCustomMapMarker(w, r.WithContext(dbaccount.As(r.Context(), user)))
			}, user, map[string]string{"mapID": mapID}, map[string]any{"name": "Synthetic Marker", "lat": 46.5, "lng": 9.5})
			if w.Code != want {
				t.Errorf("create marker: status = %d, want %d; body=%s", w.Code, want, w.Body)
			}
			return w.Body.String()
		}

		create(owner, mapID, http.StatusCreated)
		for user, id := range map[string]string{other: mapID, owner: uuid.NewString()} {
			if body := create(user, id, http.StatusNotFound); !strings.Contains(body, "custom map not found") {
				t.Errorf("body = %s", body)
			}
		}
		if n := countRows(t, fixture.Pool, `SELECT count(*) FROM custom_map_markers WHERE map_id = $1 OR user_id = $2`, mapID, other); n != 1 {
			t.Errorf("%d markers stored, want 1", n)
		}

		// The count covers the markers the owner can list.
		if _, err := fixture.Pool.Exec(t.Context(), `INSERT INTO custom_map_markers (map_id, user_id, name, lat, lng) VALUES ($1, $2, 'Synthetic', 46.5, 9.5)`, mapID, other); err != nil {
			t.Fatal(err)
		}
		maps, err := db.ListCustomMaps(dbaccount.As(t.Context(), owner), owner)
		if err != nil || len(maps) != 1 || maps[0].MarkerCount != 1 {
			t.Errorf("maps = %+v, err %v, want one map with one marker", maps, err)
		}
	})
}

// A marker request that meets a running deletion of its map waits for it and
// then finds no map.
func TestCreateCustomMapMarkerWaitsForMapDeletion(t *testing.T) {
	eachMarkerDB(t, func(t *testing.T, fixture, db *database.DB, owner, mapID string) {
		tx, err := fixture.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background()) //nolint:errcheck
		pid := testdb.BackendPID(t, t.Context(), tx)
		if _, err = tx.Exec(t.Context(), `DELETE FROM custom_maps WHERE id = $1`, mapID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := db.CreateCustomMapMarker(dbaccount.As(t.Context(), owner), mapID, owner, model.CreateMarkerRequest{Name: "Synthetic Marker"})
			done <- err
		}()
		testdb.WaitForResult(t, t.Context(), fixture.Pool, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND $1 = ANY(pg_blocking_pids(pid)))`, pid)
		if err = tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err = <-done; !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("error = %v, want no rows", err)
		}
	})
}

func TestUpdateReportsAMissingMapOrMarker(t *testing.T) {
	eachMarkerDB(t, func(t *testing.T, _, db *database.DB, owner, mapID string) {
		h := &Handler{DB: db}
		for name, c := range map[string]struct {
			update http.HandlerFunc
			params map[string]string
		}{
			"map":    {h.UpdateCustomMap, map[string]string{"mapID": uuid.NewString()}},
			"marker": {h.UpdateCustomMapMarker, map[string]string{"mapID": mapID, "markerID": uuid.NewString()}},
		} {
			w := callColorHandler(t, func(w http.ResponseWriter, r *http.Request) {
				c.update(w, r.WithContext(dbaccount.As(r.Context(), owner)))
			}, owner, c.params, map[string]any{"name": "Renamed"})
			expectStatus(t, w, http.StatusNotFound, "update a missing "+name)
		}
	})
}
