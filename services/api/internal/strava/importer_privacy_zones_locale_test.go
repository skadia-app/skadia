package strava

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestPrivacyZoneExportLanguages(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	for _, tc := range []struct {
		locale, csv string
	}{
		{"de", "Adresse,Radius,Breitengrad & Längengrad\n" +
			"Metric,\"0,400 Kilometer\",\"12,34\"\nShort,125 Meter,\"12,34\"\nImperial,\"0,25 Meilen\",\"12,34\"\n"},
		{"en", "Latitude & Longitude,Address,Radius\n" +
			"\"12,34\",Metric,0.400 kilometre\n\"12,34\",Short,125 metres\n\"12,34\",Imperial,0.25 Miles\n"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			user := insertStravaTestUser(t, db)
			src := writeTestStravaExport(t, "", tc.csv, nil)
			result, err := (&PrivacyZonesImporter{}).Import(t.Context(), ImportParams{Source: src, UserID: user, DB: db})
			if err != nil || result.Imported != 3 {
				t.Fatalf("import = %+v, %v", result, err)
			}
			for name, radius := range map[string]int{"Metric": 400, "Short": 125, "Imperial": 402} {
				var got int
				err := db.Pool.QueryRow(t.Context(), `SELECT radius_m FROM user_privacy_zones
					WHERE user_id=$1 AND name=$2 AND ST_X(center)=34 AND ST_Y(center)=12`, user, name).Scan(&got)
				if err != nil || got != radius {
					t.Errorf("%s radius = %d, %v, want %d", name, got, err, radius)
				}
			}
		})
	}
}

func TestPrivacyZoneKeepsExistingNames(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	user := insertStravaTestUser(t, db)
	_, err := db.Pool.Exec(t.Context(), `INSERT INTO user_privacy_zones(user_id,name,center,radius_m,is_active)
		VALUES ($1,'Edited',ST_SetSRID(ST_Point(11,22),4326),150,true),
		       ($1,'Disabled',ST_SetSRID(ST_Point(34,12),4326),250,false),
		       ($1,'Legacy',ST_SetSRID(ST_Point(34,12),4326),804,true)`, user)
	if err != nil {
		t.Fatal(err)
	}
	zones := "Address,Radius,Latitude & Longitude\n" +
		"Edited,250 m,\"12,34\"\nDisabled,250 m,\"12,34\"\nLegacy,0.5 miles,\"12,34\"\nNew,300 m,\"12,34\"\n"
	result, err := (&PrivacyZonesImporter{}).Import(t.Context(), ImportParams{
		Source: writeTestStravaExport(t, "", zones, nil), UserID: user, DB: db,
	})
	if err != nil || result.Skipped != 3 || result.Imported != 1 || len(result.Errors) != 0 {
		t.Fatalf("import = %+v, %v", result, err)
	}
	var unchanged bool
	err = db.Pool.QueryRow(t.Context(), `SELECT count(*)=4
		AND bool_or(name='Edited' AND ST_X(center)=11 AND ST_Y(center)=22 AND radius_m=150 AND is_active)
		AND bool_or(name='Disabled' AND NOT is_active)
		AND bool_or(name='Legacy' AND radius_m=804 AND is_active)
		AND bool_or(name='New' AND radius_m=300)
		FROM user_privacy_zones WHERE user_id=$1`, user).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("zone preservation = %v, %v", unchanged, err)
	}
}

type zoneImportActivityProbe struct {
	ActivitiesImporter
	called bool
}

func (p *zoneImportActivityProbe) Import(context.Context, ImportParams) (*ImportResult, error) {
	p.called = true
	return &ImportResult{}, nil
}

