package fitimport

import (
	"slices"

	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func applyUserProfileAndZones(data *model.ActivityData, userProfile *mesgdef.UserProfile, zonesTarget *mesgdef.ZonesTarget) {
	// UserProfile + ZonesTarget import
	if userProfile != nil || zonesTarget != nil {
		imp := &model.RecordingProfile{RecordedAt: data.StartedAt}
		if userProfile != nil {
			if userProfile.Gender != typedef.GenderInvalid {
				switch userProfile.Gender {
				case typedef.GenderMale:
					imp.Gender = "M"
				case typedef.GenderFemale:
					imp.Gender = "F"
				}
			}
			if userProfile.Age != basetype.Uint8Invalid {
				imp.AgeYears = int(userProfile.Age)
			}
			if userProfile.Height != basetype.Uint8Invalid {
				// Height is in meters * 100, so raw value IS cm
				imp.HeightCm = int(userProfile.Height)
			}
			if userProfile.Weight != basetype.Uint16Invalid {
				imp.WeightKg = float32(userProfile.Weight) / 10.0
			}
			if userProfile.RestingHeartRate != basetype.Uint8Invalid {
				imp.RestingHR = int(userProfile.RestingHeartRate)
			}
			if userProfile.DefaultMaxHeartRate != basetype.Uint8Invalid {
				imp.MaxHR = int(userProfile.DefaultMaxHeartRate)
			}
		}
		if zonesTarget != nil {
			applyZonesTarget(&imp.UserProfileImport, zonesTarget, data.SportType)
		}
		data.RecordingProfile = imp
	}
}

// A zones_target has no sport or session identifier. Even multiple
// messages cannot distinguish running power from cycling power.
func discardAmbiguousFTP(legs []*model.ActivityData) {
	var cycling, running bool
	for _, leg := range legs {
		if p := leg.RecordingProfile; p != nil {
			cycling = cycling || p.FTP > 0
			running = running || p.RunningFTP > 0
		}
	}
	if cycling && running {
		for _, leg := range legs {
			if p := leg.RecordingProfile; p != nil {
				p.FTP, p.RunningFTP = 0, 0
			}
		}
	}
}

// applyZonesTarget takes over the thresholds of an activity of the given sport.
func applyZonesTarget(imp *model.UserProfileImport, zonesTarget *mesgdef.ZonesTarget, sportType string) {
	if zonesTarget.ThresholdHeartRate != basetype.Uint8Invalid {
		imp.LTHR = int(zonesTarget.ThresholdHeartRate)
	}
	if zonesTarget.FunctionalThresholdPower != basetype.Uint16Invalid {
		// The value belongs to the sport of the activity. The profile holds
		// the one for cycling; running power is higher.
		switch {
		case sportType == "running":
			imp.RunningFTP = int(zonesTarget.FunctionalThresholdPower)
		case sport.IsCycling(sportType):
			imp.FTP = int(zonesTarget.FunctionalThresholdPower)
		}
	}
	if zonesTarget.MaxHeartRate != basetype.Uint8Invalid {
		imp.MaxHR = max(imp.MaxHR, int(zonesTarget.MaxHeartRate))
	}
}

func applyFITVO2Max(data *model.ActivityData, maxMetData *mesgdef.MaxMetData) {
	// === FIT SDK — VO2max (max_met_data message) ===
	if maxMetData != nil {
		if maxMetData.Vo2Max != basetype.Uint16Invalid && maxMetData.Vo2Max > 0 {
			v := maxMetData.Vo2MaxScaled()
			data.Vo2MaxMlKgMin = &v
		}
		// CalibratedData: typedef.Bool, 1=true, 0=false, 2+=invalid.
		// Only set when explicitly calibrated — NULL means "no MaxMetData".
		if maxMetData.CalibratedData == 1 {
			t := true
			data.Vo2MaxCalibrated = &t
		}
		if maxMetData.HrSource != typedef.MaxMetHeartRateSourceInvalid {
			s := maxMetData.HrSource.String()
			data.Vo2MaxHrSource = &s
		}
		if maxMetData.SpeedSource != typedef.MaxMetSpeedSourceInvalid {
			s := maxMetData.SpeedSource.String()
			data.Vo2MaxSpeedSource = &s
		}
	}
}

func applySuuntoSessionMetrics(data *model.ActivityData, session *mesgdef.Session, fieldDescs []*mesgdef.FieldDescription) {
	// Extract Suunto session-level developer fields from the Session message
	// (where Suunto firmware writes estimated_vo2_max, peak_epoc, recovery_time),
	// falling back to a reverse scan over stream points if any value is still missing.
	data.SuuntoVO2max, data.SuuntoPeakEPOC, data.SuuntoRecoveryTimeH = extractSuuntoSessionDevFields(session, fieldDescs)
	if len(data.Streams) > 0 && (data.SuuntoVO2max == nil || data.SuuntoPeakEPOC == nil || data.SuuntoRecoveryTimeH == nil) {
		recoveryUnit := findDevFieldUnits(fieldDescs, "recovery_time")
		for _, v := range slices.Backward(data.Streams) {
			df := v.DeveloperFields
			if df == nil {
				continue
			}
			if v, ok := df["estimated_vo2_max"]; ok && data.SuuntoVO2max == nil {
				if f, ok := activityutil.DeveloperFieldNumber(v); ok {
					data.SuuntoVO2max = &f
				}
			}
			if v, ok := df["peak_epoc"]; ok && data.SuuntoPeakEPOC == nil {
				if f, ok := activityutil.DeveloperFieldNumber(v); ok {
					data.SuuntoPeakEPOC = &f
				}
			}
			if v, ok := df["recovery_time"]; ok && data.SuuntoRecoveryTimeH == nil {
				if f, ok := activityutil.DeveloperFieldNumber(v); ok {
					f = normalizeRecoveryTimeHours(f, recoveryUnit)
					data.SuuntoRecoveryTimeH = &f
				}
			}
			if data.SuuntoVO2max != nil && data.SuuntoPeakEPOC != nil && data.SuuntoRecoveryTimeH != nil {
				break
			}
		}
	}
}
