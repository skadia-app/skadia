package strava

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestUnreadableColumnsStopTheExportOrTheirModule(t *testing.T) {
	german := map[string][][]string{
		"activities.csv": {{"Aktivitäts-ID", "Aktivitätsdatum", "Aktivitätsart"}, {"1", "01.05.2025, 07:30:00", "Lauf"}},
		"bikes.csv":      {{"Fahrradname"}, {"Example bike"}},
		"components.csv": {{"Fahrradname", "Komponentenart"}, {"Example bike", "Kette"}},
		"profile.csv":    {{"Gewicht"}, {"70.0"}},
		"media.csv":      {{"Medien-Dateiname"}, {"media/example.jpg"}},
		"routes.csv":     {{"Routenname", "Routendateiname"}, {"Example route", "routes/1.gpx"}},
	}
	english := map[string][][]string{
		"activities.csv": {{"Activity ID", "Activity Date", "Activity Type"}, {"1", "May 1, 2025, 7:30:00 AM", "Run"}},
		"shoes.csv":      {{"Shoe Name"}, {"Example shoe"}},
		"routes.csv":     {{"Route Name", "Route Filename"}, {"Example route", "routes/1.gpx"}},
	}
	with := func(file string, rows [][]string) map[string][][]string {
		files := map[string][][]string{file: rows}
		for name, r := range german {
			if name != file {
				files[name] = r
			}
		}
		return files
	}
	french := [][]string{{"ID de l'activité", "Date de l'activité", "Type d'activité", "Distance"}, {"1", "1 mai 2025", "Course", "5"}}

	for _, tc := range []struct {
		name    string
		files   map[string][][]string
		modules []string
		want    string
	}{
		{"german", german, nil, ""},
		{"english", english, nil, ""},
		{"no files", nil, nil, ""},
		{"header only", map[string][][]string{"activities.csv": french[:1]}, nil, ""},
		{"activities", with("activities.csv", french), nil, "activities: unsupported export language"},
		{"activities selected", with("activities.csv", french), []string{"activities"}, "activities: unsupported export language"},
		{"activities not selected", with("activities.csv", french), []string{"routes"}, ""},
		{"gear", map[string][][]string{"activities.csv": german["activities.csv"], "shoes.csv": {{"Nom"}, {"Example"}}}, nil, "gear: unsupported format"},
		{"components", map[string][][]string{"activities.csv": german["activities.csv"], "components.csv": {{"Fahrradname", "Type"}, {"Example bike", "Chaîne"}}}, nil, "gear: unsupported format"},
		// The import leaves out this file only, see TestGearImporterMissingColumns.
		{"one of the gear files", with("shoes.csv", [][]string{{"Nom"}, {"Example"}}), nil, ""},
		{"gear not selected", with("shoes.csv", [][]string{{"Nom"}, {"Example"}}), []string{"activities"}, ""},
		{"profile", with("profile.csv", [][]string{{"Sexe", "Poids"}, {"Homme", "70.0"}}), []string{"profile"}, "profile: unsupported format"},
		{"media", with("media.csv", [][]string{{"Fichier"}, {"media/example.jpg"}}), []string{"media"}, "media: unsupported format"},
		{"routes", with("routes.csv", [][]string{{"Nom de l'itinéraire", "Fichier"}, {"Example", "1.gpx"}}), []string{"routes"}, "routes: unsupported format"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			var ran []string
			for _, imp := range []DataImporter{
				&ProfileImporter{}, &GearImporter{}, &ActivitiesImporter{}, &MediaImporter{}, &RoutesImporter{},
			} {
				reg.Register(checkedModule{DataImporter: imp, ran: &ran})
			}
			report, err := reg.RunModules(t.Context(), tc.modules, ImportParams{Source: memorySource{files: tc.files}})
			errs := report.Errors
			if tc.want == "" {
				if err != nil || len(errs) != 0 {
					t.Fatalf("readable export stopped: %v, %v", errs, err)
				}
				return
			}
			// Only the activities stop the import; any other module fails alone.
			stops := strings.HasPrefix(tc.want, "activities:")
			if errors.Is(err, importutil.ErrFatalImport) != stops || (err != nil) != stops || !slices.Equal(errs, []string{tc.want}) {
				t.Fatalf("got %q, %v, want %q", errs, err, tc.want)
			}
			module, _, _ := strings.Cut(tc.want, ":")
			if slices.Contains(ran, module) || (stops && len(ran) != 0) || (!stops && tc.modules == nil && len(ran) == 0) {
				t.Fatalf("modules that ran: %v", ran)
			}
		})
	}
}

// checkedModule keeps the real column check and only records the import.
type checkedModule struct {
	DataImporter
	ran *[]string
}

func (m checkedModule) CheckSource(src ExportSource) error {
	return m.DataImporter.(interface{ CheckSource(ExportSource) error }).CheckSource(src)
}

func (m checkedModule) Import(ctx context.Context, _ ImportParams) (*ImportResult, error) {
	*m.ran = append(*m.ran, m.Name())
	return &ImportResult{}, nil
}

func TestMissingColumnsAreEmpty(t *testing.T) {
	hdr := CSVHeader([]string{"Aktivitäts-ID", "Name der Aktivität"})
	row := []string{"12345", "Example run"}
	if got := hdrVal(row, hdr, "Kalorien"); got != "" {
		t.Fatalf("missing column = %q, want empty instead of the activity ID", got)
	}
	if got := hdrVal(row, hdr, "Name der Aktivität"); got != "Example run" {
		t.Fatalf("present column = %q", got)
	}
}

// Every optional column is missing, so nothing may come from the first one.
func TestActivityFromMinimalColumns(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	svc := importer.NewService(db, nil, nil)
	defer svc.Close()
	src := memorySource{files: map[string][][]string{"activities.csv": {
		{"Activity ID", "Activity Date", "Activity Type"}, {"77", "Aug 10, 2025, 7:00:00 AM", "Ride"},
	}}}
	result, err := (&ActivitiesImporter{}).Import(t.Context(), ImportParams{Source: src, DB: db, UserID: userID, ImportService: svc})
	if err != nil || len(result.Errors) != 0 || result.Imported != 1 {
		t.Fatalf("import = %+v, error %v", result, err)
	}
	var empty bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT title IS NULL AND description IS NULL AND COALESCE(distance_m, 0) = 0
		AND COALESCE(total_calories, 0) = 0 AND COALESCE(elevation_gain_m, 0) = 0 AND COALESCE(max_heart_rate, 0) = 0
		AND COALESCE(avg_heart_rate, 0) = 0 AND COALESCE(elapsed_time_s, 0) = 0 AND COALESCE(avg_temperature_c, 0) = 0
		AND NOT is_commute FROM activities WHERE user_id = $1`, userID).Scan(&empty); err != nil || !empty {
		t.Fatalf("missing columns left empty = %v, error %v", empty, err)
	}
}