func TestPrivacyZoneUnreadableStopsBeforeActivities(t *testing.T) {
	const header = "Address,Radius,Latitude & Longitude\n"
	for _, tc := range []struct {
		name, csv string
		modules   []string
		abort     bool
	}{
		{"unknown columns", "Unknown,Radius,Location\nExample,100 m,\"12,34\"\n", nil, true},
		{"unknown unit", header + "Example,10 unknown,\"12,34\"\n", nil, true},
		{"bad csv", header + "Example,100 m\n", nil, true},
		{"truncated", "unreadable\n", nil, true},
		{"removed after scan", "", []string{"activities", "privacy_zones"}, true},
		{"not selected", header + "Example,10 unknown,\"12,34\"\n", []string{"activities"}, true},
		{"valid not selected", header + "Example,10 m,\"12,34\"\n", []string{"activities"}, false},
		{"duplicate radius", "Address,Radius,Latitude & Longitude, Radius\nExample,100 m,\"12,34\",1 m\n", []string{"activities"}, true},
		{"duplicate address alias", "Address,Adresse,Radius,Latitude & Longitude\n", nil, true},
		{"duplicate coordinate alias", "Address,Radius,Latitude & Longitude,Breitengrad & Längengrad\n", nil, true},
		{"later malformed row", header + "Example,10 m,\"12,34\"\nOther,10 m,\"12,181\"\n", nil, true},
		{"conflicting duplicate", header + "Example,10 m,\"12,34\"\nExample,20 m,\"12,34\"\n", nil, true},
		{"invalid quoting", header + "Ex\"ample,10 m,\"12,34\"\n", nil, true},
		{"nonfinite radius", header + "Example,NaN m,\"12,34\"\n", nil, true},
		{"nonfinite latitude", header + "Example,10 m,\"NaN,34\"\n", nil, true},
		{"empty file", "\n", []string{"activities"}, true},
		{"no file", "", nil, false},
		{"empty export", header, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &zoneImportActivityProbe{}
			reg := NewRegistry()
			reg.Register(probe)
			reg.Register(&PrivacyZonesImporter{})
			src := writeTestStravaExport(t, "Activity ID,Activity Date,Activity Type\n1,,\n", tc.csv, nil)
			report, err := reg.RunModules(t.Context(), tc.modules, ImportParams{Source: src})
			reasons := report.Errors
			if tc.abort {
				if !errors.Is(err, importutil.ErrFatalImport) || probe.called || len(reasons) == 0 ||
					reasons[len(reasons)-1] != "privacy_zones: privacy zones not recognized" || err.Error() != reasons[len(reasons)-1] {
					t.Fatalf("activity=%v, diagnostics=%v, err=%v", probe.called, reasons, err)
				}
			} else if err != nil || !probe.called {
				t.Fatalf("activity=%v, err=%v", probe.called, err)
			}
		})
	}
}

func TestPrivacyZoneLinkBlocksActivities(t *testing.T) {
	src := writeTestStravaExport(t, "Activity ID\n1\n", "", nil)
	if err := os.Symlink("missing.csv", filepath.Join(src.BaseDir(), "privacy_zones.csv")); err != nil {
		t.Fatal(err)
	}
	probe := &zoneImportActivityProbe{}
	reg := NewRegistry()
	reg.Register(probe)
	reg.Register(&PrivacyZonesImporter{})
	_, err := reg.RunModules(t.Context(), []string{"activities"}, ImportParams{Source: src})
	if !errors.Is(err, importutil.ErrFatalImport) || probe.called {
		t.Fatalf("activity=%v, err=%v", probe.called, err)
	}
}

func TestPrivacyZoneImportValidatesAllRowsBeforeWriting(t *testing.T) {
	src := writeTestStravaExport(t, "", "Address,Radius,Latitude & Longitude\nFirst,10 m,\"12,34\"\nSecond,10 m,\"91,34\"\n", nil)
	// A malformed final row must be rejected before the first database call.
	res, err := (&PrivacyZonesImporter{}).Import(t.Context(), ImportParams{Source: src})
	if !errors.Is(err, errPrivacyZonesUnreadable) || res.Imported != 0 {
		t.Fatalf("import=%+v, err=%v", res, err)
	}
}

func TestPrivacyZoneCaseVariantsAreAmbiguous(t *testing.T) {
	const header = "Address,Radius,Latitude & Longitude\n"
	for _, csv := range []string{"", header} {
		src := writeTestStravaExport(t, "", csv, nil)
		if err := os.WriteFile(filepath.Join(src.BaseDir(), "PRIVACY_ZONES.CSV"), []byte(header), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&PrivacyZonesImporter{}).DetectForRun(src, []string{"activities"}); !errors.Is(err, errPrivacyZonesUnreadable) {
			t.Fatalf("case variant: %v", err)
		}
	}
}
