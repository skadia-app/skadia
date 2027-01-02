package auth

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildExportQuery_Geometry(t *testing.T) {
	cols := []columnInfo{
		{Name: "id", UDTName: "uuid"},
		{Name: "center", UDTName: "geometry"},
		{Name: "name", UDTName: "text"},
	}

	query, activeCols := buildExportQuery(cols, "some_table", "user_id = $1")

	if !strings.Contains(query, `ST_AsGeoJSON("center")::jsonb AS "center"`) {
		t.Errorf("expected ST_AsGeoJSON rewrite for center, got: %s", query)
	}
	if len(activeCols) != 3 {
		t.Errorf("expected 3 active cols, got %d", len(activeCols))
	}
	if activeCols[1].UDTName != "jsonb" {
		t.Errorf("expected activeCols[1].UDTName == jsonb, got %q", activeCols[1].UDTName)
	}
}

func TestBuildExportQuery_DeniedColumns(t *testing.T) {
	cols := []columnInfo{
		{Name: "id", UDTName: "uuid"},
		{Name: "password_hash", UDTName: "text"},
		{Name: "username", UDTName: "text"},
	}

	query, activeCols := buildExportQuery(cols, "users", "id = $1")

	if strings.Contains(query, "password_hash") {
		t.Errorf("expected password_hash to be excluded, got: %s", query)
	}
	if len(activeCols) != 2 {
		t.Errorf("expected 2 active cols (id, username), got %d", len(activeCols))
	}
}

func TestExportActivityCounting(t *testing.T) {
	columns := []columnInfo{{Name: "exclude_from_stats", UDTName: "bool"}}
	want := []string{"exclude_from_totals", "exclude_from_load", "exclude_from_records", "exclude_from_segments",
		"exclude_from_places", "exclude_from_heatmap", "exclude_from_gear"}
	for _, name := range want {
		columns = append(columns, columnInfo{Name: name, UDTName: "bool"})
	}
	query, active := buildExportQuery(columns, "activities", "user_id = $1")
	if strings.Contains(query, "exclude_from_stats") || !slices.Equal(active, columns[1:]) {
		t.Errorf("activity projection = %s (%v)", query, active)
	}
	names := columnsMapToExported(map[string][]columnInfo{"activities": columns})["activities"]
	if !slices.Equal(names, want) {
		t.Errorf("activity export columns = %v, want %v", names, want)
	}
}

func TestPhotoExportOmitsEmbeddingAttemptState(t *testing.T) {
	const table = "activity_photos"
	cols := []columnInfo{
		{Name: "id", UDTName: "uuid"},
		{Name: "clip_embedding", UDTName: "vector"},
		{Name: "clip_embedding_error", UDTName: "text"},
		{Name: "clip_embedding_error_file_id", UDTName: "uuid"},
		{Name: "clip_embedding_error_file_updated_at", UDTName: "timestamptz"},
	}
	query, active := buildExportQuery(cols, table, "user_id = $1")
	if strings.Contains(query, "clip_embedding_error") || !strings.Contains(query, `"clip_embedding"`) || !slices.Equal(active, cols[:2]) {
		t.Fatalf("unexpected photo row projection: %s (%v)", query, active)
	}
	names := columnsMapToExported(map[string][]columnInfo{table: cols})[table]
	if !slices.Equal(names, []string{"id", "clip_embedding"}) {
		t.Fatalf("unexpected portable photo schema: %v", names)
	}
}

