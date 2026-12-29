package database

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestStoredDeveloperFields(t *testing.T) {
	if got := storedDeveloperFields(nil, model.DeveloperFieldsFormatScaled); got != nil {
		t.Errorf("empty fields = %#v, want nil", got)
	}

	legacy := map[string]any{"a": 1}
	if got := storedDeveloperFields(legacy, 0); len(got) != 1 || got["a"] != 1 {
		t.Errorf("unscaled fields = %#v, want unchanged", got)
	}

	scaled := map[string]any{"a": 1.5}
	got := storedDeveloperFields(scaled, model.DeveloperFieldsFormatScaled)
	if got[model.DeveloperFieldsFormatKey] != model.DeveloperFieldsFormatScaled || got["a"] != 1.5 {
		t.Errorf("scaled fields = %#v, want marker and value", got)
	}
	if _, exists := scaled[model.DeveloperFieldsFormatKey]; exists {
		t.Error("storedDeveloperFields modified the caller's map")
	}
}

func TestSplitStoredDeveloperFields(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stored     map[string]any
		wantLen    int
		wantNil    bool
		wantFormat int
	}{
		{"legacy row", map[string]any{"a": 1.0}, 1, false, 0},
		{"scaled row", map[string]any{"a": 1.5, model.DeveloperFieldsFormatKey: 1.0}, 1, false, 1},
		{"marker only", map[string]any{model.DeveloperFieldsFormatKey: 1.0}, 0, true, 1},
		{"later format version is kept", map[string]any{"a": 1.0, model.DeveloperFieldsFormatKey: 7.0}, 1, false, 7},
		{"invalid marker", map[string]any{"a": 1.0, model.DeveloperFieldsFormatKey: "x"}, 1, false, 0},
		{"fractional marker", map[string]any{"a": 1.0, model.DeveloperFieldsFormatKey: 1.5}, 1, false, 0},
		{"null column", nil, 0, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields, format := splitStoredDeveloperFields(tc.stored)
			if format != tc.wantFormat {
				t.Errorf("format = %d, want %d", format, tc.wantFormat)
			}
			if (fields == nil) != tc.wantNil || len(fields) != tc.wantLen {
				t.Errorf("fields = %#v, want len %d (nil=%v)", fields, tc.wantLen, tc.wantNil)
			}
			if _, exists := fields[model.DeveloperFieldsFormatKey]; exists {
				t.Errorf("marker still present in %#v", fields)
			}
			if format != 0 {
				if got := storedDeveloperFields(map[string]any{"a": 1.0}, format)[model.DeveloperFieldsFormatKey]; got != format {
					t.Errorf("format %d written back as %#v", format, got)
				}
			}
		})
	}
}

