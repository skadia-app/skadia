package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
				DataVisibility: map[string]any{"heart_rate": false}, ExcludeFromHeatmap: excluded,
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
			}
			hash := sha256.Sum256([]byte(gpx.String()))

			status, id, err := restoreOne(ctx, db, user, meta, path, user+"/"+filepath.Base(t.TempDir())+"/walk.gpx",
				int64(gpx.Len()), hex.EncodeToString(hash[:]), "application/gpx+xml", importer.StrategySkip, nil)
			if err != nil || status != "OK" {
				t.Fatalf("restoreOne = %q, %v", status, err)
			}

			var settings string
			var masked, heatmapInZone bool
			var lines int
			if err := db.Pool.QueryRow(ctx, `
				SELECT jsonb_build_array(a.visibility, a.hide_map, a.data_visibility, a.exclude_from_heatmap,
					a.exclude_from_totals, a.exclude_from_load, a.exclude_from_records, a.exclude_from_segments, a.exclude_from_places, a.exclude_from_gear)::text,
				       t.track_public IS NOT NULL,
				       (SELECT count(*) FROM heatmap_lines h WHERE h.activity_id = a.id),
				       EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id
				                 AND ST_DWithin(h.geom::geography, ST_SetSRID(ST_MakePoint(-141.3, -51.7), 4326)::geography, 290))
				FROM activities a JOIN activity_tracks t ON t.activity_id = a.id WHERE a.id = $1`, id).
				Scan(&settings, &masked, &lines, &heatmapInZone); err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf(`["public", true, {"heart_rate": false}, %t, false, true, false, true, false, true]`, excluded); settings != want {
				t.Errorf("settings = %s, want %s", settings, want)
			}
			if !masked || heatmapInZone {
				t.Errorf("track masked = %t, heatmap in zone = %t, want true and false", masked, heatmapInZone)
			}
			if (lines > 0) == excluded {
				t.Errorf("%d heatmap lines with excluded = %t", lines, excluded)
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
		"file without settings": {sidecar.MetaFile{}, `["instanz", true, {"power": false}, true, true]`},
		"wider visibility": {
			sidecar.MetaFile{Visibility: "public"}, `["instanz", true, {"power": false}, true, true]`,
		},
		"other settings": {
			sidecar.MetaFile{Visibility: "private", DataVisibility: map[string]any{"power": true, "heart_rate": false}},
			`["private", true, {"power": false, "heart_rate": false}, true, true]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			id, _ := newWalk(t, ctx, db, user)
			if _, err := db.Pool.Exec(ctx, `
				UPDATE activities SET visibility = 'instanz', hide_map = true, data_visibility = '{"power": false}',
				       exclude_from_heatmap = true, exclude_from_records = true WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
			if err := applyMetaDisplaySettings(ctx, db, id, tt.meta, false); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := db.Pool.QueryRow(ctx, `
				SELECT jsonb_build_array(visibility, hide_map, data_visibility, exclude_from_heatmap, exclude_from_records)::text
				FROM activities WHERE id = $1`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("settings = %s, want %s", got, tt.want)
			}
		})
	}
}
