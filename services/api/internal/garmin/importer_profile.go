package garmin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ProfileImporter reads user profile and bio-metric data from a Garmin export.
// Real Garmin export structure (DI_CONNECT/):
//   - DI-Connect-User/user_profile.json          — basic profile (userName, firstName, gender, birthDate)
//   - DI-Connect-Wellness/100000001_userBioMetricProfileData.json — height, weight, running FTP, LTHR, VO2Max
//   - DI-Connect-Wellness/*powerZones.json       — FTP by sport
type ProfileImporter struct{}

func (p *ProfileImporter) Name() string { return "profile" }
func (p *ProfileImporter) Description() string {
	return "Nutzerprofil (Geburtstag, Größe, Gewicht, FTP)"
}
func (p *ProfileImporter) Priority() int { return 10 }

// maxFTP is above every value a person can reach.
const maxFTP = 2000

const (
	profileGlob    = "DI-Connect-User/user_profile.json"
	bioProfileGlob = "DI-Connect-Wellness/*_userBioMetricProfileData.json"
	powerZonesGlob = "DI-Connect-Wellness/*powerZones.json"
)

func (p *ProfileImporter) Detect(src ExportSource) (bool, int, error) {
	for _, pattern := range []string{profileGlob, bioProfileGlob, powerZonesGlob} {
		files, err := exportFiles(src, pattern)
		if err != nil {
			return false, 0, err
		}
		if len(files) > 0 {
			return true, 1, nil
		}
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
	FunctionalThresholdPower  *float64 `json:"functionalThresholdPower"`  // watts for running (may arrive as float)
	LactateThresholdHeartRate *float64 `json:"lactateThresholdHeartRate"` // bpm (arrives as float e.g. 167.0)
	VO2Max                    *float64 `json:"vo2Max"`
}

// garminPowerZones matches an entry of DI_CONNECT/DI-Connect-Wellness/*powerZones.json
type garminPowerZones struct {
	Sport                    string   `json:"sport"` // e.g. "CYCLING", "RUNNING"
	FunctionalThresholdPower *float64 `json:"functionalThresholdPower"`
}

// readProfileFile reads the first file that matches pattern. number names the
// file in diagnostics. A missing file is not an error.
func readProfileFile[T any](src ExportSource, pattern string, number int, result *ImportResult) T {
	var content, none T
	files, err := exportFiles(src, pattern)
	if err == nil && len(files) == 0 {
		return none
	}
	name := pattern
	if err == nil {
		name = files[0]
		err = src.ReadJSON(name, &content)
	}
	if err != nil {
		result.Fail(importutil.FailedFileUnreadable, name, fmt.Sprintf("profile file %d (json): %s", number, importutil.SafeErrorReason(err)))
		slog.Warn("garmin profile: cannot read file", "module", "profile", "file_index", number, "format", "json", "reason", importutil.LogReason(err))
		return none
	}
	return content
}

// exportedFTP returns whole watts, as older imports stored them, or 0 without
// a usable value.
func exportedFTP(watts *float64, file int, result *ImportResult) int {
	if watts == nil || *watts <= 0 {
		return 0
	}
	if *watts > maxFTP {
		result.Fail(importutil.FailedEntryInvalid, "", fmt.Sprintf("profile file %d (json): invalid format", file))
		return 0
	}
	return int(*watts)
}

func (p *ProfileImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}
	profile := readProfileFile[garminUserProfile](params.Source, profileGlob, 1, result)
	bioProfiles := readProfileFile[[]garminBioMetricProfile](params.Source, bioProfileGlob, 2, result)
	powerZones := readProfileFile[[]garminPowerZones](params.Source, powerZonesGlob, 3, result)

	imp := &model.UserProfileImport{}
	switch profile.Gender {
	case "MALE":
		imp.Gender = "male"
	case "FEMALE":
		imp.Gender = "female"
	}

	// Older imports stored the biometric value, which is the one for running,
	// as the FTP of the profile.
	var runningFTP, storedRunningFTP int
	if len(bioProfiles) > 0 {
		bio := bioProfiles[0]
		if bio.Height != nil && *bio.Height > 0 {
			imp.HeightCm = int(*bio.Height)
		}
		if bio.Weight != nil && *bio.Weight > 0 {
			imp.WeightKg = float32(*bio.Weight / 1000.0) // Garmin stores weight in grams
		}
		runningFTP = exportedFTP(bio.FunctionalThresholdPower, 2, result)
		storedRunningFTP = runningFTP
		if bio.LactateThresholdHeartRate != nil && *bio.LactateThresholdHeartRate > 0 {
			imp.LTHR = int(*bio.LactateThresholdHeartRate)
		}
	}
	for _, zones := range powerZones {
		sport := strings.ToUpper(zones.Sport)
		if sport != "CYCLING" && sport != "RUNNING" {
			continue
		}
		switch ftp := exportedFTP(zones.FunctionalThresholdPower, 3, result); {
		case ftp == 0:
		case sport == "CYCLING":
			imp.FTP = ftp
		default:
			runningFTP = ftp
		}
	}

	if profile.BirthDate != "" {
		if _, err := time.Parse("2006-01-02", profile.BirthDate); err != nil {
			result.Fail(importutil.FailedEntryInvalid, "", "profile file 1 (json): invalid timestamp format")
			profile.BirthDate = ""
		}
	}
	params.SaveProfile(ctx, result, imp, profile.BirthDate)
	if runningFTP > 0 || imp.FTP > 0 {
		if err := saveFTP(ctx, params, result, runningFTP, storedRunningFTP, imp.FTP); err != nil {
			result.Imported = 0
			result.Fail(importutil.FailedEntryNotSaved, "", "profile 1: "+importutil.SafeErrorReason(err))
		} else if *imp == (model.UserProfileImport{}) && profile.BirthDate == "" {
			result.Imported = 1 // the running FTP was all there is
		}
	}
	return result, nil
}

// saveFTP stores the running FTP for running only and corrects the FTP of the
// profile if an older import put the running value there. That is certain only
// if both are the same and the export names one for cycling; in all other cases
// the profile stays as it is, and the account is told.
func saveFTP(ctx context.Context, params ImportParams, result *ImportResult, running, storedRunning, cycling int) error {
	var errs []error
	if running > 0 {
		errs = append(errs, params.DB.UpsertTrainingZones(ctx, &model.TrainingZone{
			UserID: params.UserID, Sport: model.FITSportRunning, ZoneType: model.ZoneTypeProfile,
			SourceType: "garmin", FunctionalThresholdPower: new(int32(running)),
		}))
	}
	if storedRunning > 0 && cycling > 0 {
		errs = append(errs, params.DB.ReplaceProfileFTP(ctx, params.UserID, storedRunning, cycling))
	}
	profile, err := params.DB.GetUserProfile(ctx, params.UserID)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := errors.Join(errs...); err != nil || profile.FtpW == nil {
		return err
	}
	if stored := *profile.FtpW; stored != cycling {
		values := fmt.Sprintf("%d W", stored)
		if cycling > 0 {
			values += fmt.Sprintf(" ≠ %d W", cycling)
		}
		importutil.AddReview(&result.Review, importutil.ReviewProfileFTP, values)
	}
	return nil
}
