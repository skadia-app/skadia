package enrichment

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/puddle/v2"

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

// A failed profile read must not block load-based intensity without power,
// or hide a later training-zone read failure when power is present.
func TestStage1IntensitySourceFailures(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://localhost/unused?sslmode=disable&pool_min_conns=0")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close() // Fail locally without contacting a database.
	db := &database.DB{Pool: pool}
	profileErr := errors.New("profile unavailable")
	for _, tc := range []struct {
		name       string
		np         float64
		tss, trimp float64
		profileErr error
		want       string
		wantErr    bool
	}{
		{"load without profile failure", 0, 60, 100, nil, "moderat", false},
		{"tss after profile failure", 0, 60, 100, profileErr, "moderat", false},
		{"trimp after profile failure", 0, 0, 60, profileErr, "moderat", false},
		{"no load after profile failure", 0, 0, 0, profileErr, "existing", false},
		{"zones unavailable", 180, 60, 100, nil, "existing", true},
		{"zones and profile unavailable", 180, 60, 100, profileErr, "existing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := &model.ActivityData{NormalizedPowerW: tc.np, TSS: tc.tss, TRIMP: tc.trimp, MovingTimeS: 3600}
			fields := map[string]any{"intensity": "existing"}
			err := addStage1Intensity(t.Context(), db, "user", "activity", data, nil, tc.profileErr, fields)
			if tc.wantErr {
				if !errors.Is(err, puddle.ErrClosedPool) || errors.Is(err, profileErr) {
					t.Errorf("error = %v, want only the training-zone read error", err)
				}
			} else if err != nil {
				t.Errorf("error = %v, want nil", err)
			}
			if fields["intensity"] != tc.want {
				t.Errorf("intensity = %v, want %q", fields["intensity"], tc.want)
			}
		})
	}
}