func TestBuildExportQuery_MultipleGeometry(t *testing.T) {
	cols := []columnInfo{
		{Name: "id", UDTName: "uuid"},
		{Name: "center", UDTName: "geometry"},
		{Name: "polygon", UDTName: "geometry"},
		{Name: "radius_m", UDTName: "float8"},
	}

	query, activeCols := buildExportQuery(cols, "user_privacy_zones", "user_id = $1")

	if !strings.Contains(query, `ST_AsGeoJSON("center")::jsonb AS "center"`) {
		t.Errorf("expected ST_AsGeoJSON rewrite for center, got: %s", query)
	}
	if !strings.Contains(query, `ST_AsGeoJSON("polygon")::jsonb AS "polygon"`) {
		t.Errorf("expected ST_AsGeoJSON rewrite for polygon, got: %s", query)
	}
	if len(activeCols) != 4 {
		t.Errorf("expected 4 active cols, got %d", len(activeCols))
	}
	// Both geometry cols should be rewritten to jsonb
	for _, col := range activeCols {
		if col.UDTName == "geometry" {
			t.Errorf("expected no raw geometry cols in activeCols, but found one: %q", col.Name)
		}
	}
}

func TestBuildExportQuery_NoSpecialCols(t *testing.T) {
	cols := []columnInfo{
		{Name: "id", UDTName: "uuid"},
		{Name: "name", UDTName: "text"},
		{Name: "color", UDTName: "text"},
		{Name: "default_sport_predicates", UDTName: "jsonb"},
	}

	query, activeCols := buildExportQuery(cols, "gear", "user_id = $1")

	if strings.Contains(query, "ST_AsGeoJSON") {
		t.Errorf("expected plain SELECT without ST_AsGeoJSON, got: %s", query)
	}
	if !strings.HasPrefix(query, `SELECT "id", "name", "color", "default_sport_predicates" FROM "gear"`) {
		t.Errorf("expected plain SELECT with all cols, got: %s", query)
	}
	if len(activeCols) != 4 {
		t.Errorf("expected 4 active cols, got %d", len(activeCols))
	}
	if activeCols[3].Name != "default_sport_predicates" {
		t.Errorf("expected default_sport_predicates to remain exported, got active cols: %#v", activeCols)
	}
}

func TestFormatUUID(t *testing.T) {
	// Standard UUID round-trip: known bytes → standard 8-4-4-4-12 string.
	tests := []struct {
		name string
		in   [16]byte
		want string
	}{
		{
			name: "all zeros",
			in:   [16]byte{},
			want: "00000000-0000-0000-0000-000000000000",
		},
		{
			name: "user dev (id=1)",
			in:   [16]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1},
			want: "00000000-0000-0000-0000-000000000001",
		},
		{
			name: "all 0xff",
			in:   [16]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
			want: "ffffffff-ffff-ffff-ffff-ffffffffffff",
		},
		{
			name: "mixed",
			in:   [16]byte{0xde, 0xad, 0xbe, 0xef, 0xca, 0xfe, 0xba, 0xbe, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0},
			want: "deadbeef-cafe-babe-1234-56789abcdef0",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatUUID(tc.in)
			if got != tc.want {
				t.Errorf("formatUUID(%v) = %q, want %q", tc.in, got, tc.want)
			}
			if len(got) != 36 {
				t.Errorf("formatUUID length = %d, want 36", len(got))
			}
		})
	}
}

func TestIsDenied(t *testing.T) {
	// Sync with ExportDenyColumns in gdpr_columns.go.
	// totp_secret + recovery_codes are NOT in the deny-list because TOTP/2FA
	// is not yet implemented in Skadia — when those columns are added to
	// `users`, both the deny-list and this test must be updated.
	tests := []struct {
		table  string
		column string
		want   bool
	}{
		{"users", "password_hash", true},
		{"users", "system_artifacts_version", true},
		{"users", "fusion_invalidation_seq", true},
		{"users", "fusion_computed_seq", true},
		{"users", "fusion_invalidated_at", true},
		{"users", "totp_secret", false},    // not in schema yet, not in deny-list
		{"users", "recovery_codes", false}, // not in schema yet, not in deny-list
		{"users", "username", false},
		{"oauth_connections", "provider", false},
		{"tags", "activity_count", true},
		{"tags", "name", false},
		{"user_map_layers", "auth_secret_enc", true},
		{"user_map_layers", "auth_header", false},
		{"object_access_grants", "link_token_hash", true},
		{"object_access_grants", "principal_selector_hash", false},
		{"gear", "name", false},
		{"gear", "password_hash", false}, // same column name, different (unlisted) table
		{"task_schedules", "last_rule_triggered_at", true},
		{"task_schedules", "disabled_run_requested_at", true},
		{"task_schedules", "label", false},
		{"activity_lift_candidates", "meters_due_at", true},
		{"activity_lift_candidates", "rejected_by_user", false},
	}

	for _, tc := range tests {
		got := isDenied(tc.table, tc.column)
		if got != tc.want {
			t.Errorf("isDenied(%q, %q) = %v, want %v", tc.table, tc.column, got, tc.want)
		}
	}
}

