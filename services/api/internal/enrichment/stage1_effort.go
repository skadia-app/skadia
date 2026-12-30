package enrichment

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/pmc"
)

func addStage1TRIMP(fields map[string]any, data *model.ActivityData, profile *model.UserProfile, mode stage1Mode) {
	// TRIMP calculation (requires HR stream)
	var hrStream []int
	for _, s := range data.Streams {
		if s.HeartRate != nil && *s.HeartRate > 0 {
			hrStream = append(hrStream, int(*s.HeartRate))
		}
	}
	if len(hrStream) > 30 {
		maxHR := profile.EffectiveMaxHR()
		restingHR := profile.EffectiveRestingHR()
		trimp := pmc.CalculateTRIMP(hrStream, restingHR, maxHR)
		if trimp > 0 {
			// This estimate is only an input for intensity. Coordinated runs
			// publish TRIMP through the final load calculation.
			if mode == stage1Standalone {
				fields["trimp"] = trimp
			}
			data.TRIMP = trimp
		}
	}
}

func addStage1Decoupling(ctx context.Context, db *database.DB, activityID string, data *model.ActivityData, fields map[string]any) error {
	// Without a stream (a merge derives the value on its own) nothing can be
	// said. With one, an effort that is not steady clears an older value.
	if len(data.Streams) > 0 {
		kind, err := db.GetRecordingKind(ctx, activityID)
		if err != nil {
			slog.Warn("stage1: aerobic decoupling skipped", "activity_id", activityID, "error", err)
			return err
		}
		streams := slices.Clone(data.Streams)
		// Trims and splits narrow the window and keep the whole stream.
		window := editor.Window{}.Within(editor.ParsedTiming(data).Window)
		window.FillPower(streams, kind)
		fields["aerobic_decoupling"] = AerobicDecoupling(window.Filter(streams))
	}

	return nil
}

func addStage1Intensity(ctx context.Context, db *database.DB, userID, activityID string, data *model.ActivityData, profile *model.UserProfile, profileErr error, fields map[string]any) error {
	var sourceErr error
	// Without the zones or the profile the FTP is unknown. An intensity based
	// on another one would stay.
	ftp, ftpErr := pmc.FTP{}, error(nil)
	if data.NormalizedPowerW > 0 {
		zones, err := db.GetTrainingZones(ctx, userID, &data.FitSportID, nil)
		if err != nil {
			slog.Warn("stage1: could not load training zones", "activity_id", activityID, "error", err)
			sourceErr = err
		}
		ftp, ftpErr = pmc.EffectiveFTP(zones, profile, data.FitSportID, data.FitSubSportID), errors.Join(profileErr, err)
	}
	if tag := intensityTag(data, ftp); tag != "" && ftpErr == nil {
		fields["intensity"] = tag
	}

	return sourceErr
}

// intensityTag rates an activity by its power relative to the FTP. Without a
// known FTP the load describes the intensity.
func intensityTag(data *model.ActivityData, ftp pmc.FTP) string {
	if ftp.Watts > 0 && ftp.Origin != pmc.FTPDefault {
		// The factor itself is derivable from NP/FTP in the frontend — not stored separately
		switch factor := data.NormalizedPowerW / float64(ftp.Watts); {
		case factor < 0.65:
			return "locker"
		case factor < 0.80:
			return "aerob"
		case factor < 0.95:
			return "schwellenbereich"
		default:
			return "hochintensiv"
		}
	}
	if data.MovingTimeS <= 0 {
		return ""
	}
	// Prefer a positive TSS, otherwise use a positive TRIMP.
	for _, load := range [...]float64{data.TSS, data.TRIMP} {
		if load > 0 { // also leaves out NaN
			switch perHour := load / (float64(data.MovingTimeS) / 3600.0); {
			case perHour < 60:
				return "locker"
			case perHour < 100:
				return "moderat"
			default:
				return "hochintensiv"
			}
		}
	}
	return ""
}

// Intensity returns intensity category based on heart rate zones.
// Returns: locker (< 60% max), moderat (60-80% max), intensiv (> 80% max)
func Intensity(avgHR, maxHR float64) string {
	if maxHR <= 0 || avgHR <= 0 {
		return ""
	}
	ratio := avgHR / maxHR
	switch {
	case ratio < 0.6:
		return "locker"
	case ratio < 0.8:
		return "moderat"
	default:
		return "" // needs better criteria: power zones, TSS, training type — see roadmap
	}
}

// PowerRatioFields returns the activity fields derived from the power totals:
// the variability index and the efficiency factor. A ratio without its inputs is
// left out.
func PowerRatioFields(avgPowerW, normalizedPowerW, avgHeartRate float64) map[string]any {
	fields := map[string]any{}
	if normalizedPowerW > 0 && avgPowerW > 0 {
		fields["variability_index"] = normalizedPowerW / avgPowerW
	}
	if avgPowerW > 0 && avgHeartRate > 0 {
		fields["efficiency_factor"] = avgPowerW / avgHeartRate
	}
	return fields
}
