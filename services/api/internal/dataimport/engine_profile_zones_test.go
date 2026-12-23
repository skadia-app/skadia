package dataimport

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestRestoreZoneProfileValue(t *testing.T) {
	for _, input := range []string{"1986-04-12T00:00:00Z", "1986-04-12"} {
		got, err := restoreZoneProfileValue("birth_date", input)
		date, ok := got.(pgtype.Date)
		if err != nil || !ok || !date.Valid || date.Time.Format(time.DateOnly) != "1986-04-12" {
			t.Fatalf("date=%v err=%v", got, err)
		}
	}
	for _, column := range []string{"max_hr_bpm", "max_hr_detected_bpm"} {
		got, err := restoreZoneProfileValue(column, float64(185))
		if err != nil || got != int32(185) {
			t.Fatalf("%s value=%v err=%v", column, got, err)
		}
		if got, err := restoreZoneProfileValue(column, nil); err != nil || got != nil {
			t.Fatalf("%s null=%v err=%v", column, got, err)
		}
	}
}

func TestProfileAllowListColumnsExist(t *testing.T) {
	var missing []string
	if err := testDB(t).QueryRow(t.Context(), `
		SELECT COALESCE(array_agg(col), '{}') FROM unnest($1::text[]) col
		WHERE NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'users' AND column_name = col)`,
		profileAllowList).Scan(&missing); err != nil || len(missing) > 0 {
		t.Errorf("columns %q do not exist in users, error %v", missing, err)
	}
}

// The training load depends on these values.
func TestRestoreProfileThresholds(t *testing.T) {
	pool := testDB(t)
	user := createTestUser(t, pool)
	source := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: map[string]any{"ftp_w": 245, "lthr_bpm": 167, "resting_hr_bpm": 51}}))
	if _, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: source, TargetUserID: user}); err != nil {
		t.Fatal(err)
	}
	p, err := (&database.DB{Pool: pool}).GetUserProfile(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	if p.FtpW == nil || *p.FtpW != 245 || p.LthrBpm == nil || *p.LthrBpm != 167 || p.RestingHrBpm == nil || *p.RestingHrBpm != 51 {
		t.Errorf("profile %+v, want the thresholds of the archive", p)
	}
}

func TestRestoreZoneProfileNullMissingAndHighWaterMark(t *testing.T) {
	pool := testDB(t)
	db := &database.DB{Pool: pool}
	for _, tc := range []struct {
		name          string
		existing      bool
		profile       map[string]any
		wantDOB       string
		wantManual    *int
		wantDetected  *int
		wantEffective int
	}{
		{"fresh positive", false, map[string]any{"birth_date": "1986-04-12T00:00:00Z", "max_hr_bpm": 181, "max_hr_detected_bpm": 193}, "1986-04-12", new(181), new(193), 181},
		{"fresh null", false, map[string]any{"birth_date": nil, "max_hr_bpm": nil, "max_hr_detected_bpm": nil}, "", nil, nil, 220},
		{"null clears manual but retains detected", true, map[string]any{"birth_date": nil, "max_hr_bpm": nil, "max_hr_detected_bpm": nil}, "", nil, new(205), 205},
		{"missing preserves", true, map[string]any{}, "2000-01-02", new(175), new(205), 175},
		{"lower detected preserves maximum", true, map[string]any{"max_hr_bpm": 182, "max_hr_detected_bpm": 190}, "2000-01-02", new(182), new(205), 182},
		{"higher detected advances maximum", true, map[string]any{"max_hr_bpm": nil, "max_hr_detected_bpm": 210}, "2000-01-02", nil, new(210), 210},
		{"absent detected with cleared manual", true, map[string]any{"max_hr_bpm": nil}, "2000-01-02", nil, new(205), 205},
		{"fresh detected fallback", false, map[string]any{"max_hr_bpm": nil, "max_hr_detected_bpm": 190}, "", nil, new(190), 190},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := createTestUser(t, pool)
			if tc.existing {
				if _, err := pool.Exec(t.Context(), `UPDATE users SET birth_date='2000-01-02'::date,max_hr_bpm=175,max_hr_detected_bpm=205 WHERE id=$1`, user); err != nil {
					t.Fatal(err)
				}
			}
			source := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: tc.profile}))
			if _, err := newEngine(pool).runPhase1(t.Context(), ImportInput{Source: source, TargetUserID: user}, nil, &ImportResult{}); err != nil {
				t.Fatal(err)
			}
			profile, err := db.GetUserProfile(t.Context(), user)
			if err != nil {
				t.Fatal(err)
			}
			gotDOB := ""
			if profile.BirthDate != nil {
				gotDOB = profile.BirthDate.Format(time.DateOnly)
			}
			matches := func(got, want *int) bool {
				return got == nil && want == nil || got != nil && want != nil && *got == *want
			}
			if gotDOB != tc.wantDOB || !matches(profile.MaxHrBpm, tc.wantManual) || !matches(profile.MaxHrDetectedBpm, tc.wantDetected) || profile.EffectiveMaxHR() != tc.wantEffective {
				t.Fatalf("profile DOB=%s manual=%v detected=%v effective=%d", gotDOB, profile.MaxHrBpm, profile.MaxHrDetectedBpm, profile.EffectiveMaxHR())
			}
		})
	}
}

