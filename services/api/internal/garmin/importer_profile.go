package garmin

import (
	"context"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ProfileImporter reads user profile and bio-metric data from a Garmin export.
// Real Garmin export structure (DI_CONNECT/):
//   - DI-Connect-User/user_profile.json          — basic profile (userName, firstName, gender, birthDate)
//   - DI-Connect-Wellness/100000001_userBioMetricProfileData.json — height, weight, FTP, LTHR, VO2Max
type ProfileImporter struct{}

func (p *ProfileImporter) Name() string { return "profile" }
func (p *ProfileImporter) Description() string {
	return "Nutzerprofil (Geburtstag, Größe, Gewicht, FTP)"
}
func (p *ProfileImporter) Priority() int { return 10 }

func (p *ProfileImporter) Detect(src ExportSource) (bool, int, error) {
	if src.Exists("DI_CONNECT/DI-Connect-User/user_profile.json") {
		return true, 1, nil
	}
	return false, 0, nil
}

// garminUserProfile matches DI_CONNECT/DI-Connect-User/user_profile.json
type garminUserProfile struct {
	Gender    string `json:"gender"`
	BirthDate string `json:"birthDate"` // e.g. "1980-06-15"
}

// garminBioMetricProfile matches DI_CONNECT/DI-Connect-Wellness/*_userBioMetricProfileData.json
type garminBioMetricProfile struct {
	Height                    *float64 `json:"height"`                    // cm
	Weight                    *float64 `json:"weight"`                    // grams (Garmin stores in grams)
	FunctionalThresholdPower  *float64 `json:"functionalThresholdPower"`  // watts (may arrive as float)
	LactateThresholdHeartRate *float64 `json:"lactateThresholdHeartRate"` // bpm (arrives as float e.g. 167.0)
	VO2Max                    *float64 `json:"vo2Max"`
}

func (p *ProfileImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	// 1. Basic profile
	var profile garminUserProfile
	if err := params.Source.ReadJSON("DI_CONNECT/DI-Connect-User/user_profile.json", &profile); err != nil {
		profile = garminUserProfile{}
		result.Fail(importutil.FailedFileUnreadable, "DI_CONNECT/DI-Connect-User/user_profile.json", "profile file 1 (json): "+importutil.SafeErrorReason(err))
		slog.Warn("garmin profile: cannot read user_profile.json", "module", "profile", "format", "json", "reason", importutil.LogReason(err))
	}

	// 2. Bio-metric profile (find by glob since the user ID prefix is unknown)
	var bioProfiles []garminBioMetricProfile
	bioFiles, _ := params.Source.FindFiles("DI_CONNECT/DI-Connect-Wellness/*_userBioMetricProfileData.json")
	if len(bioFiles) > 0 {
		if err := params.Source.ReadJSON(bioFiles[0], &bioProfiles); err != nil {
			bioProfiles = nil
			result.Fail(importutil.FailedFileUnreadable, bioFiles[0], "profile file 2 (json): "+importutil.SafeErrorReason(err))
			slog.Warn("garmin profile: cannot read bioMetricProfileData", "module", "profile", "format", "json", "reason", importutil.LogReason(err))
		}
	}

	if len(result.Errors) > 0 && profile == (garminUserProfile{}) && len(bioProfiles) == 0 {
		return result, nil
	}
	// Build UserProfileImport
	imp := &model.UserProfileImport{}

	if profile.Gender != "" {
		switch profile.Gender {
		case "MALE":
			imp.Gender = "male"
		case "FEMALE":
			imp.Gender = "female"
		}
	}

	if len(bioProfiles) > 0 {
		bio := bioProfiles[0]
		if bio.Height != nil && *bio.Height > 0 {
			imp.HeightCm = int(*bio.Height)
		}
		if bio.Weight != nil && *bio.Weight > 0 {
			imp.WeightKg = float32(*bio.Weight / 1000.0) // Garmin stores weight in grams
		}
		if bio.FunctionalThresholdPower != nil && *bio.FunctionalThresholdPower > 0 {
			imp.FTP = int(*bio.FunctionalThresholdPower)
		}
		if bio.LactateThresholdHeartRate != nil && *bio.LactateThresholdHeartRate > 0 {
			imp.LTHR = int(*bio.LactateThresholdHeartRate)
		}
	}

	if profile.BirthDate != "" {
		if _, err := time.Parse("2006-01-02", profile.BirthDate); err != nil {
			result.Fail(importutil.FailedEntryInvalid, "", "profile file 1 (json): invalid timestamp format")
			profile.BirthDate = ""
		}
	}
	params.SaveProfile(ctx, result, imp, profile.BirthDate)
	return result, nil
}