// TestStreamDeveloperFieldsFormatRoundTrip verifies that scaled stream points
// are stored with the format marker, that every reader hides the marker, and
// that a read-modify-write cycle keeps the stored format.
// Requires TEST_DATABASE_URL to be set.
func TestStreamDeveloperFieldsFormatRoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	db := &DB{Pool: pool}

	var userID string
	username := "devfield-format-" + uuid.NewString()
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (username, email, registration_source)
		VALUES ($1, $2, 'test')
		RETURNING id`, username, username+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})

	start := time.Date(2026, 5, 4, 7, 0, 0, 0, time.UTC)
	var activityID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO activities (user_id, sport_type, started_at)
		VALUES ($1, 'running', $2)
		RETURNING id`, userID, start).Scan(&activityID); err != nil {
		t.Fatalf("insert activity: %v", err)
	}

	points := []model.StreamPoint{
		{Time: start, DeveloperFields: map[string]any{"synthetic_temp": 33.02}, DeveloperFieldsFormat: model.DeveloperFieldsFormatScaled},
		{Time: start.Add(time.Second), DeveloperFields: map[string]any{"synthetic_temp": 3302}},
		{Time: start.Add(2 * time.Second)},
	}
	if err := db.InsertStreams(ctx, activityID, points); err != nil {
		t.Fatalf("InsertStreams: %v", err)
	}

	assertMarkers := func(stage string) {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT developer_fields ? $2, developer_fields IS NULL
			FROM activity_streams WHERE activity_id = $1 ORDER BY time`,
			activityID, model.DeveloperFieldsFormatKey)
		if err != nil {
			t.Fatalf("%s: query markers: %v", stage, err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var marked, isNull *bool
			if err := rows.Scan(&marked, &isNull); err != nil {
				t.Fatalf("%s: scan markers: %v", stage, err)
			}
			switch {
			case *isNull:
				got = append(got, "null")
			case *marked:
				got = append(got, "marked")
			default:
				got = append(got, "legacy")
			}
		}
		want := []string{"marked", "legacy", "null"}
		if len(got) != len(want) {
			t.Fatalf("%s: rows = %v, want %v", stage, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: rows = %v, want %v", stage, got, want)
			}
		}
	}
	assertMarkers("after insert")

	read, err := db.GetStreamPoints(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreamPoints: %v", err)
	}
	if len(read) != 3 {
		t.Fatalf("GetStreamPoints len = %d, want 3", len(read))
	}
	if read[0].DeveloperFieldsFormat != model.DeveloperFieldsFormatScaled || read[1].DeveloperFieldsFormat != 0 || read[2].DeveloperFieldsFormat != 0 {
		t.Errorf("DeveloperFieldsFormat = %d/%d/%d, want %d/0/0",
			read[0].DeveloperFieldsFormat, read[1].DeveloperFieldsFormat, read[2].DeveloperFieldsFormat,
			model.DeveloperFieldsFormatScaled)
	}
	for i, p := range read {
		if _, exists := p.DeveloperFields[model.DeveloperFieldsFormatKey]; exists {
			t.Errorf("GetStreamPoints[%d] exposes the format marker: %#v", i, p.DeveloperFields)
		}
	}
	if v, ok := read[0].DeveloperFields["synthetic_temp"].(float64); !ok || v != 33.02 {
		t.Errorf("scaled value = %#v, want 33.02", read[0].DeveloperFields["synthetic_temp"])
	}

	responses, err := db.GetStreams(ctx, activityID)
	if err != nil {
		t.Fatalf("GetStreams: %v", err)
	}
	for i, r := range responses {
		if _, exists := r.DeveloperFields[model.DeveloperFieldsFormatKey]; exists {
			t.Errorf("GetStreams[%d] exposes the format marker: %#v", i, r.DeveloperFields)
		}
	}
	if len(responses) != 3 || responses[0].DeveloperFieldsFormat != model.DeveloperFieldsFormatScaled || responses[1].DeveloperFieldsFormat != 0 {
		t.Errorf("GetStreams DeveloperFieldsFormat not restored: %d responses", len(responses))
	}
	body, err := json.Marshal(responses[0])
	if err != nil {
		t.Fatalf("marshal stream response: %v", err)
	}
	if strings.Contains(string(body), "Scaled") || strings.Contains(string(body), model.DeveloperFieldsFormatKey) {
		t.Errorf("stream response JSON exposes the format: %s", body)
	}

	fields, err := db.GetOwnedActivityDeveloperFields(ctx, userID, activityID)
	if err != nil {
		t.Fatalf("GetOwnedActivityDeveloperFields: %v", err)
	}
	if len(fields) != 1 || fields[0].FieldKey != "synthetic_temp" {
		t.Errorf("developer fields = %#v, want only synthetic_temp", fields)
	}

	// Rewrites (split, elevation correction) read points back and insert
	// them again; the stored format must survive that cycle.
	if _, err := pool.Exec(ctx, `DELETE FROM activity_streams WHERE activity_id = $1`, activityID); err != nil {
		t.Fatalf("delete streams: %v", err)
	}
	if err := db.InsertStreams(ctx, activityID, read); err != nil {
		t.Fatalf("re-insert streams: %v", err)
	}
	assertMarkers("after rewrite")
}

func TestDeveloperFieldCatalogAcrossAccounts(t *testing.T) {
	db := strictDB(t)
	app := uuid.New()
	ctx := dbaccount.System(t.Context(), dbaccount.Common)
	t.Cleanup(func() {
		if _, err := db.Pool.Exec(context.WithoutCancel(ctx), "DELETE FROM developer_field_definitions WHERE application_id=$1", app[:]); err != nil {
			t.Error(err)
		}
	})
	for _, name := range []string{"first", "second"} {
		defs := []model.DeveloperFieldDef{{ApplicationID: app[:], FieldName: name}}
		if err := db.UpsertDeveloperFieldDefs(dbaccount.As(t.Context(), uuid.NewString()), defs); err != nil {
			t.Fatal(err)
		}
	}
	var field string
	if err := db.Pool.QueryRow(ctx, "SELECT field_name FROM developer_field_definitions WHERE application_id=$1", app[:]).Scan(&field); err != nil || field != "first" {
		t.Fatalf("shared definition: %q, %v", field, err)
	}
}
