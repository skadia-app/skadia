package database

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The deletion locks the first ride and waits for the second. Closing the
// cycle from the holder makes the deletion's shorter timeout fire first.
func TestActivityDeletionDeadlockRetry(t *testing.T) {
	for _, path := range []string{"single attempt", "direct", "selected", "selection changed", "merge changed"} {
		t.Run(path, func(t *testing.T) {
			db, user := activitiesParentTestDB(t)
			ctx := t.Context()
			ids := []string{uuid.NewString(), uuid.NewString()}
			slices.Sort(ids)
			if _, err := db.Pool.Exec(ctx, `INSERT INTO activities (id,user_id,sport_type,started_at)
				SELECT id,$1,'cycling',now() FROM unnest($2::uuid[]) id`, user, ids); err != nil {
				t.Fatal(err)
			}

			plan, err := db.PlanActivityDeletion(ctx, user, ids, true)
			if err != nil {
				t.Fatal(err)
			}
			cfg := db.Pool.Config()
			cfg.ConnConfig.RuntimeParams["deadlock_timeout"] = "3s"
			pool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			writer := &DB{Pool: pool}
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background()) //nolint:errcheck
			if _, err := holder.Exec(ctx, `SET LOCAL deadlock_timeout='10s'`); err != nil {
				t.Fatal(err)
			}
			lock := func(id string) {
				t.Helper()
				if _, err := holder.Exec(ctx, `SELECT id FROM activities WHERE id=$1 FOR UPDATE`, id); err != nil {
					t.Fatal(err)
				}
			}
			lock(ids[1])
			done := make(chan error, 1)
			go func() {
				switch path {
				case "single attempt":
					done <- pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
						_, err := deleteActivitiesTx(ctx, tx, user, ids, nil)
						return err
					})
				case "direct":
					_, err := writer.DeleteActivities(ctx, user, ids)
					done <- err
				default:
					_, err := writer.DeletePlannedActivities(ctx, user, plan)
					done <- err
				}
			}()
			waitForBlockedBackend(t, db, holder.Conn().PgConn().PID())
			lock(ids[0])
			change := map[string]string{
				"selection changed": `INSERT INTO activities (user_id,sport_type,started_at,parent_id) VALUES ($1,'cycling',now(),$2)`,
				"merge changed": `WITH source AS (INSERT INTO activities (user_id,sport_type,started_at) VALUES ($1,'cycling',now()) RETURNING id)
					INSERT INTO activity_fusion_memberships (merged_id,source_id,field_key,user_id) SELECT $2,id,'gps',$1 FROM source`,
			}[path]
			if change != "" {
				if _, err := holder.Exec(ctx, change, user, ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err = <-done
			want := 0
			switch path {
			case "single attempt":
				if !IsDeadlock(err) {
					t.Fatalf("single attempt: got %v, want deadlock", err)
				}
				want = 2
			case "selection changed", "merge changed":
				if !errors.Is(err, ErrActivityDeleteSelectionChanged) {
					t.Fatalf("changed selection: %v", err)
				}
				want = 2
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			var left int
			if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM activities WHERE id=ANY($1::uuid[])`, ids).Scan(&left); err != nil || left != want {
				t.Fatalf("remaining rides: %d, want %d, err=%v", left, want, err)
			}
		})
	}
}
