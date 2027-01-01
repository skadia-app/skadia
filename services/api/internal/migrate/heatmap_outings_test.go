package migrate

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMigration_HeatmapOutings_RoundTrip(t *testing.T) {
	f := mapFixtureBefore(t, "heatmap_outings")
	f.add("primary", f.owner, ownMapPlain, "")
	f.add("other", f.owner, ownMapJump, ownMapAll)
	f.group("primary", "other")
	excluded := f.add("excluded", f.owner, ownMapPlain, ownMapAll)
	virtual := f.add("virtual", f.owner, ownMapPlain, ownMapAll)
	execRuleSQL(t, f.pool, "UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", excluded)
	execRuleSQL(t, f.pool, "UPDATE activities SET is_virtual=true WHERE id=$1", virtual)
	before := f.rowIDs()["primary"]
	tile := func() [3]string {
		t.Helper()
		var result [3]string
		err := f.pool.QueryRow(t.Context(), `SELECT p.proowner::text, COALESCE(p.proacl::text,''), pg_get_functiondef(p.oid)
			FROM pg_proc p WHERE oid='public.heatmap_lines_mvt(integer,integer,integer,json)'::regprocedure`).
			Scan(&result[0], &result[1], &result[2])
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	old := tile()
	for pass := range 2 {
		f.seedCache(f.owner)
		f.up()
		rows := f.rowIDs()
		if !slices.Equal(rows["primary"], before) || len(rows["other"]) != 2 || len(rows["excluded"]) != 1 || len(rows["virtual"]) != 0 || f.cached() != 0 {
			t.Fatalf("unexpected stored lines on pass %d: %v", pass, rows)
		}
		if current := tile(); current[0] != old[0] || current[1] != old[1] || current[2] == old[2] {
			t.Fatal("tile owner, grants or definition after upgrade")
		}
		if pass == 0 {
			f.seedCache(f.owner)
			f.down()
			f.checkVersion("down", f.before)
			if rows := f.rowIDs(); len(rows) != 1 || !slices.Equal(rows["primary"], before) || f.cached() != 0 || tile() != old {
				t.Fatalf("rollback did not restore the writer and tile contract: %v", rows)
			}
		}
	}
}

// A writer holds a row the migration needs. Let exclusions, replacement
// lines and deletions commit while the backfill is waiting for its locks.
func TestMigration_HeatmapOutings_Concurrent(t *testing.T) {
	f := mapFixtureBefore(t, "heatmap_outings")
	owner := f.account()
	write := f.add("written", f.owner, ownMapPlain, ownMapAll)
	exclude := f.add("excluded", f.owner, ownMapPlain, ownMapAll)
	remove := f.add("removed", f.owner, ownMapPlain, ownMapAll)
	f.add("departing", owner, ownMapPlain, ownMapAll)
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck
	execRuleSQL(t, tx, "SELECT FROM activities WHERE id=$1 FOR UPDATE", write)
	execRuleSQL(t, tx, `INSERT INTO heatmap_lines(user_id,activity_id,sport_type,geom,geom_3857,activity_date)
		SELECT $1,activity_id,'cycling',track_full,ST_Transform(track_full,3857),CURRENT_DATE FROM activity_tracks WHERE activity_id=$2`, f.owner, write)
	execRuleSQL(t, tx, "UPDATE activities SET exclude_from_heatmap=true WHERE id=$1", exclude)
	execRuleSQL(t, tx, "DELETE FROM activities WHERE id=$1", remove)
	execRuleSQL(t, tx, "DELETE FROM users WHERE id=$1", owner)
	done := make(chan error, 1)
	go func() { done <- applyPendingMigration(ctx, f.pool, f.migration) }()
	f.waitBlocked(tx)
	// The migration does not hold up those who read the shared views or a tile.
	for _, read := range []string{
		"SELECT count(*) FROM skadia_counted_activities",
		"SELECT count(*) FROM skadia_activity_recordings JOIN skadia_activity_contributions USING (activity_id)",
		"SELECT length(heatmap_lines_mvt(0,0,0,json_build_object('user_id','" + f.owner + "')))",
	} {
		limited, cancel := context.WithTimeout(ctx, time.Second)
		var n int
		err := f.pool.QueryRow(limited, read).Scan(&n)
		cancel()
		if err != nil {
			t.Errorf("%s waits for the migration: %v", read, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.checkVersion("concurrent", f.migration.version)
	if rows := f.rowIDs(); len(rows) != 2 || len(rows["written"]) != 1 || len(rows["excluded"]) != 1 {
		t.Fatalf("concurrent backfill: %v", rows)
	}
}

// An earlier version replaces the lines of a recording while the migration
// waits for it, and leaves none because it does not count there. The migration
// has not locked that recording, as it had lines at first.
func TestMigration_HeatmapOutings_LinesRemovedMeanwhile(t *testing.T) {
	f := mapFixtureBefore(t, "heatmap_outings")
	ctx := t.Context()
	removed := f.add("removed lines", f.owner, ownMapPlain, "")
	gone := f.add("deleted", f.owner, ownMapPlain, "")
	held := f.add("held", f.owner, ownMapPlain, ownMapAll)
	begin := func(sql string, args ...any) pgx.Tx {
		t.Helper()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		execRuleSQL(t, tx, sql, args...)
		return tx
	}
	gate := begin("SELECT FROM activities WHERE id=$1 FOR UPDATE", held)
	done := make(chan error, 1)
	go func() { done <- applyPendingMigration(ctx, f.pool, f.migration) }()
	f.waitBlocked(gate)
	writer := begin("SELECT FROM activities WHERE id=$1 FOR SHARE", removed)
	execRuleSQL(t, writer, "DELETE FROM heatmap_lines WHERE activity_id=$1", removed)
	execRuleSQL(t, f.pool, "DELETE FROM heatmap_lines WHERE activity_id=$1", gone)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// It now waits for the line store, which the writer still holds.
	f.waitBlocked(writer)
	deletion := begin("SELECT FROM activities WHERE id=$1 FOR UPDATE", gone)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	execRuleSQL(t, deletion, "DELETE FROM activities WHERE id=$1", gone)
	if err := deletion.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	f.checkVersion("concurrent", f.migration.version)
	if rows := f.rowIDs(); len(rows) != 2 || len(rows["removed lines"]) != 1 || len(rows["held"]) != 1 {
		t.Fatalf("lines after the migration: %v", rows)
	}
}
