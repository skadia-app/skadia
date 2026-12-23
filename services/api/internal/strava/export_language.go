package strava

import (
	"cmp"
	"errors"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

// importdiag knows both texts as fixed reasons.
var (
	// errUnsupportedLanguage reports an export whose column names are neither
	// German nor English.
	errUnsupportedLanguage = errors.New("unsupported export language")
	errUnknownColumns      = errors.New("unsupported format")
)

// checkColumns verifies that a file with data rows has at least one of the
// given names for every column its importer cannot work without. Files that
// are missing or unreadable pass: their importer reports them itself.
func checkColumns(src ExportSource, file string, columns ...[]string) error {
	rows, err := src.ReadCSV(file)
	if err != nil || len(rows) < 2 {
		return nil
	}
	return requireColumns(rows[0], columns)
}

// requireColumns returns errUnknownColumns unless the header has at least one
// of the given names for every column.
func requireColumns(header []string, columns [][]string) error {
	present := make(map[string]bool, len(header))
	for name := range CSVHeader(header) {
		present[name] = true
		present[strings.ToLower(name)] = true // routes.csv is read in any case
	}
	for _, names := range columns {
		found := false
		for _, name := range names {
			found = found || present[name]
		}
		if !found {
			return errUnknownColumns
		}
	}
	return nil
}

// CheckSource decides for the whole export: all of its files share a language,
// and every export lists the activities. The other modules only answer for
// their own files, where a renamed column must not stop the rest.
func (*ActivitiesImporter) CheckSource(src ExportSource) error {
	if checkColumns(src, "activities.csv",
		[]string{"Aktivitäts-ID"}, []string{"Aktivitätsdatum"}, []string{"Aktivitätsart"}) != nil {
		return importutil.FatalError(errUnsupportedLanguage)
	}
	return nil
}

// The import leaves out and reports each gear file without its columns
// (exportRows). Only an export without any other gear fails as a whole.
func (*GearImporter) CheckSource(src ExportSource) error {
	var failed error
	for file, columns := range gearColumns {
		rows, err := src.ReadCSV(file)
		if err != nil || len(rows) < 2 {
			continue
		}
		if failed = checkColumns(src, file, columns...); failed == nil {
			return nil
		}
	}
	return failed
}

// Every profile column is optional, but one of them has to be readable.
func (*ProfileImporter) CheckSource(src ExportSource) error {
	return cmp.Or(
		checkColumns(src, "profile.csv", []string{"Geschlecht", "Gewicht"}),
		checkColumns(src, "general_preferences.csv",
			[]string{"Geburtsdatum", "Gewicht", "Funktionale Schwellenleistung", "Maximale Herzfrequenz"}),
	)
}

func (*MediaImporter) CheckSource(src ExportSource) error {
	return checkColumns(src, "media.csv", []string{"Medien-Dateiname"})
}

func (*RoutesImporter) CheckSource(src ExportSource) error {
	return checkColumns(src, "routes.csv", routeNameColumns, routeFileColumns)
}
