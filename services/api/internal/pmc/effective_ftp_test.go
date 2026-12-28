package pmc

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestEffectiveFTP(t *testing.T) {
	const device = "garmin_fit"
	zone := func(subSport int16, zoneType, source string, ftp int32) model.TrainingZone {
		return model.TrainingZone{Sport: 2, SubSport: subSport, ZoneType: zoneType, SourceType: source, FunctionalThresholdPower: &ftp}
	}
	profile := &model.UserProfile{FtpW: new(340)}
	for name, tc := range map[string]struct {
		zones    []model.TrainingZone
		profile  *model.UserProfile
		subSport int16
		want     FTP
	}{
		"power zones before heart rate zones": {
			zones:   []model.TrainingZone{zone(0, "hr", device, 330), zone(0, "power", device, 350)},
			profile: profile, want: FTP{Watts: 350, Origin: FTPFromZones, ZoneType: "power", SourceType: device},
		},
		"heart rate zones before the profile": {
			zones:   []model.TrainingZone{zone(0, "hr", device, 330)},
			profile: profile, want: FTP{Watts: 330, Origin: FTPFromZones, ZoneType: "hr", SourceType: device},
		},
		"other zones before imported profile data": {
			zones:   []model.TrainingZone{zone(0, "profile", "garmin", 300), zone(0, "thresholds", device, 320)},
			profile: profile, want: FTP{Watts: 320, Origin: FTPFromZones, ZoneType: "thresholds", SourceType: device},
		},
		"sub-sport before the sport": {
			zones:   []model.TrainingZone{zone(0, "power", device, 350), zone(7, "power", device, 360)},
			profile: profile, subSport: 7, want: FTP{Watts: 360, Origin: FTPFromZones, ZoneType: "power", SubSport: 7, SourceType: device},
		},
		"power zones of the sport before other zones of the sub-sport": {
			zones:   []model.TrainingZone{zone(0, "power", device, 350), zone(7, "hr", device, 360)},
			profile: profile, subSport: 7, want: FTP{Watts: 350, Origin: FTPFromZones, ZoneType: "power", SourceType: device},
		},
		"value of a device in own heart rate zones is no own entry": {
			zones:   []model.TrainingZone{zone(0, "hr", model.ZoneSourceManual, 330), zone(0, "power", device, 350)},
			profile: profile, want: FTP{Watts: 350, Origin: FTPFromZones, ZoneType: "power", SourceType: device},
		},
		"own entry before the sub-sport of a device": {
			zones:   []model.TrainingZone{zone(0, "power", model.ZoneSourceManual, 365), zone(7, "power", device, 360)},
			profile: profile, subSport: 7, want: FTP{Watts: 365, Origin: FTPFromZones, ZoneType: "power", SourceType: model.ZoneSourceManual},
		},
		"zones of another sub-sport do not count": {
			zones:   []model.TrainingZone{zone(8, "power", model.ZoneSourceManual, 370)},
			profile: profile, subSport: 7, want: FTP{Watts: 340, Origin: FTPFromProfile},
		},
		"zones without a value do not count": {
			zones:   []model.TrainingZone{zone(0, "power", device, 0), {Sport: 2, ZoneType: "hr"}},
			profile: profile, want: FTP{Watts: 340, Origin: FTPFromProfile},
		},
		"nothing known": {profile: &model.UserProfile{}, want: FTP{Watts: 200, Origin: FTPDefault}},
	} {
		got := EffectiveFTP(tc.zones, tc.profile, 2, tc.subSport)
		got.zone = nil
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
	if got := EffectiveFTP([]model.TrainingZone{zone(0, "power", device, 350)}, profile, 1, 0); got.Watts != 340 {
		t.Errorf("zones of another sport: got %+v, want the profile", got)
	}
}

// Heart rate and speed thresholds follow the order of the FTP.
func TestEffectiveThresholds_ZonesOrder(t *testing.T) {
	pool := testdb.Open(t)
	db := strictDB(t)
	user, other := insertCurveUser(t, pool), insertCurveUser(t, pool)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO training_zones (user_id, sport, sub_sport, zone_type, source_type, threshold_heart_rate, max_heart_rate, threshold_speed_mps) VALUES
			($1, 2, 0, 'hr', 'garmin_fit', 160, 190, NULL),
			($1, 2, 0, 'power', 'manual_override', 150, 180, 9),
			($1, 2, 7, 'power', 'garmin_fit', 151, 181, 8),
			($1, 2, 7, 'speed', 'garmin_fit', 152, 182, 7),
			($2, 2, 0, 'hr', 'manual_override', 111, 122, 3)`, user, other); err != nil {
		t.Fatal(err)
	}
	got, err := EffectiveThresholds(dbaccount.As(t.Context(), user), db, user, 2, 7, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if got.LTHR != 160 || got.MaxHR != 190 || got.SpeedThreshold == nil || *got.SpeedThreshold != 7 {
		t.Errorf("thresholds %+v, want 160 and 190 bpm from the heart rate zones and 7 m/s from the speed zones", got)
	}

	// Defaults must not stand in for values that cannot be read.
	for _, statement := range []string{"FROM training_zones", "ftp_w", "FROM health_daily"} {
		failing := strictDB(t, testdb.FailQueries(statement))
		if got, err := EffectiveThresholds(dbaccount.As(t.Context(), user), failing, user, 2, 7, time.Now()); !errors.Is(err, context.Canceled) {
			t.Errorf("failed read of %q: thresholds %+v, error %v, want that of the read", statement, got, err)
		}
	}
}

func TestEstimatedThresholds_FTP(t *testing.T) {
	pool := testdb.Open(t)
	db := strictDB(t)
	for name, tc := range map[string]struct {
		setup string
		want  bool
	}{
		"nothing known":                  {``, true},
		"value for the only power sport": {`INSERT INTO training_zones (user_id, sport, zone_type, source_type, functional_threshold_power) VALUES ($1, 1, 'profile', 'garmin', 370)`, false},
		"second power sport without a value": {`WITH z AS (INSERT INTO training_zones (user_id, sport, zone_type, source_type, functional_threshold_power) VALUES ($1, 1, 'profile', 'garmin', 370))
			INSERT INTO activities (user_id, sport_type, started_at, fit_sport_id) VALUES ($1, 'cycling', now(), 21)`, true},
		"hiking needs none": {`WITH z AS (INSERT INTO training_zones (user_id, sport, zone_type, source_type, functional_threshold_power) VALUES ($1, 1, 'profile', 'garmin', 370))
			INSERT INTO activities (user_id, sport_type, started_at, fit_sport_id) VALUES ($1, 'hiking', now(), 17)`, false},
		"profile": {`UPDATE users SET ftp_w = 250 WHERE id = $1`, false},
	} {
		user := insertCurveUser(t, pool)
		if tc.setup != "" {
			if _, err := pool.Exec(t.Context(), tc.setup, user); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		fields, err := EstimatedThresholds(dbaccount.As(t.Context(), user), db, user)
		if err != nil || slices.Contains(fields, "ftp") != tc.want {
			t.Errorf("%s: estimated %q, error %v, want the FTP in it: %v", name, fields, err, tc.want)
		}
	}
}
