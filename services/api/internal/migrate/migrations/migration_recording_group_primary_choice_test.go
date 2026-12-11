package migrations_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	recordingGroupPrimaryChoiceUp   = "000416_recording_group_primary_choice.up.sql"
	recordingGroupPrimaryChoiceDown = "000416_recording_group_primary_choice.down.sql"
	recordingGroupsBaseMigration    = "000266_recording_groups.up.sql"
)

func readRecordingGroupPrimaryChoiceSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// originalSyncGroupSecondaryBody returns the body of fn_sync_group_secondary
// as created by the recording groups migration.
func originalSyncGroupSecondaryBody(t *testing.T) string {
	t.Helper()
	src := readRecordingGroupPrimaryChoiceSQL(t, recordingGroupsBaseMigration)
	const head = "CREATE OR REPLACE FUNCTION fn_sync_group_secondary() RETURNS TRIGGER AS $$"
	start := strings.Index(src, head)
	if start < 0 {
		t.Fatalf("fn_sync_group_secondary not found in %s", recordingGroupsBaseMigration)
	}
	body := src[start+len(head):]
	end := strings.Index(body, "$$ LANGUAGE plpgsql;")
	if end < 0 {
		t.Fatalf("end of fn_sync_group_secondary not found")
	}
	return body[:end]
}

type recordingGroupPrimaryChoiceSchema struct {
	column, pickFn, richnessFn, resetTrigger bool
	syncBody                                 string
}

func loadRecordingGroupPrimaryChoiceSchema(t *testing.T, tx pgx.Tx) recordingGroupPrimaryChoiceSchema {
	t.Helper()
	ctx := context.Background()
	var s recordingGroupPrimaryChoiceSchema
	if err := tx.QueryRow(ctx, `
		SELECT
		  EXISTS (SELECT 1 FROM information_schema.columns
		           WHERE table_name = 'recording_groups' AND column_name = 'primary_choice'),
		  EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'fn_recording_group_pick_primary'),
		  EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'fn_recording_group_field_richness'),
		  EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_group_primary_choice_reset'),
		  (SELECT prosrc FROM pg_proc WHERE proname = 'fn_sync_group_secondary')`,
	).Scan(&s.column, &s.pickFn, &s.richnessFn, &s.resetTrigger, &s.syncBody); err != nil {
		t.Fatalf("inspect schema: %v", err)
	}
	return s
}

// Down restores fn_sync_group_secondary exactly and removes everything the
// up migration added; up/down/up is repeatable.
func TestMigration_RecordingGroupPrimaryChoice_UpDownUp(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	up := readRecordingGroupPrimaryChoiceSQL(t, recordingGroupPrimaryChoiceUp)
	down := readRecordingGroupPrimaryChoiceSQL(t, recordingGroupPrimaryChoiceDown)
	original := originalSyncGroupSecondaryBody(t)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	assertUp := func(stage string) {
		t.Helper()
		s := loadRecordingGroupPrimaryChoiceSchema(t, tx)
		if !s.column || !s.pickFn || !s.richnessFn || !s.resetTrigger {
			t.Fatalf("%s: schema incomplete: %+v", stage, s)
		}
		if !strings.Contains(s.syncBody, "fn_recording_group_pick_primary") {
			t.Fatalf("%s: fn_sync_group_secondary does not use the rule function", stage)
		}
	}
	assertDown := func(stage string) {
		t.Helper()
		s := loadRecordingGroupPrimaryChoiceSchema(t, tx)
		if s.column || s.pickFn || s.richnessFn || s.resetTrigger {
			t.Fatalf("%s: objects left after down: %+v", stage, s)
		}
		if s.syncBody != original {
			t.Fatalf("%s: fn_sync_group_secondary differs from the original definition", stage)
		}
	}

	assertUp("initial")
	for i := range 2 {
		if _, err := tx.Exec(ctx, down); err != nil {
			t.Fatalf("down #%d: %v", i+1, err)
		}
		assertDown("after down")
		if _, err := tx.Exec(ctx, up); err != nil {
			t.Fatalf("up #%d: %v", i+1, err)
		}
		assertUp("after up")
	}
}

// Existing groups get 'legacy' and keep their primary; new groups default to
// 'auto'; unknown origins are rejected.
func TestMigration_RecordingGroupPrimaryChoice_BackfillsLegacy(t *testing.T) {
	pool := migrationTestPool(t)
	ctx := context.Background()
	up := readRecordingGroupPrimaryChoiceSQL(t, recordingGroupPrimaryChoiceUp)
	down := readRecordingGroupPrimaryChoiceSQL(t, recordingGroupPrimaryChoiceDown)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, down); err != nil {
		t.Fatalf("down: %v", err)
	}

	userID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "mig_rgpc_"+userID[:8], "mig_rgpc_"+userID[:8]+"@example.com",
	); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	start := time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)
	insertActivity := func(span time.Duration) string {
		id := uuid.NewString()
		if _, err := tx.Exec(ctx,
			`INSERT INTO activities (id, user_id, sport_type, started_at, ended_at, has_gps, avg_heart_rate)
			 VALUES ($1, $2, 'cycling', $3, $4, true, 130)`,
			id, userID, start, start.Add(span),
		); err != nil {
			t.Fatalf("insert activity: %v", err)
		}
		return id
	}
	short := insertActivity(time.Hour)
	long := insertActivity(5 * time.Hour)

	// A pre-migration group whose primary the new rule would not choose.
	groupID := uuid.NewString()
	if _, err := tx.Exec(ctx,
		`INSERT INTO recording_groups (id, user_id, primary_activity_id) VALUES ($1, $2, $3)`,
		groupID, userID, short,
	); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3)`,
		groupID, short, long,
	); err != nil {
		t.Fatalf("insert members: %v", err)
	}
	// Run the deferred membership trigger now, under the old definition.
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL IMMEDIATE`); err != nil {
		t.Fatalf("set constraints immediate: %v", err)
	}
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL DEFERRED`); err != nil {
		t.Fatalf("set constraints deferred: %v", err)
	}

	if _, err := tx.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}

	var primary, choice string
	if err := tx.QueryRow(ctx,
		`SELECT primary_activity_id::text, primary_choice FROM recording_groups WHERE id = $1`, groupID,
	).Scan(&primary, &choice); err != nil {
		t.Fatalf("load group: %v", err)
	}
	if primary != short || choice != "legacy" {
		t.Fatalf("existing group after up = %s (%s), want unchanged primary %s (legacy)", primary, choice, short)
	}

	var newChoice string
	if err := tx.QueryRow(ctx,
		`INSERT INTO recording_groups (user_id) VALUES ($1) RETURNING primary_choice`, userID,
	).Scan(&newChoice); err != nil {
		t.Fatalf("insert new group: %v", err)
	}
	if newChoice != "auto" {
		t.Fatalf("new group primary_choice = %q, want auto", newChoice)
	}

	if _, err := tx.Exec(ctx, `SAVEPOINT bad_choice`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE recording_groups SET primary_choice = 'manual' WHERE id = $1`, groupID,
	); err == nil {
		t.Fatalf("unknown primary_choice accepted")
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT bad_choice`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}
}
