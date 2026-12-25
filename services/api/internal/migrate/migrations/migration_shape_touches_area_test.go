package migrations_test

import "testing"

// The rule moved into a function of its own; segments get the same answers in
// both directions.
func TestMigration_ShapeTouchesArea_KeepsSegments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		later []string
	}{
		{"before", []string{"segment_effort_zone_flag.up"}},
		{"up", []string{"segment_effort_zone_flag.up", "shape_touches_area.up"}},
		{"down", []string{"segment_effort_zone_flag.up", "shape_touches_area.up", "shape_touches_area.down"}},
		{"up again", []string{"segment_effort_zone_flag.up", "shape_touches_area.up", "shape_touches_area.down", "shape_touches_area.up"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPublishedShape(t, segmentZoneTouchTx(t, tc.later...))
		})
	}
}

func TestMigration_ShapeTouchesArea_Rule(t *testing.T) {
	tx := segmentZoneTouchTx(t, "segment_effort_zone_flag.up", "shape_touches_area.up")
	// 0.00001° of longitude are about 0.8 m here.
	const area = `ST_MakeEnvelope(8.00, 47.00, 8.01, 47.01, 4326)`
	point := func(lng string) string { return `ST_SetSRID(ST_MakePoint(` + lng + `, 47.005), 4326)` }
	for _, tc := range []struct {
		name  string
		shape string
		area  string
		want  bool
	}{
		{"point inside", point("8.005"), area, true},
		{"point on the border", point("8.01"), area, true},
		{"point five metres away", point("8.01007"), area, false},
		{"polygon around the area", `ST_Multi(ST_MakeEnvelope(7.9, 46.9, 8.1, 47.1, 4326))`, area, true},
		{"polygon across the border", `ST_Multi(ST_MakeEnvelope(8.009, 47.00, 8.03, 47.01, 4326))`, area, true},
		{"polygon shares the border", `ST_Multi(ST_MakeEnvelope(8.01, 47.00, 8.03, 47.01, 4326))`, area, false},
		{"one of two parts inside", `ST_Collect(ST_MakeEnvelope(9, 48, 9.1, 48.1, 4326), ST_MakeEnvelope(8.001, 47.001, 8.002, 47.002, 4326))`, area, true},
		{"no area", point("8.005"), `NULL::geometry`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *bool
			if err := tx.QueryRow(t.Context(), `SELECT skadia_shape_touches(`+tc.shape+`, NULL, `+tc.area+`)`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == nil || *got != tc.want {
				t.Fatalf("touches = %v, want %t", got, tc.want)
			}
		})
	}
}
