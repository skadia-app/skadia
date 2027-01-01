package database

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// The owner sees every outing by the same rules, whether a privacy zone lies
// on the way, covers all of it or does not exist: once, in the tiles, in the
// extent of the list and in the explored area. Another account sees nothing.
func TestOwnMapIgnoresPrivacyZones(t *testing.T) {
	type result struct {
		drawn   []string
		boxes   map[string][4]float64
		areaKm2 float64
	}
	measure := func(t *testing.T, zoneRadiusM int) result {
		t.Helper()
		seed, user := activitiesParentTestDB(t)
		_, stranger := activitiesParentTestDB(t)
		db := strictDB(t)
		exec := func(sql string, args ...any) { t.Helper(); measurementExec(t, seed.Pool, sql, args...) }
		if zoneRadiusM > 0 {
			exec(`INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
				VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_Point(12.005, 42.0005), 4326), $2, true)`, user, zoneRadiusM)
		}
		ids := map[string]string{}
		add := func(name string, parent any) {
			t.Helper()
			id := uuid.NewString()
			ids[name] = id
			exec(`INSERT INTO activities (id, user_id, sport_type, started_at, has_gps, parent_id, hide_map)
				VALUES ($1, $2, 'cycling', '2026-05-01T08:00:00Z'::timestamptz + $3 * interval '1 day', true, $4, $5)`,
				id, user, len(ids), parent, name == "hidden map")
			exec(`INSERT INTO activity_tracks (activity_id, track_full) VALUES ($1, ST_GeomFromText($2, 4326))`,
				id, fmt.Sprintf("LINESTRING(12 42.000%[1]d, 12.005 42.000%[1]d, 12.01 42.000%[1]d)", len(ids)))
		}
		add("alone", nil)
		add("hidden map", nil)
		add("multisport", nil)
		add("leg", ids["multisport"])
		add("source", nil)
		add("merged", nil)
		exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, ids["merged"], ids["source"], user)
		add("primary", nil)
		add("second device", nil)
		if _, err := seed.CreateRecordingGroup(t.Context(), user, []string{ids["primary"], ids["second device"]}, ids["primary"], ""); err != nil {
			t.Fatal(err)
		}
		ctx := dbaccount.As(t.Context(), user)
		if err := seed.RecomputeAllTrackPublic(t.Context(), user); err != nil {
			t.Fatal(err)
		}
		if _, err := db.BackfillHeatmapAll(ctx, user); err != nil {
			t.Fatal(err)
		}
		var masked int
		if err := seed.Pool.QueryRow(t.Context(), `SELECT count(*) FROM activity_tracks t JOIN activities a ON a.id = t.activity_id
			WHERE a.user_id = $1 AND ST_Length(t.track_public) < ST_Length(t.track_full)`, user).Scan(&masked); err != nil {
			t.Fatal(err)
		}
		if zoneRadiusM > 0 && masked != len(ids) {
			t.Fatalf("only %d of %d tracks are masked for others", masked, len(ids))
		}

		const zoom = 12
		x := int(math.Floor((12.005 + 180) / 360 * (1 << zoom)))
		rad := 42.0005 * math.Pi / 180
		y := int(math.Floor((1 - math.Asinh(math.Tan(rad))/math.Pi) / 2 * (1 << zoom)))
		tile := func(account string) string {
			t.Helper()
			var mvt []byte
			if err := seed.Pool.QueryRow(t.Context(), `SELECT heatmap_lines_mvt($1, $2, $3, json_build_object('user_id', $4::text))`, zoom, x, y, account).Scan(&mvt); err != nil {
				t.Fatal(err)
			}
			return string(mvt)
		}
		got := result{boxes: map[string][4]float64{}}
		own := tile(user)
		for name, id := range ids {
			if strings.Contains(own, id) {
				got.drawn = append(got.drawn, name)
			}
		}
		slices.Sort(got.drawn)
		if foreign := tile(stranger); foreign != "" {
			t.Errorf("another account gets %d bytes in the tile", len(foreign))
		}

		list := slices.Collect(maps.Values(ids))
		previews, err := db.GetTrackPreviews(ctx, user, model.TrackPreviewsRequest{ActivityIDs: list, Limit: len(list)})
		if err != nil {
			t.Fatal(err)
		}
		for name, id := range ids {
			for _, item := range previews.Items {
				if item.ID == id && item.BBox != nil {
					got.boxes[name] = *item.BBox
				}
			}
		}
		foreign, err := db.GetTrackPreviews(dbaccount.As(t.Context(), stranger), stranger, model.TrackPreviewsRequest{ActivityIDs: list, Limit: len(list)})
		if err != nil || len(foreign.Items) != 0 {
			t.Errorf("another account gets %+v, %v", foreign, err)
		}

		if _, got.areaKm2, err = db.GetTerraIncognitaCoverage(ctx, user, 500); err != nil {
			t.Fatal(err)
		}
		return got
	}

	want := measure(t, 0)
	if !slices.Equal(want.drawn, []string{"alone", "hidden map", "merged", "multisport", "primary"}) || want.areaKm2 <= 0 || len(want.boxes) == 0 {
		t.Fatalf("without a zone: %+v", want)
	}
	for name, radius := range map[string]int{"zone on the way": 100, "zone around everything": 5000} {
		t.Run(name, func(t *testing.T) {
			got := measure(t, radius)
			if !slices.Equal(got.drawn, want.drawn) || !maps.Equal(got.boxes, want.boxes) || got.areaKm2 != want.areaKm2 {
				t.Errorf("got %+v, without a zone %+v", got, want)
			}
		})
	}
}
