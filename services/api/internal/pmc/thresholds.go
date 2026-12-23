package pmc

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// Thresholds contains resolved threshold values for TSS computation.
// Each field is resolved independently through a 4-level cascade.
type Thresholds struct {
	LTHR           int               `json:"lthr"`
	FTP            int               `json:"ftp"`
	MaxHR          int               `json:"max_hr"`
	RestingHR      int               `json:"resting_hr"`
	SpeedThreshold *float64          `json:"speed_threshold,omitempty"`
	Sources        map[string]string `json:"sources"`
}

// DefaultFields returns the list of fields using heuristic defaults.
func (t *Thresholds) DefaultFields() []string {
	var fields []string
	for k, v := range t.Sources {
		if strings.HasPrefix(v, "heuristic") {
			fields = append(fields, k)
		}
	}
	sort.Strings(fields)
	return fields
}

// EffectiveThresholds resolves the thresholds for activities of a sport, each
// one on its own:
//  1. training zones, in the order of zoneThreshold
//  2. resting HR only: health_daily_summary for the activity date, the daily
//     value before the platform's seven-day mean
//  3. user profile (lthr_bpm, ftp_w, EffectiveMaxHR, resting_hr_bpm)
//  4. heuristics (LTHR=88% MaxHR, FTP=200W); MaxHR and RestingHR have
//     defaults of the profile
//
// SpeedThreshold (CSS/FTPace) comes from training zones only; nil if not set.
func EffectiveThresholds(ctx context.Context, db *database.DB, userID string,
	sport, subSport int16, activityDate time.Time) (*Thresholds, error) {

	return activityThresholds(ctx, db, userID, "", sport, subSport, activityDate)
}

func activityThresholds(ctx context.Context, db *database.DB, userID, activityID string,
	sport, subSport int16, startedAt time.Time) (*Thresholds, error) {
	t := &Thresholds{
		Sources: make(map[string]string),
	}
	zones, err := db.GetTrainingZones(ctx, userID, &sport, nil)
	if err != nil {
		return nil, err
	}
	profile, err := db.GetUserProfile(ctx, userID)
	if err != nil {
		return nil, err
	}

	if v, z := zoneThreshold(zones, sport, subSport, model.ZoneTypeHR, func(z *model.TrainingZone) *int16 { return z.ThresholdHeartRate }); z != nil {
		t.LTHR, t.Sources["lthr"] = int(v), zoneSource(z)
	} else if profile.LthrBpm != nil && *profile.LthrBpm > 0 {
		t.LTHR, t.Sources["lthr"] = *profile.LthrBpm, "user_profile"
	}
	if v, z := zoneThreshold(zones, sport, subSport, model.ZoneTypeHR, func(z *model.TrainingZone) *int16 { return z.MaxHeartRate }); z != nil {
		t.MaxHR, t.Sources["max_hr"] = int(v), zoneSource(z)
	} else {
		t.MaxHR, t.Sources["max_hr"] = profile.EffectiveMaxHR(), "user_profile"
	}
	if v, z := zoneThreshold(zones, sport, subSport, model.ZoneTypeSpeed, func(z *model.TrainingZone) *float32 { return z.ThresholdSpeedMps }); z != nil {
		speed := float64(v)
		t.SpeedThreshold, t.Sources["speed_threshold"] = &speed, zoneSource(z)
	}
	ftp := EffectiveFTP(zones, profile, sport, subSport)
	t.FTP = ftp.Watts
	switch {
	case ftp.zone != nil:
		t.Sources["ftp"] = zoneSource(ftp.zone)
	case ftp.Origin == FTPFromProfile:
		t.Sources["ftp"] = "user_profile"
	default:
		t.Sources["ftp"] = fmt.Sprintf("heuristic:%dW", defaultFTP)
	}

	dateStr, err := db.ActivityDay(ctx, userID, activityID, startedAt)
	if err != nil {
		return nil, err
	}
	summaries, err := db.GetHealthDailySummaries(ctx, userID, dateStr, dateStr)
	if err != nil {
		return nil, err
	}
	if len(summaries) > 0 {
		if daily := summaries[0].RestingHeartRate; daily != nil && *daily > 0 {
			t.RestingHR = *daily
			t.Sources["resting_hr"] = "health_daily_summary:" + dateStr
		} else if mean := summaries[0].RestingHeartRate7dAvg; mean != nil && *mean > 0 {
			t.RestingHR = *mean
			t.Sources["resting_hr"] = "health_daily_summary_7d_avg:" + dateStr
		}
	}
	if t.RestingHR == 0 {
		t.RestingHR = profile.EffectiveRestingHR()
		t.Sources["resting_hr"] = "user_profile"
	}

	if t.LTHR == 0 {
		t.LTHR = int(float64(t.MaxHR) * 0.88)
		t.Sources["lthr"] = fmt.Sprintf("heuristic:88%%_of_%d", t.MaxHR)
	}
	return t, nil
}

