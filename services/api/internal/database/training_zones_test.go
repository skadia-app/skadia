package database_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func trainingZonesTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := pool.Exec(t.Context(), `INSERT INTO users (id, username, email) VALUES ($1, $2, $3)`, id, "zones_"+id[:8], id+"@example.test"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id); err != nil {
			t.Error(err)
		}
	})
	return id
}

func TestUpsertTrainingZones_ImportKeepsManualZones(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := trainingZonesTestUser(t, pool)

	zone := func(source string, ftp int32) *model.TrainingZone {
		return &model.TrainingZone{
			UserID: user, Sport: 2, ZoneType: "power", SourceType: source,
			FunctionalThresholdPower: &ftp, ZoneNames: []string{"Low", "High"}, ZoneHighs: []float64{float64(ftp), 9999},
		}
	}
	check := func(step, source string, ftp int32) {
		t.Helper()
		zones, err := db.GetTrainingZones(t.Context(), user, nil, nil)
		if err != nil || len(zones) != 1 {
			t.Fatalf("%s: zones %+v, error %v", step, zones, err)
		}
		if z := zones[0]; z.SourceType != source || *z.FunctionalThresholdPower != ftp || z.ZoneHighs[0] != float64(ftp) {
			t.Errorf("%s: got %s with %d W and %v, want %s with %d W", step, z.SourceType, *z.FunctionalThresholdPower, z.ZoneHighs, source, ftp)
		}
	}

	for _, step := range []struct {
		name string
		save func() error
		from string
		ftp  int32
	}{
		{"first import", func() error { return db.UpsertTrainingZones(t.Context(), zone("garmin_fit", 210)) }, "garmin_fit", 210},
		{"next import", func() error { return db.UpsertTrainingZones(t.Context(), zone("garmin_fit", 220)) }, "garmin_fit", 220},
		{"own entry", func() error { return db.UpsertTrainingZonesManual(t.Context(), zone("", 250)) }, model.ZoneSourceManual, 250},
		{"import after own entry", func() error { return db.UpsertTrainingZones(t.Context(), zone("garmin_fit", 230)) }, model.ZoneSourceManual, 250},
		{"second own entry", func() error { return db.UpsertTrainingZonesManual(t.Context(), zone("", 260)) }, model.ZoneSourceManual, 260},
	} {
		if err := step.save(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		check(step.name, step.from, step.ftp)
	}
}

// A device file stores all thresholds with each type of zones. The editor sends
// only the one of the type it saves.
func TestUpsertTrainingZonesManual_KeepsOtherThresholds(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := trainingZonesTestUser(t, pool)
	for _, zoneType := range []string{"hr", "speed"} {
		if _, err := pool.Exec(t.Context(), `
			INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, source_type, max_heart_rate, threshold_heart_rate, functional_threshold_power, threshold_speed_mps)
			VALUES ($1, 2, 255, $2, 'garmin_fit', 188, 160, 330, 9)`, user, zoneType); err != nil {
			t.Fatal(err)
		}
	}
	save := func(zoneType string, lthr *int16) {
		t.Helper()
		if err := db.UpsertTrainingZonesManual(t.Context(), &model.TrainingZone{
			UserID: user, Sport: 2, ZoneType: zoneType, ThresholdHeartRate: lthr, ZoneNames: []string{"Low", "High"}, ZoneHighs: []float64{150, 9999},
		}); err != nil {
			t.Fatal(err)
		}
	}
	save("hr", new(int16(165)))
	save("speed", nil) // without a threshold: the user cleared it
	check := func(step string, maxHR, lthr, speedLTHR int16, ftp int32) {
		t.Helper()
		zones, err := db.GetTrainingZones(t.Context(), user, nil, nil)
		if err != nil || len(zones) != 2 {
			t.Fatalf("%s: zones %+v, error %v", step, zones, err)
		}
		for i, wantLTHR := range []int16{lthr, speedLTHR} {
			z := zones[i]
			if z.SourceType != model.ZoneSourceManual || len(z.ZoneNames) != 2 || z.MaxHeartRate == nil || *z.MaxHeartRate != maxHR ||
				*z.ThresholdHeartRate != wantLTHR || z.FunctionalThresholdPower == nil || *z.FunctionalThresholdPower != ftp {
				t.Errorf("%s: %s zones %+v, want the entry and the other thresholds of the device", step, z.ZoneType, z)
			}
		}
		if hr, speed := zones[0], zones[1]; hr.ThresholdSpeedMps == nil || *hr.ThresholdSpeedMps != 9 || speed.ThresholdSpeedMps != nil {
			t.Errorf("%s: threshold speed %v and %v, want it kept and cleared", step, hr.ThresholdSpeedMps, speed.ThresholdSpeedMps)
		}
	}
	check("own entries", 188, 165, 160, 330)
	imported := func(maxHR, lthr *int16, ftp *int32) {
		t.Helper()
		for _, zoneType := range []string{"hr", "speed"} {
			if err := db.UpsertTrainingZones(t.Context(), &model.TrainingZone{
				UserID: user, Sport: 2, ZoneType: zoneType, SourceType: "garmin_fit",
				MaxHeartRate: maxHR, ThresholdHeartRate: lthr, FunctionalThresholdPower: ftp,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	imported(new(int16(193)), new(int16(170)), new(int32(350)))
	check("next file of the device", 193, 165, 170, 350)
	imported(nil, nil, nil)
	check("file without thresholds", 193, 165, 170, 350)
}

// Device files without a sub-sport used to be stored under the FIT value for
// "not set".
func TestGetTrainingZones_UnsetSubSportIsWholeSport(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := trainingZonesTestUser(t, pool)
	insert := func(subSport int16, zoneType, source string, ftp int32, age string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `
			INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, source_type, functional_threshold_power, updated_at)
			VALUES ($1, 1, $2, $3, $4, $5, now() - $6::interval)`, user, subSport, zoneType, source, ftp, age); err != nil {
			t.Fatal(err)
		}
	}
	insert(255, "hr", "garmin_fit", 300, "1 day")
	insert(255, "power", "garmin_fit", 310, "1 day")
	insert(0, "power", "garmin_fit", 320, "1 hour")
	insert(255, "speed", "garmin_fit", 330, "1 hour")
	insert(0, "speed", model.ZoneSourceManual, 340, "1 day")
	insert(3, "power", "garmin_fit", 350, "1 hour")

	sport, whole := int16(1), int16(0)
	for name, tc := range map[string]struct {
		subSport *int16
		want     []string
	}{
		"whole sport": {&whole, []string{"0 hr 300", "0 power 320", "0 speed 340"}},
		"all":         {nil, []string{"0 hr 300", "0 power 320", "0 speed 340", "3 power 350"}},
	} {
		zones, err := db.GetTrainingZones(t.Context(), user, &sport, tc.subSport)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, z := range zones {
			got = append(got, fmt.Sprintf("%d %s %d", z.SubSport, z.ZoneType, *z.FunctionalThresholdPower))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestGetUserProfile_GenderOfOlderImports(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := trainingZonesTestUser(t, pool)
	for stored, want := range map[string]string{"male": "M", "female": "F", "F": "F", "O": "O", "": ""} {
		if _, err := pool.Exec(t.Context(), `UPDATE users SET gender = $2 WHERE id = $1`, user, stored); err != nil {
			t.Fatal(err)
		}
		if p, err := db.GetUserProfile(t.Context(), user); err != nil || p.Gender != want {
			t.Errorf("stored %q: profile %+v, error %v, want %q", stored, p, err, want)
		}
	}
}

func TestSetUserProfileFieldsIfNull_RunningFTP(t *testing.T) {
	pool := testdb.Open(t)
	db := &database.DB{Pool: pool}
	user := trainingZonesTestUser(t, pool)
	for _, ftp := range []int{310, 290} { // only the first one fills the gap
		if err := db.SetUserProfileFieldsIfNull(t.Context(), user, &model.UserProfileImport{RunningFTP: ftp}); err != nil {
			t.Fatal(err)
		}
	}
	zones, err := db.GetTrainingZones(t.Context(), user, nil, nil)
	if err != nil || len(zones) != 1 || zones[0].Sport != model.FITSportRunning || zones[0].ZoneType != model.ZoneTypeProfile || *zones[0].FunctionalThresholdPower != 310 {
		t.Fatalf("zones %+v, error %v, want 310 W for running", zones, err)
	}
	if p, err := db.GetUserProfile(t.Context(), user); err != nil || p.FtpW != nil {
		t.Errorf("profile %+v, error %v, want no FTP", p, err)
	}
}
