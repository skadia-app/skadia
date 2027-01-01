package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The profile view has a row only for a request bound to an activity. A
// reader without that binding finds no profile; a statement that fails is an
// error and never a missing profile.
func TestZoneProfileMaxHR_MissingProfile(t *testing.T) {
	tx, err := testdb.Open(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback: %v", err)
		}
	})
	if maxHR, found, err := getZoneProfileMaxHR(t.Context(), tx); err != nil || found || maxHR != 0 {
		t.Fatalf("unbound reader: max HR %d, found %v, error %v; want no profile", maxHR, found, err)
	}
	if _, err := tx.Exec(t.Context(), "SELECT 1 / 0"); err == nil {
		t.Fatal("the failing statement succeeded")
	}
	if _, found, err := getZoneProfileMaxHR(t.Context(), tx); err == nil || found {
		t.Fatalf("failed transaction: found %v, error %v; want an error", found, err)
	}
}

// A trim or split keeps all stored samples. The zones estimated from the heart
// rate are those of the part the activity shows.
func TestZoneHeartRatesOfTheShownPart(t *testing.T) {
	e := newVTEnv(t)
	db := strictDB(t)
	ctx := dbaccount.As(t.Context(), e.user)
	id := e.activity(vtAct{noStream: true})
	points := make([]model.StreamPoint, 100)
	for i := range points {
		points[i] = model.StreamPoint{Time: vtStart.Add(time.Duration(i) * time.Second), HeartRate: new(int16(100 + i))}
	}
	if err := e.db.InsertStreams(e.ctx, id, points); err != nil {
		t.Fatal(err)
	}
	from, to := points[20].Time, points[29].Time
	e.exec(`UPDATE activities SET started_at = $2, ended_at = $3 WHERE id = $1`, id, from, to)

	for _, tc := range []struct {
		edit        string
		first, last int
	}{
		// Without an edit, samples outside start and end belong to the activity.
		{"", 0, 99},
		{"trim", 20, 29},
		{"split", 20, 29},
	} {
		t.Run("edit "+tc.edit, func(t *testing.T) {
			e.exec(`DELETE FROM activity_edits WHERE activity_id = $1`, id)
			if tc.edit != "" {
				e.exec(`INSERT INTO activity_edits (activity_id, user_id, edit_type) VALUES ($1, $2, $3)`, id, e.user, tc.edit)
			}
			inputs, err := db.GetOwnedActivityZoneDistributionInputs(ctx, e.user, id)
			if err != nil {
				t.Fatal(err)
			}
			got := inputs.HeartRates
			if len(got) != tc.last-tc.first+1 || got[0].BPM != int16(100+tc.first) || got[len(got)-1].BPM != int16(100+tc.last) {
				t.Errorf("%d samples %v, want those of the seconds %d to %d", len(got), got, tc.first, tc.last)
			}
		})
	}
}
