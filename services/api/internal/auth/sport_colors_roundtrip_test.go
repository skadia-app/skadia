package auth

import (
	"maps"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/dataimport"
)

func TestSportColorsPersonalExportRestore(t *testing.T) {
	pool := openGearExportDB(t)
	db := &database.DB{Pool: pool}
	source, target := createUserForGearTest(t, pool), createUserForGearTest(t, pool)
	want, err := db.PatchUserSportColors(t.Context(), source, map[string]any{"category:run": "#123456", "hiking": "#aBc123", "cycling:road": "#0f0f0f"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.PatchUserSportColors(t.Context(), target, map[string]any{"running": "#000000"}, false); err != nil {
		t.Fatal(err)
	}
	src, err := dataimport.NewZipSource(runExportForUser(t, pool, source))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	engine := &dataimport.Engine{DB: pool, ShadowFS: newRoundtripShadowFS()}
	result, err := engine.RunImport(t.Context(), dataimport.ImportInput{Source: src, TargetUserID: target})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("restore errors: %v", result.Errors)
	}
	got, err := db.GetUserSportColors(t.Context(), target)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("restored colors = %v, want %v, error %v", got, want, err)
	}
}
