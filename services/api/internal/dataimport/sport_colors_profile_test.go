package dataimport

import (
	"maps"
	"testing"
)

func TestSportColorsProfileRestore(t *testing.T) {
	pool := testDB(t)
	target := createTestUser(t, pool)
	apply := func(profile map[string]any) error {
		t.Helper()
		src := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: profile}))
		_, err := newEngine(pool).runPhase1(t.Context(), ImportInput{Source: src, TargetUserID: target}, nil, &ImportResult{})
		return err
	}
	check := func(want map[string]string) {
		t.Helper()
		var name string
		var colors map[string]string
		err := pool.QueryRow(t.Context(), `SELECT display_name, sport_colors FROM users WHERE id=$1`, target).Scan(&name, &colors)
		if err != nil || name != "Restored" || colors == nil || !maps.Equal(colors, want) {
			t.Fatalf("profile = %q %v, want Restored %v, error %v", name, colors, want, err)
		}
	}

	original := map[string]string{"running": "#abcdef", "category:run": "#002233", "running:trail": "#334455"}
	if err := apply(map[string]any{"sport_colors": original}); err != nil {
		t.Fatal(err)
	}
	if err := apply(map[string]any{"display_name": "Restored"}); err != nil {
		t.Fatal(err)
	}
	check(original)
	for _, invalid := range []any{
		nil, []any{}, map[string]any{"category:invalid": "#ffffff"}, map[string]any{"running": nil}, map[string]any{"running": "#abc"},
		map[string]any{"running": "#000000", "invalid": "#ffffff"},
	} {
		if err := apply(map[string]any{"display_name": "Rejected", "sport_colors": invalid}); err == nil {
			t.Errorf("restored invalid sport colors %v", invalid)
		}
		check(original)
	}
	if err := apply(map[string]any{"sport_colors": map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{})
}
