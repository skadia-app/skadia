package migrations_test

import (
	"testing"

	"github.com/google/uuid"
)

func TestMigration_MultisportVirtualFlag(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "multisport_virtual_flag")
	tx := recordingsViewTx(t)
	user := recordingsViewUser(t, tx)
	mixed, virtual, merged := recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil), recordingsViewActivity(t, tx, user, nil)
	for parent, legs := range map[string][]bool{mixed: {true, false}, virtual: {true, true}, merged: {false}} {
		for _, isVirtual := range legs {
			leg := recordingsViewActivity(t, tx, user, &parent)
			recordingsViewExec(t, tx, `UPDATE activities SET is_virtual = $2 WHERE id = $1`, leg, isVirtual)
			if parent == merged {
				recordingsViewExec(t, tx, `INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id)
					VALUES ($1, $2, 'gps', $3)`, merged, leg, user)
			}
		}
	}
	all := []string{mixed, virtual, merged}
	recordingsViewExec(t, tx, `UPDATE activities SET is_virtual = true WHERE id = ANY($1::uuid[])`, all)

	assert := func(step string, want map[string]bool) {
		t.Helper()
		for id, flag := range want {
			var isVirtual, excluded bool
			if err := tx.QueryRow(t.Context(), `SELECT is_virtual, exclude_from_heatmap FROM activities WHERE id = $1`,
				uuid.MustParse(id)).Scan(&isVirtual, &excluded); err != nil {
				t.Fatal(err)
			}
			if isVirtual != flag || excluded != flag {
				t.Errorf("%s: virtual/excluded = %v/%v, want %v", step, isVirtual, excluded, flag)
			}
		}
	}
	assert("before", map[string]bool{mixed: true, virtual: true, merged: true})
	recordingsViewExec(t, tx, up)
	assert("up", map[string]bool{mixed: false, virtual: true, merged: true})
	recordingsViewExec(t, tx, down)
	assert("down", map[string]bool{mixed: true, virtual: true, merged: true})
}
