package migrations_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const primarySkipsFusionSourcesTopic = "recording_group_primary_skips_fusion_sources"

type pickPrimaryDefinition struct {
	body, config, owner string
}

func loadPickPrimaryDefinition(t *testing.T, tx pgx.Tx) pickPrimaryDefinition {
	t.Helper()
	var d pickPrimaryDefinition
	if err := tx.QueryRow(t.Context(), `SELECT prosrc, COALESCE(array_to_string(proconfig, ','), ''), proowner::regrole::text
		FROM pg_proc WHERE oid = 'public.fn_recording_group_pick_primary(uuid[])'::regprocedure`).Scan(&d.body, &d.config, &d.owner); err != nil {
		t.Fatal(err)
	}
	return d
}

// Down restores the rule exactly as the migration that introduced it created
// it, and the owner stays the same.
func TestMigration_RecordingGroupPrimarySkipsFusionSources_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, primarySkipsFusionSourcesTopic)
	created, _ := migrationSQLFilesByTopic(t, "recording_group_primary_choice")
	_, original, _ := strings.Cut(created, "FUNCTION fn_recording_group_pick_primary(p_activity_ids UUID[])\nRETURNS UUID\nLANGUAGE sql STABLE AS $$")
	original, _, found := strings.Cut(original, "$$;")
	if !found {
		t.Fatal("original definition not found")
	}
	tx := recordingsViewTx(t)
	current := loadPickPrimaryDefinition(t, tx)
	if current.body == original || !strings.Contains(current.config, "search_path=pg_catalog, public") {
		t.Fatalf("definition before down = %+v", current)
	}
	for range 2 {
		recordingsViewExec(t, tx, down)
		if got, want := loadPickPrimaryDefinition(t, tx), (pickPrimaryDefinition{original, "", current.owner}); got != want {
			t.Fatalf("after down = %+v, want %+v", got, want)
		}
		recordingsViewExec(t, tx, up)
		if got := loadPickPrimaryDefinition(t, tx); got != current {
			t.Fatalf("after up = %+v, want %+v", got, current)
		}
	}
}

// Groups chosen by the earlier rule keep their primary, also when it is a
// fusion source.
func TestMigration_RecordingGroupPrimarySkipsFusionSources_KeepsStoredPrimary(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, primarySkipsFusionSourcesTopic)
	tx := recordingsViewTx(t)
	recordingsViewExec(t, tx, down)
	user := recordingsViewUser(t, tx)
	source, merged := recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
	// Same span and data: the older row wins the tie under the earlier rule.
	recordingsViewExec(t, tx, `UPDATE activities SET created_at = created_at - INTERVAL '1 day' WHERE id = $1`, source)
	recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, 'gps', $3)`, merged, source, user)
	group := uuid.NewString()
	recordingsViewExec(t, tx, `INSERT INTO recording_groups (id, user_id) VALUES ($1, $2)`, group, user)
	recordingsViewExec(t, tx, `INSERT INTO recording_group_members (group_id, activity_id) VALUES ($1, $2), ($1, $3)`, group, source, merged)
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL IMMEDIATE`)
	recordingsViewExec(t, tx, `SET CONSTRAINTS ALL DEFERRED`)
	primary := func() (id string) {
		if err := tx.QueryRow(t.Context(), `SELECT primary_activity_id::text FROM recording_groups WHERE id = $1`, group).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := primary(); got != source {
		t.Fatalf("primary under the earlier rule = %s, want the source %s", got, source)
	}
	recordingsViewExec(t, tx, up)
	if got := primary(); got != source {
		t.Errorf("primary after up = %s, want it unchanged", got)
	}
	var pick string
	if err := tx.QueryRow(t.Context(), `SELECT fn_recording_group_pick_primary(array_agg(activity_id))::text
		FROM recording_group_members WHERE group_id = $1`, group).Scan(&pick); err != nil || pick != merged {
		t.Errorf("next automatic choice = %s, err %v; want the result %s", pick, err, merged)
	}
}