// zoneThreshold returns the threshold that applies to activities of a sport
// and sub-sport, with the zones that hold it, or nil if there is none. This is
// the only place that ranks zones; calculation and display build on it:
//  1. zones the user entered, of the type the threshold belongs to
//  2. imported zones of that type
//  3. the other zones
//  4. the value from the profile of an export or an activity file
//
// Within each of them the sub-sport comes before the sport as a whole. The
// editor saves a threshold only with zones of its own type, so one that sits in
// other zones comes from a device, even if the user entered those zones.
//
// matchSportZones in the frontend applies the same order to the map colours.
func zoneThreshold[N int16 | int32 | float32](zones []model.TrainingZone, sport, subSport int16, zoneType string, value func(*model.TrainingZone) *N) (N, *model.TrainingZone) {
	var (
		best     *model.TrainingZone
		bestRank [2]int
	)
	for i := range zones {
		z := &zones[i]
		if v := value(z); v == nil || *v <= 0 || z.Sport != sport || z.SubSport != 0 && z.SubSport != subSport {
			continue
		}
		var rank [2]int
		switch {
		case z.ZoneType == zoneType && z.SourceType == model.ZoneSourceManual:
		case z.ZoneType == zoneType:
			rank[0] = 1
		case z.ZoneType != model.ZoneTypeProfile:
			rank[0] = 2
		default:
			rank[0] = 3
		}
		if z.SubSport != subSport {
			rank[1] = 1
		}
		if best == nil || slices.Compare(rank[:], bestRank[:]) < 0 {
			best, bestRank = z, rank
		}
	}
	if best == nil {
		return 0, nil
	}
	return *value(best), best
}

func zoneSource(z *model.TrainingZone) string {
	if z.SubSport == 0 {
		return fmt.Sprintf("training_zones:%d/generic", z.Sport)
	}
	return fmt.Sprintf("training_zones:%d/%d", z.Sport, z.SubSport)
}

// Origins of an FTP.
const (
	FTPFromZones   = "zones"
	FTPFromProfile = "profile"
	FTPDefault     = "default"
)

const defaultFTP = 200

// FTP is the functional threshold power the training load of a sport uses.
type FTP struct {
	Watts  int    `json:"watts"`
	Origin string `json:"origin"`
	// ZoneType, SubSport and SourceType describe the zones that hold the value.
	ZoneType   string `json:"zone_type,omitempty"`
	SubSport   int16  `json:"sub_sport,omitempty"`
	SourceType string `json:"source_type,omitempty"`

	zone *model.TrainingZone
}

// EffectiveFTP returns the FTP for activities of a sport: from the training
// zones in the order of zoneThreshold, then from the profile, then a default.
func EffectiveFTP(zones []model.TrainingZone, profile *model.UserProfile, sport, subSport int16) FTP {
	if v, z := zoneThreshold(zones, sport, subSport, model.ZoneTypePower, func(z *model.TrainingZone) *int32 { return z.FunctionalThresholdPower }); z != nil {
		return FTP{Watts: int(v), Origin: FTPFromZones, ZoneType: z.ZoneType, SubSport: z.SubSport, SourceType: z.SourceType, zone: z}
	}
	if profile != nil && profile.FtpW != nil && *profile.FtpW > 0 {
		return FTP{Watts: *profile.FtpW, Origin: FTPFromProfile}
	}
	return FTP{Watts: defaultFTP, Origin: FTPDefault}
}

// MeasuredByPower reports whether the FTP matters for a FIT sport that has no
// value of its own: running and all kinds of cycling.
func MeasuredByPower(sportID int16) bool {
	name := fitimport.SportToString(typedef.Sport(sportID))
	return name == "running" || sport.IsCycling(name)
}

// EstimatedThresholds lists the thresholds for which the training load of a
// user falls back to estimates. The FTP counts as estimated if one of the
// user's sports that are measured by power has none.
func EstimatedThresholds(ctx context.Context, db *database.DB, userID string) ([]string, error) {
	t, err := EffectiveThresholds(ctx, db, userID, 0, 0, time.Now())
	if err != nil {
		return nil, err
	}
	fields := t.DefaultFields()
	if !slices.Contains(fields, "ftp") {
		return fields, nil // the profile has a value for every sport
	}
	zones, err := db.GetTrainingZones(ctx, userID, nil, nil)
	if err != nil {
		return nil, err
	}
	sports, err := db.GetAllTrainingZoneSports(ctx, userID)
	if err != nil {
		return nil, err
	}
	sports = slices.DeleteFunc(sports, func(id int16) bool { return !MeasuredByPower(id) })
	if len(sports) > 0 && !slices.ContainsFunc(sports, func(id int16) bool { return EffectiveFTP(zones, nil, id, 0).Origin == FTPDefault }) {
		fields = slices.DeleteFunc(fields, func(f string) bool { return f == "ftp" })
	}
	return fields, nil
}
