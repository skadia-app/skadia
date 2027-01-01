package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
)

// A restored activity shows no more than before: the settings come back from
// the companion file, the heatmap follows them and privacy zones apply.
func TestRestoreOne_DisplaySettings(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	if _, err := db.Pool.Exec(ctx, `
		INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
		VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint(-141.3, -51.7), 4326), 300, true)`, user); err != nil {
		t.Fatal(err)
	}
	for i, excluded := range []bool{false, true} {
		t.Run(fmt.Sprintf("excluded %t", excluded), func(t *testing.T) {
			start := time.Date(2033, 3, 4+i, 8, 0, 0, 0, time.UTC)
			var gpx strings.Builder
			gpx.WriteString(`<?xml version="1.0"?><gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>hiking</type><trkseg>`)
			for _, p := range walkStream(start, 900) {
				fmt.Fprintf(&gpx, `<trkpt lat="%f" lon="%f"><ele>800</ele><time>%s</time></trkpt>`, *p.Lat, *p.Lng, p.Time.Format(time.RFC3339))
			}
			gpx.WriteString(`</trkseg></trk></gpx>`)
			path := filepath.Join(t.TempDir(), "walk.gpx")
			if err := os.WriteFile(path, []byte(gpx.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			// Through the generated file, as an export and a restore do.
			raw, err := sidecar.GenerateMetaFull("synthetic", nil, &model.Activity{
				SportType: "hiking", StartedAt: start, Visibility: "public", HideMap: true,
				DataVisibility: map[string]any{"heart_rate": false}, ManualFields: []string{"hide_map"},
				Counting: model.Counting{"totals": true, "load": false, "records": true, "segments": false, "places": true, "heatmap": !excluded, "gear": false},
			}).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			var meta sidecar.MetaFile
			if err := json.Unmarshal(raw, &meta); err != nil {
				t.Fatal(err)
			}
			if excluded {
				// Older companions may have no schema version.
				meta.SchemaVersion = 0
				meta.ManualFields = nil
			}
			hash := sha256.Sum256([]byte(gpx.String()))

			status, id, err := restoreOne(ctx, db, user, meta, path, user+"/"+filepath.Base(t.TempDir())+"/walk.gpx",
				int64(gpx.Len()), hex.EncodeToString(hash[:]), "application/gpx+xml", importer.StrategySkip, nil)
			if err != nil || status != "OK" {
				t.Fatalf("restoreOne = %q, %v", status, err)
			}

			var settings string
			var masked, heatmapInZone, onMap bool
			var lines int
			var manual []string
			if err := db.Pool.QueryRow(ctx, `
				SELECT jsonb_build_array(a.visibility, a.hide_map, a.data_visibility, a.exclude_from_heatmap,
					a.exclude_from_totals, a.exclude_from_load, a.exclude_from_records, a.exclude_from_segments, a.exclude_from_places, a.exclude_from_gear)::text,
				       t.track_public IS NOT NULL,
				       (SELECT count(*) FROM heatmap_lines h WHERE h.activity_id = a.id),
				       EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id
				                 AND ST_DWithin(h.geom::geography, ST_SetSRID(ST_MakePoint(-141.3, -51.7), 4326)::geography, 290)),
				       (SELECT r.permitted FROM skadia_map_recordings(a.user_id, ARRAY[a.id]) r WHERE r.activity_id = a.id),
				       a.manual_fields
				FROM activities a JOIN activity_tracks t ON t.activity_id = a.id WHERE a.id = $1`, id).
				Scan(&settings, &masked, &lines, &heatmapInZone, &onMap, &manual); err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(`["public", true, {"heart_rate": false}, %t, false, true, false, true, false, true]`, excluded); settings != want {
				t.Errorf("settings = %s, want %s", settings, want)
			}
			if want := map[bool]string{false: "hide_map", true: "unknown_visibility"}[excluded]; !slices.Equal(manual, []string{want}) {
				t.Errorf("set by hand = %v, want %s", manual, want)
			}
			// The zone limits only what others see, the owner's own lines stay whole.
			if !masked || !heatmapInZone {
				t.Errorf("track masked = %t, heatmap in zone = %t, want both", masked, heatmapInZone)
			}
			// The lines are stored either way, the exclusion applies on reading.
			if lines == 0 || onMap == excluded {
				t.Errorf("%d map lines, on the map = %t with excluded = %t", lines, onMap, excluded)
			}
		})
	}
}

// Restoring onto an activity that exists lifts none of its limits, and an old
// file without the settings leaves them alone.
func TestApplyMetaDisplaySettings_KeepsStoredLimits(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	for name, tt := range map[string]struct {
		meta sidecar.MetaFile
		want string
	}{
		"file without settings": {sidecar.MetaFile{}, `["instanz", true, {"power": false}, true, true, ["visibility"]]`},
		"wider visibility": {
			sidecar.MetaFile{Visibility: "public"}, `["instanz", true, {"power": false}, true, true, ["visibility"]]`,
		},
		"other settings": {
			sidecar.MetaFile{Visibility: "private", DataVisibility: map[string]any{"power": true, "heart_rate": false}, ManualFields: []string{"hide_map"}},
			`["private", true, {"power": false, "heart_rate": false}, true, true, ["hide_map", "visibility"]]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			id, _ := newWalk(t, ctx, db, user)
			if _, err := db.Pool.Exec(ctx, `
				UPDATE activities SET visibility = 'instanz', hide_map = true, data_visibility = '{"power": false}',
				       exclude_from_heatmap = true, exclude_from_records = true, manual_fields = '{visibility}' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if err := applyMetaDisplaySettings(ctx, db, id, tt.meta, false); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := db.Pool.QueryRow(ctx, `
				SELECT jsonb_build_array(visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_records, manual_fields)::text
				FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("settings = %s, want %s", got, tt.want)
			}
		})
	}
}

// A flag the user cleared by hand comes back cleared, whatever the recording
// says. Without such a mark only a set flag is restored.
func TestApplyMeta_RestoresFlagsClearedByHand(t *testing.T) {
	ctx, db, user := restoreEnv(t)
	for name, manual := range map[string][]string{"not marked": nil, "marked": {"is_electric", "is_indoor", "is_virtual"}} {
		t.Run(name, func(t *testing.T) {
			id, _ := newWalk(t, ctx, db, user)
			if _, err := db.Pool.Exec(ctx, `UPDATE activities SET is_electric = true, is_indoor = true, is_virtual = true WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			meta := sidecar.MetaFile{ManualFields: manual, IsCommute: true}
			if err := applyMetaDisplaySettings(ctx, db, id, meta, true); err != nil {
				t.Fatal(err)
			}
			applyMetaUserFields(ctx, db, id, meta)
			var electric, indoor, virtual, commute bool
			if err := db.Pool.QueryRow(ctx, `SELECT is_electric, is_indoor, is_virtual, is_commute FROM activities WHERE id = $1`, id).
				Scan(&electric, &indoor, &virtual, &commute); err != nil {
				t.Fatal(err)
			}
			if set := manual == nil; electric != set || indoor != set || virtual != set || !commute {
				t.Errorf("electric %t, indoor %t, virtual %t, commute %t", electric, indoor, virtual, commute)
			}
		})
	}
}
