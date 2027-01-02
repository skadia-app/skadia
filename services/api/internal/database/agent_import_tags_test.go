package database

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestAddImportedTags(t *testing.T) {
	f := newImportFixture(t)
	other, err := f.db.CreateTag(f.ctx, f.user, "Fog", "#336699", "#ffffff", false, nil, nil, "and", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, stranger := userTestDB(t)
	var foreign, system string
	if err := f.owner.Pool.QueryRow(t.Context(), `INSERT INTO tags (user_id, name) VALUES ($1, 'Someone else') RETURNING id`, stranger).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.Pool.QueryRow(t.Context(), `INSERT INTO tags (user_id, name, is_system) VALUES ($1, 'A system tag', true) RETURNING id`, f.user).Scan(&system); err != nil {
		t.Fatal(err)
	}
	var activity string
	if err := pgx.BeginFunc(f.ctx, f.db.Pool, func(tx pgx.Tx) error {
		if err := LockUserTagAutomationLifecycleTx(f.ctx, tx, f.user); err != nil {
			return err
		}
		tags, err := LockImportedTagsTx(f.ctx, tx, f.user, []string{f.tag, other.ID, foreign, system, uuid.NewString()})
		if err != nil || len(tags) != 2 {
			t.Errorf("tags = %v, want 2", tags)
			return err
		}
		inserted, err := f.db.InsertActivityTx(f.ctx, tx, f.user, f.recording)
		if err != nil {
			return err
		}
		activity = inserted.ID
		return AddImportedTagsTx(f.ctx, tx, f.user, activity, tags)
	}); err != nil {
		t.Fatal(err)
	}
	var names, linked []string
	if err := f.owner.Pool.QueryRow(t.Context(), `SELECT tags, ARRAY(SELECT t.name FROM activity_tags l JOIN tags t ON t.id = l.tag_id
		WHERE l.activity_id = a.id AND l.assigned_by = 'agent_tool' ORDER BY t.name) FROM activities a WHERE id = $1`, activity).Scan(&names, &linked); err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	if want := []string{"Commute by ferry", "Fog"}; !slices.Equal(names, want) || !slices.Equal(linked, want) {
		t.Errorf("tags = %q, linked %q, want %q", names, linked, want)
	}
}
