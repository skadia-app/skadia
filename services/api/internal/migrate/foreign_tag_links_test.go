package migrate

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// foreignTagLinks counts the links to a tag of another account, for an
// operator who wants to know whether an installation holds any.
const foreignTagLinks = `SELECT 'route_tags', count(*)
    FROM route_tags l JOIN planned_routes r ON r.id = l.route_id JOIN tags t ON t.id = l.tag_id
    WHERE r.user_id IS DISTINCT FROM t.user_id
    UNION ALL
    SELECT 'activity_tag_removals', count(*)
    FROM activity_tag_removals l JOIN activities a ON a.id = l.activity_id JOIN tags t ON t.id = l.tag_id
    WHERE a.user_id IS DISTINCT FROM t.user_id`

// An installation can hold older links between a route or an activity of
// one account and a tag of another. The account of the route or activity
// sees such a link without the tag behind it and may remove it, but adds no
// new one. The account of the tag does not see the link, and the link goes
// when it deletes the tag.
func TestForeignTagLinks(t *testing.T) {
	tx, owner, other, as := boundTx(t)
	ctx := t.Context()
	execRuleSQL(t, tx, `INSERT INTO planned_routes (id,user_id,name,sport_type,profile,geometry,waypoints,segments)
        VALUES ($1,$1,'route','cycling','trekking','SRID=4326;LINESTRING(0 0,1 1)','[]','[]')`, owner)
	spare := uuid.NewString()
	execRuleSQL(t, tx, `INSERT INTO tags (id,user_id,name) VALUES ($1,$1,'theirs'),($2,$1,'spare')`, other, spare)
	undone := errors.New("undone")
	counted := func() map[string]int {
		t.Helper()
		rows, err := tx.Query(ctx, foreignTagLinks)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]int{}
		var table string
		var links int
		if _, err := pgx.ForEachRow(rows, []any{&table, &links}, func() error {
			found[table] = links
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	before := counted()
	for table, link := range map[string]string{
		"route_tags":            `INSERT INTO route_tags (route_id,tag_id) VALUES ($1,$2)`,
		"activity_tag_removals": `INSERT INTO activity_tag_removals (activity_id,tag_id,removed_at) VALUES ($1,$2,now())`,
	} {
		execRuleSQL(t, tx, link, owner, other)
		var links, tags int
		if err := as("skadia_account", owner, func(sp pgx.Tx) error {
			return sp.QueryRow(ctx, `SELECT count(*), count(t.id) FROM `+table+` l LEFT JOIN tags t ON t.id=l.tag_id WHERE l.tag_id=$1`, other).Scan(&links, &tags)
		}); err != nil || links != 1 || tags != 0 {
			t.Errorf("%s: its account sees %d links and %d tags behind them: %v", table, links, tags, err)
		}
		if err := as("skadia_account", owner, func(sp pgx.Tx) error {
			_, err := sp.Exec(ctx, link, owner, spare)
			return err
		}); !refused(err) {
			t.Errorf("%s: a new link to a tag of another account: %v", table, err)
		}
		// Removing works. It is undone here, so that the tag's account finds the link.
		var removed int64
		if err := as("skadia_account", owner, func(sp pgx.Tx) error {
			gone, err := sp.Exec(ctx, `DELETE FROM `+table+` WHERE tag_id=$1`, other)
			if err != nil {
				return err
			}
			removed = gone.RowsAffected()
			return undone
		}); !errors.Is(err, undone) || removed != 1 {
			t.Errorf("%s: its account removed %d links: %v", table, removed, err)
		}
		if err := as("skadia_account", other, func(sp pgx.Tx) error {
			gone, err := sp.Exec(ctx, `DELETE FROM `+table)
			if err == nil {
				removed = gone.RowsAffected()
				err = sp.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&links)
			}
			return err
		}); err != nil || removed != 0 || links != 0 {
			t.Errorf("%s: the tag's account sees %d links and removed %d: %v", table, links, removed, err)
		}
	}
	if after := counted(); len(after) != 2 || after["route_tags"] != before["route_tags"]+1 ||
		after["activity_tag_removals"] != before["activity_tag_removals"]+1 {
		t.Errorf("the count for operators found %v after one link per table, before %v", after, before)
	}
	if err := as("skadia_account", other, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `DELETE FROM tags WHERE id=$1`, other)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM route_tags WHERE tag_id=$1) + (SELECT count(*) FROM activity_tag_removals WHERE tag_id=$1)`, other).Scan(&left); err != nil || left != 0 {
		t.Fatalf("links left after the tag is gone: %d, %v", left, err)
	}
}