func TestRestoreViewportAndZoneProfileValidateBeforeOneUpdate(t *testing.T) {
	pool := testDB(t)
	db := &database.DB{Pool: pool}
	target := createTestUser(t, pool)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET birth_date='2000-01-02'::date,max_hr_bpm=175,max_hr_detected_bpm=205 WHERE id=$1`, target); err != nil {
		t.Fatal(err)
	}
	original := model.MapViewport{Center: [2]float64{12, 34}, Zoom: 4.5, ViewMode: "tracks", BaseStyle: "osm"}
	if err := db.SetUserMapViewport(t.Context(), target, &original); err != nil {
		t.Fatal(err)
	}
	apply := func(profile map[string]any) (*restoredMapViewport, error) {
		t.Helper()
		source := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: profile}))
		return newEngine(pool).runPhase1(t.Context(), ImportInput{Source: source, TargetUserID: target}, nil, &ImportResult{})
	}
	valid := model.MapViewport{Center: [2]float64{370, 0}, Zoom: 0, ViewMode: "off", BaseStyle: "user-base-17"}
	invalid := valid
	invalid.Zoom = 25
	for _, profile := range []map[string]any{
		{"map_viewport": invalid, "birth_date": "1986-04-12", "max_hr_bpm": 181},
		{"map_viewport": valid, "birth_date": "not a date", "max_hr_bpm": 181},
		{"map_viewport": valid, "birth_date": "1986-04-12", "max_hr_bpm": 181.5},
		{"map_viewport": valid, "max_hr_detected_bpm": "210"},
	} {
		pending, err := apply(profile)
		if err == nil || pending != nil {
			t.Fatal("invalid combined profile accepted or published a pending layer")
		}
		got, err := db.GetUserMapViewport(t.Context(), target)
		if err != nil || got == nil || *got != original {
			t.Fatal("invalid combined profile changed the viewport")
		}
		zones, err := db.GetUserProfile(t.Context(), target)
		if err != nil || zones.BirthDate == nil || zones.BirthDate.Format(time.DateOnly) != "2000-01-02" || zones.MaxHrBpm == nil || *zones.MaxHrBpm != 175 || zones.MaxHrDetectedBpm == nil || *zones.MaxHrDetectedBpm != 205 {
			t.Fatal("invalid combined profile partially changed zone fields")
		}
	}
	pending, err := apply(map[string]any{"map_viewport": valid, "birth_date": nil, "max_hr_bpm": nil, "max_hr_detected_bpm": 190})
	if err != nil || pending == nil || pending.sourceID != "17" {
		t.Fatal("valid combined profile lost pending own-layer mapping")
	}
	expected := valid
	expected.Center[0] = 10
	expected.BaseStyle = "osm"
	got, err := db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != expected || pending.fallback != expected {
		t.Fatal("combined restore lost normalized viewport fallback")
	}
	zones, err := db.GetUserProfile(t.Context(), target)
	if err != nil || zones.BirthDate != nil || zones.MaxHrBpm != nil || zones.MaxHrDetectedBpm == nil || *zones.MaxHrDetectedBpm != 205 {
		t.Fatal("combined restore lost null semantics or detected high-water mark")
	}
	// Older profiles with neither field group must preserve both values.
	if pending, err := apply(map[string]any{"display_name": "Synthetic restored label"}); err != nil || pending != nil {
		t.Fatal("older profile failed")
	}
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != expected {
		t.Fatal("older profile changed viewport")
	}
	zones, err = db.GetUserProfile(t.Context(), target)
	if err != nil || zones.MaxHrDetectedBpm == nil || *zones.MaxHrDetectedBpm != 205 {
		t.Fatal("older profile changed detected high-water mark")
	}
}
