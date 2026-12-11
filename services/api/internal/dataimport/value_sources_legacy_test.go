package dataimport

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// An archive exported before value decisions (schema 415) is imported with
// its legacy correction flags converted: elevation_source 'gps' (old
// elevation reset) is normalised to device instead of failing the row, a
// 'computed' distance becomes a user decision gps and a 'dem' elevation a
// user decision dem in the imported-dem fallback, as migration 000418 does
// for a database.
func TestImportLegacyValueSources(t *testing.T) {
	ctx := context.Background()
	pool := testDB(t)
	userID := createTestUser(t, pool)
	src := uuid.NewString()
	now := time.Date(2031, 4, 5, 9, 0, 0, 0, time.UTC).Format(time.RFC3339)

	activity := func(title string, cols map[string]any) map[string]any {
		row := map[string]any{
			"id": uuid.NewString(), "user_id": src, "title": title, "sport_type": "hiking",
			"started_at": now, "distance_m": 10000.0, "elevation_gain_m": 300.0, "elevation_loss_m": 290.0,
		}
		for k, v := range cols {
			row[k] = v
		}
		return row
	}
	zipPath := buildExportZip(t, zipBuildOpts{
		sourceUserID:    src,
		schemaMigration: 415,
		activities: []map[string]any{
			activity("Reset", map[string]any{"elevation_source": "gps", "distance_source": "device"}),
			activity("Computed", map[string]any{"elevation_source": "recording", "distance_source": "computed", "distance_m": 11000.0}),
			activity("Model", map[string]any{"elevation_source": "dem", "distance_source": "device", "elevation_gain_m": 420.0, "elevation_loss_m": 410.0}),
			activity("Plain", map[string]any{"elevation_source": "device", "distance_source": "device"}),
		},
	})

	result, err := newEngine(pool).RunImport(ctx, ImportInput{Source: openZipSource(t, zipPath), TargetUserID: userID})
	if err != nil {
		t.Fatalf("RunImport: %v", err)
	}
	if result.EntitiesFailed != 0 {
		t.Fatalf("EntitiesFailed = %d, want 0: %+v", result.EntitiesFailed, result.Errors)
	}

	type act struct {
		id                   string
		elevSrc, distSrc     *string
		gain, loss, distance *float64
	}
	load := func(title string) act {
		t.Helper()
		var a act
		if err := pool.QueryRow(ctx, `
			SELECT id::text, elevation_source, distance_source, elevation_gain_m, elevation_loss_m, distance_m
			FROM activities WHERE user_id = $1 AND title = $2`, userID, title).Scan(
			&a.id, &a.elevSrc, &a.distSrc, &a.gain, &a.loss, &a.distance); err != nil {
			t.Fatalf("activity %q not imported: %v", title, err)
		}
		return a
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	eq := func(p *float64, want float64) bool { return p != nil && *p == want }
	type decision struct {
		source, origin, reason, review string
		fileKnown                      bool
		applied, appliedLoss           *float64
	}
	decisions := func(id string) map[string]decision {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT metric, source, origin, COALESCE(reason_code, ''), COALESCE(review_state, ''),
			       file_value IS NOT NULL, applied_value, applied_loss_value
			FROM activity_value_decisions WHERE activity_id = $1 AND user_id = $2`, id, userID)
		if err != nil {
			t.Fatalf("decisions: %v", err)
		}
		defer rows.Close()
		out := map[string]decision{}
		for rows.Next() {
			var m string
			var d decision
			if err := rows.Scan(&m, &d.source, &d.origin, &d.reason, &d.review, &d.fileKnown, &d.applied, &d.appliedLoss); err != nil {
				t.Fatalf("scan decision: %v", err)
			}
			out[m] = d
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("decisions rows: %v", err)
		}
		return out
	}

	reset := load("Reset")
	if str(reset.elevSrc) != "device" || len(decisions(reset.id)) != 0 {
		t.Fatalf("reset activity: elevation_source %s, decisions %+v; want device without a decision", str(reset.elevSrc), decisions(reset.id))
	}

	computed := load("Computed")
	d := decisions(computed.id)
	if dd, ok := d["distance"]; !ok || dd.source != "gps" || dd.origin != "user" || dd.reason != "migrated" ||
		dd.review != "acknowledged" || dd.fileKnown || !eq(dd.applied, 11000) || len(d) != 1 {
		t.Fatalf("computed distance: decisions %+v, want one acknowledged user gps decision with applied 11000", d)
	}
	if str(computed.distSrc) != "computed" || !eq(computed.distance, 11000) {
		t.Fatalf("computed distance columns: %s %v", str(computed.distSrc), computed.distance)
	}

	model := load("Model")
	d = decisions(model.id)
	if dd, ok := d["elevation"]; !ok || dd.source != "dem" || dd.origin != "user" || dd.reason != "dem_unavailable" ||
		dd.review != "open" || dd.fileKnown || !eq(dd.applied, 420) || !eq(dd.appliedLoss, 410) || len(d) != 1 {
		t.Fatalf("dem elevation: decisions %+v, want one open dem_unavailable user dem decision with applied 420/410", d)
	}
	if str(model.elevSrc) != "device" || !eq(model.gain, 420) || !eq(model.loss, 410) {
		t.Fatalf("dem elevation columns: mirror %s gain %v loss %v, want device 420/410", str(model.elevSrc), model.gain, model.loss)
	}

	plain := load("Plain")
	if len(decisions(plain.id)) != 0 || str(plain.elevSrc) != "device" {
		t.Fatalf("plain activity changed: %s %+v", str(plain.elevSrc), decisions(plain.id))
	}
}

// A newer archive keeps its activities as exported; it carries its own
// decision rows.
func TestNormalizeLegacyElevationSourceOnlyForOldArchives(t *testing.T) {
	for _, tc := range []struct {
		migration int
		in, want  any
	}{
		{415, "gps", "device"},
		{417, "gps", "device"},
		{415, "something", "device"},
		{415, "dem", "dem"},
		{415, "recording", "recording"},
		{415, nil, nil},
		{418, "dem", "dem"},
	} {
		row := applyTransformers(tc.migration, "activities", map[string]any{"elevation_source": tc.in})
		if row["elevation_source"] != tc.want {
			t.Errorf("migration %d, %v: got %v, want %v", tc.migration, tc.in, row["elevation_source"], tc.want)
		}
	}
}