func TestRoutePublicationPortableSourceTablesAreExported(t *testing.T) {
	specs := gdprExportTables()
	specByTable := make(map[string]gdprExportTableSpec, len(specs))
	for _, spec := range specs {
		specByTable[spec.table] = spec
	}

	required := []string{
		"planned_routes",
		"segments",
		"segment_versions",
		"course_version_controls",
	}
	for _, table := range required {
		if !slices.Contains(ExportedTables, table) {
			t.Fatalf("%s missing from ExportedTables", table)
		}
		spec, ok := specByTable[table]
		if !ok {
			t.Fatalf("%s missing from gdprExportTables", table)
		}
		if spec.where == "" {
			t.Fatalf("%s export has empty ownership scope", table)
		}
	}
	if !isDenied("object_access_grants", "link_token_hash") {
		t.Fatal("object_access_grants.link_token_hash must not be exported")
	}
}

func TestReferenceTargetNonPortableStateIsNotPrimaryExportData(t *testing.T) {
	nonPortable := []string{
		"planned_route_snapshots",
		"route_publication_privacy_reviews",
		"route_course_publications",
		"route_relationships",
		"route_course_relationships",
		"route_profile_snapshots",
		"route_publication_events",
		"object_access_scopes",
		"object_access_grants",
		"governance_scopes",
		"governance_actor_roles",
		"governance_scope_target_bindings",
		"target_change_events",
		"target_revision_snapshots",
		"target_report_status_events",
	}

	for _, table := range nonPortable {
		if slices.Contains(ExportedTables, table) {
			t.Fatalf("%s is non-portable route/access/audit state and must not be listed as exported primary data", table)
		}
		for _, spec := range gdprExportTables() {
			if spec.table == table {
				t.Fatalf("%s is non-portable route/access/audit state and must not be emitted by gdprExportTables", table)
			}
		}
		switch GDPRRegistry[table] {
		case System, Derived:
		default:
			t.Fatalf("%s category = %v, want System or Derived", table, GDPRRegistry[table])
		}
	}
}

func TestBuildExportQueryActivityTimer(t *testing.T) {
	query, cols := buildExportQuery([]columnInfo{{Name: "elapsed_time_s", UDTName: "int4"}, {Name: "timer_time_s", UDTName: "int4"}, {Name: "moving_time_s", UDTName: "int4"}}, "activities", "user_id = $1")
	if len(cols) != 3 || !strings.Contains(query, "timer_time_s") {
		t.Fatalf("missing source timer: %s", query)
	}
}

func TestOperationExport(t *testing.T) {
	columns := []columnInfo{}
	for _, name := range []string{"access_name", "summary", "summary_params", "request_id", "request", "preview", "preview_hash", "has_request", "fingerprint"} {
		columns = append(columns, columnInfo{Name: name})
	}
	_, active := buildExportQuery(columns, "agent_operations", "user_id = $1")
	var names []string
	for _, c := range active {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"access_name", "summary", "summary_params", "request_id", "tool_name", "requested_at", "completed_at", "state"}) {
		t.Fatal(names)
	}
	if listed := columnsMapToExported(map[string][]columnInfo{"agent_operations": columns})["agent_operations"]; !slices.Equal(listed, names) {
		t.Errorf("columns.json lists %v", listed)
	}
}
