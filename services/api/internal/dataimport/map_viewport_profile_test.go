package dataimport

import (
	"encoding/json"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestMapViewportProfileRestoreValidation(t *testing.T) {
	pool := testDB(t)
	target := createTestUser(t, pool)
	db := &database.DB{Pool: pool}
	original := model.MapViewport{Center: [2]float64{12, 34}, Zoom: 4.5, ViewMode: "tracks", BaseStyle: "osm"}
	if err := db.SetUserMapViewport(t.Context(), target, &original); err != nil {
		t.Fatal(err)
	}
	apply := func(profile map[string]any) error {
		t.Helper()
		src := openZipSource(t, buildExportZip(t, zipBuildOpts{profile: profile}))
		_, err := newEngine(pool).runPhase1(t.Context(), ImportInput{Source: src, TargetUserID: target}, nil, &ImportResult{})
		return err
	}
	if err := apply(map[string]any{"display_name": "Restored label"}); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != original {
		t.Fatal("old profile cleared saved viewport")
	}
	invalid := map[string]any{"center": []any{1, 2}, "zoom": 25, "viewMode": "off", "baseStyle": "osm"}
	if err := apply(map[string]any{"map_viewport": invalid, "display_name": "Must not apply"}); err == nil {
		t.Fatal("invalid viewport restored")
	}
	var name string
	if err := pool.QueryRow(t.Context(), `SELECT display_name FROM users WHERE id=$1`, target).Scan(&name); err != nil || name != "Restored label" {
		t.Fatal("invalid viewport allowed partial profile update")
	}
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || *got != original {
		t.Fatal("invalid restore changed viewport")
	}
	var normalized any
	if err := json.Unmarshal([]byte(`{"center":[-350,0],"zoom":0,"viewMode":"off","baseStyle":"offline"}`), &normalized); err != nil {
		t.Fatal(err)
	}
	if err := apply(map[string]any{"map_viewport": normalized}); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got == nil || got.Center != [2]float64{10, 0} || got.Zoom != 0 {
		t.Fatal("restore did not normalize viewport")
	}
	if err := apply(map[string]any{"map_viewport": nil}); err != nil {
		t.Fatal(err)
	}
	got, err = db.GetUserMapViewport(t.Context(), target)
	if err != nil || got != nil {
		t.Fatal("null restore did not reset viewport")
	}
}

func TestMapViewportRestoreMissingOrSkippedOwnLayerKeepsPosition(t *testing.T) {
	for _, mode := range []string{"missing", "invalid_address", "overlay", "existing_overlay"} {
		t.Run(mode, func(t *testing.T) {
			pool := testDB(t)
			target := createTestUser(t, pool)
			original := model.MapViewport{Center: [2]float64{13.25, 44.5}, Zoom: 8.125, ViewMode: "tracks", BaseStyle: "user-base-17"}
			profile := map[string]any{"map_viewport": original}
			var rows []map[string]any
			if mode != "missing" {
				role, address := "base", "http://203.0.113.10/{z}/{x}/{y}.png"
				if mode == "overlay" {
					role, address = "overlay", "https://203.0.113.10/{z}/{x}/{y}.png"
				}
				if mode == "existing_overlay" {
					address = "https://203.0.113.10/{z}/{x}/{y}.png"
					if _, err := pool.Exec(t.Context(), `INSERT INTO user_map_layers(user_id,role,name,source_kind,url_template) VALUES($1,'overlay','SYNTHETIC UNMATCHED BASE','raster_tiles',$2)`, target, address); err != nil {
						t.Fatal(err)
					}
				}
				rows = []map[string]any{{"id": 17, "user_id": "source", "role": role, "name": "Synthetic unmatched base", "source_kind": "raster_tiles", "url_template": address}}
			}
			zipPath := buildExportZip(t, zipBuildOpts{profile: profile, extraFiles: map[string][]byte{"data/user_map_layers.json": mustMarshalJSON(t, rows)}})
			result, err := newEngine(pool).RunImport(t.Context(), ImportInput{Source: openZipSource(t, zipPath), TargetUserID: target})
			if err != nil || len(result.Errors) > 0 {
				t.Fatalf("restore: %v", err)
			}
			got, err := (&database.DB{Pool: pool}).GetUserMapViewport(t.Context(), target)
			want := original
			want.BaseStyle = "osm"
			if err != nil || got == nil || *got != want {
				t.Fatal("unmapped own layer did not retain the position with a neutral base")
			}
		})
	}
}

func TestMapViewportRestoreLayerProofAndNewerPreference(t *testing.T) {
	pool := testDB(t)
	target := createTestUser(t, pool)
	db := &database.DB{Pool: pool}
	engine := newEngine(pool)
	var id int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO user_map_layers(user_id,role,name,source_kind,url_template) VALUES($1,'base','Synthetic chosen base','raster_tiles','https://203.0.113.10/{z}/{x}/{y}.png') RETURNING id`, target).Scan(&id); err != nil {
		t.Fatal(err)
	}
	source := model.MapViewport{Center: [2]float64{22, 33}, Zoom: 5.25, ViewMode: "tracks", BaseStyle: "user-base-7"}
	for _, kind := range []string{"clear", "new_position", "ambiguous"} {
		t.Run(kind, func(t *testing.T) {
			state := newRestoredMapViewport(&source)
			state.record(float64(7), "base", id)
			if err := db.SetUserMapViewport(t.Context(), target, &state.fallback); err != nil {
				t.Fatal(err)
			}
			var expected *model.MapViewport
			switch kind {
			case "clear":
				if err := db.SetUserMapViewport(t.Context(), target, nil); err != nil {
					t.Fatal(err)
				}
			case "new_position":
				changed := state.fallback
				changed.Center[0] = 23
				expected = &changed
				if err := db.SetUserMapViewport(t.Context(), target, expected); err != nil {
					t.Fatal(err)
				}
			case "ambiguous":
				// Two restored layers with the same old numeric identity cannot select
				// either target implicitly. Keep the full position with a neutral base.
				state.record(float64(7), "base", id+1)
				expected = &state.fallback
			}
			if err := engine.restoreMapViewportLayer(t.Context(), target, state); err != nil {
				t.Fatal(err)
			}
			got, err := db.GetUserMapViewport(t.Context(), target)
			if err != nil || (expected == nil && got != nil) || (expected != nil && (got == nil || *got != *expected)) {
				t.Fatal("unproven mapping or newer view was overwritten")
			}
		})
	}
}

func TestMapViewportRestoreRecognizesOnlyGeneratedOwnLayerKeys(t *testing.T) {
	for _, key := range []string{"osm", "user-base-regional", "user-base-007", "user-base-0"} {
		v := model.MapViewport{Center: [2]float64{0, 0}, Zoom: 0, ViewMode: "off", BaseStyle: key}
		if newRestoredMapViewport(&v) != nil {
			t.Errorf("instance key %q treated as a generated own-layer reference", key)
		}
	}
}
