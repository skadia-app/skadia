package dataimport

import (
	"maps"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestOverlayInsertionPreservesSubjectValidation(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Temporary tables isolate the insertion boundary from archive preparation
	// and make each subject/version combination explicit.
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE segments (id uuid PRIMARY KEY);
		CREATE TEMP TABLE segment_versions (id uuid PRIMARY KEY, segment_id uuid);
		CREATE TEMP TABLE route_course_publications (id uuid PRIMARY KEY, course_segment_version_id uuid, retired_at timestamptz);
		CREATE TEMP TABLE activities (id uuid PRIMARY KEY);
		CREATE TEMP TABLE target_activity_observations (id uuid PRIMARY KEY);
		CREATE TEMP TABLE target_reports (id uuid PRIMARY KEY);
		CREATE TEMP TABLE target_user_content (id uuid PRIMARY KEY);
	`); err != nil {
		t.Fatal(err)
	}
	course, version, otherVersion, active, retired, activity := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO segments VALUES ($1)`, []any{course}},
		{`INSERT INTO segment_versions VALUES ($1,$2), ($3,$4)`, []any{version, course, otherVersion, uuid.NewString()}},
		{`INSERT INTO route_course_publications VALUES ($1,$2,NULL), ($3,$2,now())`, []any{active, version, retired}},
		{`INSERT INTO activities VALUES ($1)`, []any{activity}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name string
		row  map[string]any
		want insertResult
	}{
		{"course version", map[string]any{"overlay_subject_kind": "course", "subject_id": course, "target_version_id": version}, inserted},
		{"different course version", map[string]any{"overlay_subject_kind": "course", "subject_id": course, "target_version_id": otherVersion}, skippedWithWarning},
		{"active publication", map[string]any{"overlay_subject_kind": "route_publication", "subject_id": active, "target_version_id": version}, inserted},
		{"publication version mismatch", map[string]any{"overlay_subject_kind": "route_publication", "subject_id": active, "target_version_id": otherVersion}, skippedWithWarning},
		{"retired versioned publication", map[string]any{"overlay_subject_kind": "route_publication", "subject_id": retired, "target_version_id": version}, skippedWithWarning},
		{"retired unversioned publication", map[string]any{"overlay_subject_kind": "route_publication", "subject_id": retired}, inserted},
		{"linked activities", map[string]any{"overlay_subject_kind": "course", "subject_id": course, "activity_id": activity, "source_activity_id": activity}, inserted},
		{"missing activity", map[string]any{"overlay_subject_kind": "course", "subject_id": course, "activity_id": uuid.NewString()}, skippedWithWarning},
		{"missing source activity", map[string]any{"overlay_subject_kind": "course", "subject_id": course, "source_activity_id": uuid.NewString()}, skippedWithWarning},
	}
	engine := &Engine{}
	for _, table := range []string{"target_activity_observations", "target_reports", "target_user_content"} {
		spec := findSpecByName(table)
		if spec.Name != table {
			t.Fatalf("table %q is not registered", table)
		}
		for _, tc := range cases {
			t.Run(table+"/"+tc.name, func(t *testing.T) {
				row := maps.Clone(tc.row)
				id := uuid.NewString()
				row["id"] = id
				got, err := engine.insertRow(ctx, tx, spec, row, nil, "", "", []string{"id"}, nil, nil)
				if err != nil || got != tc.want {
					t.Fatalf("result=%v err=%v, want %v", got, err, tc.want)
				}
				var exists bool
				if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM "+pgx.Identifier{table}.Sanitize()+" WHERE id=$1)", id).Scan(&exists); err != nil {
					t.Fatal(err)
				}
				if exists != (tc.want == inserted) {
					t.Fatalf("stored=%v, result=%v", exists, tc.want)
				}
			})
		}
	}
}
