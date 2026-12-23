package strava

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// ProfileImporter reads user profile data from profile.csv and general_preferences.csv.
//
// profile.csv columns (German):
//
//	ID des Sportlers, E-Mail-Adresse, Vorname, Nachname, Geschlecht, Beschreibung,
//	Gewicht, Stadt, Bundesland (optional), Land, ...
//
// general_preferences.csv columns (German):
//
//	Geburtsdatum, Gewicht, Funktionale Schwellenleistung, Maximale Herzfrequenz, ...
type ProfileImporter struct{}

func (p *ProfileImporter) Name() string { return "profile" }
func (p *ProfileImporter) Description() string {
	return "Nutzerprofil (Geburtstag, Gewicht, FTP, max. HR)"
}
func (p *ProfileImporter) Priority() int { return 10 }

func (p *ProfileImporter) Detect(src ExportSource) (bool, int, error) {
	if src.Exists("profile.csv") {
		return true, 1, nil
	}
	return false, 0, nil
}

func (p *ProfileImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}
	imp := &model.UserProfileImport{}
	var birthDate string

	// --- 1. profile.csv ---
	if rows, err := params.Source.ReadCSV("profile.csv"); err == nil && len(rows) >= 2 {
		hdr := CSVHeader(rows[0])
		row := rows[1]

		// Gender: "Männlich" / "Weiblich"
		if idx, ok := hdr["Geschlecht"]; ok {
			g := colVal(row, idx)
			switch {
			case strings.EqualFold(g, "Männlich") || strings.EqualFold(g, "Mannlich") || strings.EqualFold(g, "Male"):
				imp.Gender = "male"
			case strings.EqualFold(g, "Weiblich") || strings.EqualFold(g, "Female"):
				imp.Gender = "female"
			}
		}

		// Weight from profile: "84.0" (kg) or "180.0" (could be lb depending on prefs).
		// profile.csv weight has no unit suffix — assume kg (Strava stores kg internally).
		if idx, ok := hdr["Gewicht"]; ok {
			if w, ok2 := parseNumber(colVal(row, idx)); ok2 && w > 0 {
				imp.WeightKg = float32(w)
			}
		}
	} else if err != nil {
		result.Fail(importutil.FailedFileUnreadable, "profile.csv", "profile file 1 (csv): "+importutil.SafeErrorReason(err))
	}

	// --- 2. general_preferences.csv ---
	if rows, err := params.Source.ReadCSV("general_preferences.csv"); err == nil && len(rows) >= 2 {
		hdr := CSVHeader(rows[0])
		row := rows[1]

		// Birth date: "01.01.1980" (German) or "Jan 1, 1980" (English)
		if idx, ok := hdr["Geburtsdatum"]; ok {
			dateStr := colVal(row, idx)
			var parsed bool
			for _, layout := range []string{
				"02.01.2006",      // German: DD.MM.YYYY
				"Jan 2, 2006",     // English: Mon D, YYYY
				"January 2, 2006", // English long
				"2006-01-02",      // ISO
			} {
				if t, err := time.Parse(layout, dateStr); err == nil {
					birthDate = t.Format("2006-01-02")
					parsed = true
					break
				}
			}
			if !parsed && dateStr != "" {
				result.Fail(importutil.FailedEntryInvalid, "", "profile file 2 (csv): invalid timestamp format")
			}
		}

		// Weight: "70,0 kg" (German) or "150.0 lb" (English Imperial).
		// parseWeightToKg handles kg/lb suffix and converts to kg.
		if idx, ok := hdr["Gewicht"]; ok {
			weightStr := colVal(row, idx)
			if w, ok2 := parseWeightToKg(weightStr); ok2 && w > 0 && imp.WeightKg == 0 {
				imp.WeightKg = float32(w)
			}
		}

		// FTP: "200 W" → strip " W"
		if idx, ok := hdr["Funktionale Schwellenleistung"]; ok {
			ftpStr := colVal(row, idx)
			ftpStr = strings.ReplaceAll(ftpStr, " W", "")
			ftpStr = strings.ReplaceAll(ftpStr, "W", "")
			if ftp, ok2 := parseInt(ftpStr); ok2 && ftp > 0 {
				imp.FTP = ftp
			}
		}

		// Max HR: "185" or "193"
		if idx, ok := hdr["Maximale Herzfrequenz"]; ok {
			if hr, ok2 := parseInt(colVal(row, idx)); ok2 && hr > 0 {
				imp.MaxHR = hr
			}
		}
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		result.Fail(importutil.FailedFileUnreadable, "general_preferences.csv", "profile file 2 (csv): "+importutil.SafeErrorReason(err))
	}

	params.SaveProfile(ctx, result, imp, birthDate)
	return result, nil
}
