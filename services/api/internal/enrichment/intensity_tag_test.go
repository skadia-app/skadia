package enrichment

import (
	"context"
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The intensity uses the FTP of the training load, not that of the profile.
func TestRunImportStage1IntensityUsesZoneFTP(t *testing.T) {
	pool := stmtbPool(t)
	user := stmtbUser(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET ftp_w = 200 WHERE id = $1`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, source_type, functional_threshold_power)
		VALUES ($1, 2, 0, 'power', 'garmin_fit', 250), ($1, 2, 8, 'power', 'garmin_fit', 300)`, user); err != nil {
		t.Fatal(err)
	}
	for subSport, want := range map[int16]string{0: "aerob", 8: "locker"} {
		id := stmtbActivity(t, pool, user)
		data := &model.ActivityData{SportType: "cycling", FitSportID: 2, FitSubSportID: subSport, NormalizedPowerW: 180, MovingTimeS: 3600}
		if err := RunImportStage1(t.Context(), &database.DB{Pool: pool}, user, id, data, nil); err != nil {
			t.Fatal(err)
		}
		var got *string
		if err := pool.QueryRow(t.Context(), `SELECT intensity FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == nil || *got != want {
			t.Errorf("sub-sport %d: intensity %v, want %q", subSport, got, want)
		}
	}

	// An intensity based on another FTP would stay.
	id := stmtbActivity(t, pool, user)
	failing := &database.DB{Pool: testdb.OpenFailing(t, "FROM training_zones")}
	data := &model.ActivityData{SportType: "cycling", FitSportID: 2, NormalizedPowerW: 180, TSS: 90, MovingTimeS: 3600}
	if err := RunImportStage1(t.Context(), failing, user, id, data, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want that of the failed read", err)
	}
	var got *string
	if err := pool.QueryRow(t.Context(), `SELECT intensity FROM activities WHERE id = $1`, id).Scan(&got); err != nil || got != nil {
		t.Errorf("intensity after a failed read = %v, error %v, want none", got, err)
	}
}
