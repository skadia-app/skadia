package database_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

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

func TestProfileImportKeepsHeartRate(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	user, other := trainingZonesTestUser(t, db.Pool), trainingZonesTestUser(t, db.Pool)
	if _, err := db.Pool.Exec(ctx, "UPDATE users SET max_hr_bpm=162 WHERE id=$1", other); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{user, other} {
		for _, bpm := range []int{173, 194} {
			if err := db.SetUserProfileFieldsIfNull(ctx, id, &model.UserProfileImport{MaxHR: bpm}); err != nil {
				t.Fatal(err)
			}
		}
	}
	p, err := db.GetUserProfile(ctx, user)
	if err != nil || p.MaxHrDetectedBpm == nil || *p.MaxHrDetectedBpm != 173 {
		t.Errorf("first imported maximum lost: %+v, %v", p, err)
	}
	p, err = db.GetUserProfile(ctx, other)
	if err != nil || p.MaxHrDetectedBpm != nil || p.MaxHrBpm == nil || *p.MaxHrBpm != 162 {
		t.Errorf("manual maximum was not respected: %+v, %v", p, err)
	}
}

func TestProfileImportFillsOnlyMissingRunningPower(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	ctx := t.Context()
	for _, source := range []string{"garmin", model.ZoneSourceManual} {
		user := trainingZonesTestUser(t, db.Pool)
		zone := model.TrainingZone{UserID: user, Sport: model.FITSportRunning, ZoneType: model.ZoneTypeProfile, SourceType: source, MaxHeartRate: new(int16(175))}
		if err := db.UpsertTrainingZones(ctx, &zone); err != nil {
			t.Fatal(err)
		}
		for _, ftp := range []int{295, 340} {
			if err := db.SetUserProfileFieldsIfNull(ctx, user, &model.UserProfileImport{RunningFTP: ftp}); err != nil {
				t.Fatal(err)
			}
		}
		check := func(want int32) {
			t.Helper()
			rows, err := db.GetTrainingZones(ctx, user, nil, nil)
			if err != nil || len(rows) != 1 {
				t.Fatalf("zones: %+v, %v", rows, err)
			}
			z := rows[0]
			if z.SourceType != source || z.FunctionalThresholdPower == nil || *z.FunctionalThresholdPower != want || z.MaxHeartRate == nil || *z.MaxHeartRate != 175 {
				t.Fatalf("want %s with %d W and 175 bpm, got %+v", source, want, z)
			}
		}
		check(295)
		zone.SourceType, zone.FunctionalThresholdPower = "garmin", new(int32(315))
		if err := db.UpsertTrainingZones(ctx, &zone); err != nil {
			t.Fatal(err)
		}
		check(315)
	}
}

func TestRaiseDetectedMaxHR(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := trainingZonesTestUser(t, db.Pool)
	for i, bpm := range []int{160, 185, 185, 170} {
		if updated, err := db.RaiseDetectedMaxHR(t.Context(), user, bpm); err != nil || updated != (i < 2) {
			t.Fatalf("bpm %d at step %d: updated %v, error %v", bpm, i, updated, err)
		}
	}
	p, err := db.GetUserProfile(t.Context(), user)
	if err != nil || p.MaxHrDetectedBpm == nil || *p.MaxHrDetectedBpm != 185 {
		t.Fatalf("want 185 bpm, got %+v, %v", p, err)
	}
}

func TestProfileImportConcurrentEdit(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	for name, values := range map[string]model.UserProfileImport{
		"gender": {Gender: "F"}, "birth": {BirthDate: time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)}, "height": {HeightCm: 171},
		"weight": {WeightKg: 64}, "resting": {RestingHR: 50}, "maximum": {MaxHR: 191},
		"threshold": {LTHR: 162}, "cycling": {FTP: 250}, "running": {RunningFTP: 300},
	} {
		t.Run(name, func(t *testing.T) {
			user := trainingZonesTestUser(t, db.Pool)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, `UPDATE users SET gender='M',birth_date='1994-06-02',height_cm=180,weight_kg=72,
				resting_hr_bpm=55,max_hr_bpm=172,lthr_bpm=157,ftp_w=225 WHERE id=$1`, user); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO training_zones(user_id,sport,sub_sport,zone_type,functional_threshold_power,source_type)
				VALUES($1,$2,0,$3,275,$4)`, user, model.FITSportRunning, model.ZoneTypeProfile, model.ZoneSourceManual); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- db.SetUserProfileFieldsIfNull(ctx, user, &values) }()
			// Each field must reach the locked row before the edit becomes visible.
			for blocked := false; !blocked; {
				select {
				case err := <-done:
					t.Fatalf("import did not wait for the edit: %v", err)
				default:
				}
				if err := db.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity
					WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, int32(tx.Conn().PgConn().PID())).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				time.Sleep(5 * time.Millisecond)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var kept bool
			if err := db.Pool.QueryRow(ctx, `SELECT gender='M' AND birth_date='1994-06-02' AND height_cm=180 AND weight_kg=72
				AND resting_hr_bpm=55 AND max_hr_bpm=172 AND max_hr_detected_bpm IS NULL AND lthr_bpm=157 AND ftp_w=225
				AND functional_threshold_power=275 FROM users u JOIN training_zones z ON u.id=z.user_id WHERE u.id=$1`, user).Scan(&kept); err != nil || !kept {
				t.Fatalf("manual edit lost: %v", err)
			}
		})
	}
}
