package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/valuecheck"
)

// splitPart2 splits id at the middle and returns the id of part 2.
func (e *wtEnv) splitPart2(id string) string {
	e.t.Helper()
	at := wtStart.Add(wtDurS / 2 * time.Second)
	rec := e.post("/api/v1/activities/"+id+"/split", map[string]string{"split_at": at.Format(time.RFC3339)})
	if rec.Code != http.StatusCreated {
		e.t.Fatalf("split status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		NewID string `json:"new_activity_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.NewID == "" {
		e.t.Fatalf("split response: %v %s", err, rec.Body.String())
	}
	return resp.NewID
}

// Part 2 of a split is checked with the same recording inputs as part 1: a
// trust rule of the recording device keeps its implausible file distance,
// as it does for part 1.
func TestSplitActivity_Part2KeepsRecordingDevicePolicy(t *testing.T) {
	e := newWTEnv(t)
	pts := wtPoints()
	for i := range pts {
		d := *pts[i].DistanceM * 0.5 // the device counts half the path
		pts[i].DistanceM = &d
	}
	id := e.activityWith(pts)

	var dev string
	if err := e.pool.QueryRow(e.ctx, `
		INSERT INTO devices (user_id, type, product_name) VALUES ($1, 'recorder', 'Synthetic Recorder')
		RETURNING id::text`, e.user).Scan(&dev); err != nil {
		t.Fatalf("insert device: %v", err)
	}
	if _, err := e.pool.Exec(e.ctx, `UPDATE activities SET recording_device_id = $2 WHERE id = $1`, id, dev); err != nil {
		t.Fatalf("set recording device: %v", err)
	}
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO device_value_rules (user_id, device_id, metric, policy) VALUES ($1, $2, $3, $4)`,
		e.user, dev, string(valuecheck.MetricDistance), string(valuecheck.PolicyTrust)); err != nil {
		t.Fatalf("insert rule: %v", err)
	}

	part2 := e.splitPart2(id)

	for _, act := range []string{id, part2} {
		d := e.row(act, "distance")
		if !d.exists || d.fileValue == nil || d.source != "" {
			t.Fatalf("activity %s distance row = %+v, want the trusted file value without a decision", act, d)
		}
		var col *float64
		if err := e.pool.QueryRow(e.ctx, `SELECT distance_m FROM activities WHERE id = $1`, act).Scan(&col); err != nil {
			t.Fatalf("read distance: %v", err)
		}
		if !wtNear(col, *d.fileValue) {
			t.Fatalf("activity %s distance column = %v, want the file value %v", act, col, *d.fileValue)
		}
	}
	var gotDev *string
	if err := e.pool.QueryRow(e.ctx, `SELECT recording_device_id::text FROM activities WHERE id = $1`, part2).Scan(&gotDev); err != nil {
		t.Fatalf("read part 2: %v", err)
	}
	if gotDev == nil || *gotDev != dev {
		t.Fatalf("part 2 recording device = %v, want %s", gotDev, dev)
	}
}

// Part 2 copies the recording flags and the sensors of the activity.
func TestSplitActivity_Part2CopiesRecordingFlagsAndSensors(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	if _, err := e.pool.Exec(e.ctx, `UPDATE activities SET is_virtual = true, is_manual_entry = true WHERE id = $1`, id); err != nil {
		t.Fatalf("set flags: %v", err)
	}
	if _, err := e.pool.Exec(e.ctx, `
		INSERT INTO activity_sensors (activity_id, device_index, source_type, antplus_device_type, product_name, ant_device_number)
		VALUES ($1, 1, 'antplus', 'bike_speed', 'Synthetic Speed Sensor', 4242),
		       ($1, 2, 'antplus', 'heart_rate', 'Synthetic Strap', 4343)`, id); err != nil {
		t.Fatalf("insert sensors: %v", err)
	}

	part2 := e.splitPart2(id)

	var virtual, manual bool
	if err := e.pool.QueryRow(e.ctx, `SELECT is_virtual, is_manual_entry FROM activities WHERE id = $1`, part2).Scan(&virtual, &manual); err != nil {
		t.Fatalf("read part 2: %v", err)
	}
	if !virtual || !manual {
		t.Fatalf("part 2 flags virtual=%t manual=%t, want both copied", virtual, manual)
	}
	var sensors int
	if err := e.pool.QueryRow(e.ctx, `
		SELECT count(*) FROM activity_sensors s
		JOIN activity_sensors o ON o.activity_id = $1 AND o.device_index = s.device_index
		  AND o.antplus_device_type IS NOT DISTINCT FROM s.antplus_device_type
		  AND o.ant_device_number IS NOT DISTINCT FROM s.ant_device_number
		WHERE s.activity_id = $2`, id, part2).Scan(&sensors); err != nil {
		t.Fatalf("read part 2 sensors: %v", err)
	}
	if sensors != 2 {
		t.Fatalf("part 2 sensors = %d, want the 2 of the activity", sensors)
	}
}

// Part 2 shows no more than the activity it was cut from.
func TestSplitActivity_Part2KeepsMapAndPrivacySettings(t *testing.T) {
	e := newWTEnv(t)
	id := e.activity()
	if _, err := e.pool.Exec(e.ctx, `
		UPDATE activities SET visibility = 'public', hide_map = true, data_visibility = '{"heart_rate": false}',
		       exclude_from_heatmap = true, exclude_from_records = true, exclude_from_load = true, exclude_from_gear = true,
		       manual_fields = '{hide_map}'
		WHERE id = $1`, id); err != nil {
		t.Fatalf("set privacy settings: %v", err)
	}

	part2 := e.splitPart2(id)

	for _, act := range []string{id, part2} {
		var got string
		if err := e.pool.QueryRow(e.ctx, `
			SELECT jsonb_build_array(visibility, hide_map, data_visibility,
				exclude_from_totals, exclude_from_load, exclude_from_records, exclude_from_segments,
				exclude_from_places, exclude_from_heatmap, exclude_from_gear, manual_fields)::text
			FROM activities WHERE id = $1`, act).Scan(&got); err != nil {
			t.Fatalf("read activity %s: %v", act, err)
		}
		if want := `["public", true, {"heart_rate": false}, false, true, true, false, false, true, true, ["hide_map"]]`; got != want {
			t.Errorf("activity %s settings = %s, want %s", act, got, want)
		}
	}
}

// Part 2 has a masked public track and a full private line. Excluding the
// activity from the heatmap hides its line without removing the stored track.
func TestSplitActivity_Part2TrackAndHeatmap(t *testing.T) {
	for _, excluded := range []bool{false, true} {
		t.Run(fmt.Sprintf("excluded %t", excluded), func(t *testing.T) {
			e := newWTEnv(t)
			id := e.activity()
			if _, err := e.pool.Exec(e.ctx, `UPDATE activities SET has_gps = true, exclude_from_heatmap = $2 WHERE id = $1`, id, excluded); err != nil {
				t.Fatal(err)
			}
			last := wtPoints()[wtDurS]
			if _, err := e.pool.Exec(e.ctx, `
				INSERT INTO user_privacy_zones (user_id, name, zone_type, center, radius_m, is_active)
				VALUES ($1, 'Zone', 'circle', ST_SetSRID(ST_MakePoint($2, $3), 4326), 300, true)`,
				e.user, *last.Lng, *last.Lat); err != nil {
				t.Fatal(err)
			}

			part2 := e.splitPart2(id)
			e.h.Stage1Deps = &enrichment.Stage1Deps{Weather: offlineImport{}, Geocoder: offlineImport{}}
			jobs := &rvtEnv{t: t, ctx: e.ctx, pool: e.pool, h: e.h, userID: e.user}
			jobs.srCleanupJobs()
			jobs.srDrain()

			const inZone = `ST_DWithin(%s::geography, ST_SetSRID(ST_MakePoint($2, $3), 4326)::geography, 290)`
			var hasGPS, masked, trackInZone, heatmapFull, permitted bool
			var lines int
			if err := e.pool.QueryRow(e.ctx, `
				SELECT a.has_gps, t.track_public IS NOT NULL,
				       COALESCE(`+fmt.Sprintf(inZone, "t.track_public")+`, true),
				       (SELECT count(*) FROM heatmap_lines h WHERE h.activity_id = a.id),
				       NOT EXISTS (SELECT 1 FROM heatmap_lines h WHERE h.activity_id = a.id AND NOT ST_OrderingEquals(h.geom, t.track_full)),
				       r.permitted
				FROM activities a JOIN activity_tracks t ON t.activity_id = a.id
				JOIN LATERAL skadia_map_recordings(a.user_id, ARRAY[a.id]) r ON r.activity_id = a.id
				WHERE a.id = $1`, part2, *last.Lng, *last.Lat).Scan(&hasGPS, &masked, &trackInZone, &lines, &heatmapFull, &permitted); err != nil {
				t.Fatal(err)
			}
			if !hasGPS || !masked || trackInZone || !heatmapFull {
				t.Errorf("part 2: has_gps=%t masked=%t track in zone=%t full heatmap=%t, want true, true, false, true",
					hasGPS, masked, trackInZone, heatmapFull)
			}
			if lines == 0 || permitted == excluded {
				t.Errorf("part 2 has %d heatmap lines, permitted=%t with excluded=%t", lines, permitted, excluded)
			}
		})
	}
}
